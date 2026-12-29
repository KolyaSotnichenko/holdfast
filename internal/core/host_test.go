package core

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"slices"
	"testing"

	"pgregory.net/rapid"
)

func testGrant(t testing.TB, host byte, terms GrantTerms) *Grant {
	t.Helper()
	g, err := SignGrant(testKey(host), terms)
	if err != nil {
		t.Fatal(err)
	}
	return g
}

// hosts повертає payload операції hosts для пулу з одного хоста.
func (s *space) hosts(ed25519.PrivateKey) []byte {
	return EncodeHosts([]*Grant{testGrant(s.t, 50, GrantTerms{Space: s.genesis.ID()})})
}

// T-HOST-2 (HOST-2, ID-4): змінити не можна жодного біта.
func TestHOST2SignedRecordsAreTamperProof(t *testing.T) {
	grant := testGrant(t, 5, GrantTerms{Space: ID{1}, Quota: 1 << 20, Expires: 1 << 33, Nonce: [16]byte{7}})
	leave := SignLeave(testKey(5), grant.ID())
	receipt := SignReceipt(testKey(5), ID{1}, ID{2})
	for _, c := range []struct {
		name   string
		raw    []byte
		decode func([]byte) ([]byte, error)
	}{
		{"grant", grant.Encode(), func(b []byte) ([]byte, error) {
			g, err := DecodeGrant(b)
			if err != nil {
				return nil, err
			}
			return g.Encode(), nil
		}},
		{"leave", leave.Encode(), func(b []byte) ([]byte, error) {
			l, err := DecodeLeave(b)
			if err != nil {
				return nil, err
			}
			return l.Encode(), nil
		}},
		{"receipt", receipt.Encode(), func(b []byte) ([]byte, error) {
			r, err := DecodeReceipt(b)
			if err != nil {
				return nil, err
			}
			return r.Encode(), nil
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			again, err := c.decode(c.raw)
			if err != nil || !bytes.Equal(again, c.raw) {
				t.Fatalf("round trip: %v", err)
			}
			for i := range c.raw {
				for bit := range 8 {
					bad := slices.Clone(c.raw)
					bad[i] ^= 1 << bit
					if _, err := c.decode(bad); err == nil {
						t.Fatalf("accepted with bit %d of byte %d flipped", bit, i)
					}
				}
			}
			if _, err := c.decode(append(slices.Clone(c.raw), 0)); err == nil {
				t.Error("accepted trailing bytes")
			}
		})
	}
}

// T-HOST-2 (ID-3): підпис квитанції не можна видати за інший.
func TestHOST2ForeignDomainRejected(t *testing.T) {
	r := &Receipt{Space: ID{1}, Op: ID{2}, host: PublicKeyOf(testKey(5))}
	r.sig = sign(testKey(5), domainLeave, r.encode(false))
	if _, err := DecodeReceipt(r.Encode()); !errors.Is(err, ErrBadSignature) {
		t.Errorf("got %v, want ErrBadSignature", err)
	}
}

func TestGrantNeedsOneTarget(t *testing.T) {
	for _, terms := range []GrantTerms{{}, {Space: ID{1}, Owner: PublicKey{1}}} {
		if _, err := SignGrant(testKey(5), terms); !errors.Is(err, ErrBadGrant) {
			t.Errorf("got %v, want ErrBadGrant", err)
		}
	}
}

// T-HOST-3 (HOST-3a).
func TestHOST3HostsPayload(t *testing.T) {
	s := newSpace(t, nil)
	owner := PublicKeyOf(s.owner)
	good := testGrant(t, 5, GrantTerms{Space: s.genesis.ID()})
	byOwner := testGrant(t, 6, GrantTerms{Owner: owner})
	broken := *good
	broken.raw = slices.Clone(good.raw)
	broken.raw[len(broken.raw)-1] ^= 1
	var many []*Grant
	for i := range byte(MaxPool + 1) {
		many = append(many, testGrant(t, 100+i, GrantTerms{Owner: owner}))
	}
	for _, c := range []struct {
		name   string
		grants []*Grant
		ok     bool
	}{
		{"both kinds", []*Grant{good, byOwner}, true},
		{"sixteen", many[:MaxPool], true},
		{"none", nil, false},
		{"seventeen", many, false},
		{"same host twice", []*Grant{good, good}, false},
		{"bad signature", []*Grant{&broken}, false},
		{"another space", []*Grant{testGrant(t, 5, GrantTerms{Space: ID{9}})}, false},
		{"another owner", []*Grant{testGrant(t, 5, GrantTerms{Owner: PublicKey{9}})}, false},
	} {
		_, err := Sign(s.owner, Body{Space: s.genesis.ID(), Parents: []ID{s.genesis.ID()}, Kind: KindHosts, Payload: EncodeHosts(c.grants)})
		if (err == nil) != c.ok || err != nil && !errors.Is(err, ErrBadHosts) {
			t.Errorf("%s: got %v", c.name, err)
		}
	}
}

// T-HOST-3 (HOST-3a): пул не залежить від порядку доставки, а пізніша операція
// завжди замінює ту, яку бачила.
func TestHOST3PoolIsTheSameEverywhere(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		s := newSpace(t, nil)
		ops := []*Op{s.genesis}
		for i := range rapid.IntRange(1, 8).Draw(rt, "ops") {
			parent := ops[rapid.IntRange(0, len(ops)-1).Draw(rt, "parent")]
			payload := EncodeHosts([]*Grant{testGrant(t, byte(10+i), GrantTerms{Space: s.genesis.ID()})})
			ops = append(ops, s.op(s.owner, KindHosts, payload, parent))
		}
		a, b := s.graph(), s.graph()
		for _, op := range ops[1:] {
			a.Add(op)
		}
		for _, op := range rapid.Permutation(ops[1:]).Draw(rt, "order") {
			b.Add(op)
		}
		order := a.Order()
		want := a.Get(order[len(order)-1]).grants[0].Host()
		if a.Pool()[0].Host() != want || b.Pool()[0].Host() != want {
			rt.Fatal("pools differ")
		}
	})
}

// SYNC-1: сторінки доносять рівно те, чого бракує, і ніколи не йдуть дитина перед
// батьком.
func TestPagesTransferTheDifference(t *testing.T) {
	rapid.Check(t, func(rt *rapid.T) {
		s := newSpace(t, nil)
		ops := []*Op{s.genesis}
		for i := range rapid.IntRange(1, 25).Draw(rt, "ops") {
			parents := map[int]bool{}
			for range rapid.IntRange(1, 3).Draw(rt, "parents") {
				parents[rapid.IntRange(0, len(ops)-1).Draw(rt, "parent")] = true
			}
			var list []*Op
			for p := range parents {
				list = append(list, ops[p])
			}
			ops = append(ops, s.op(s.owner, KindData, []byte{byte(i)}, list...))
		}
		full, partial := s.graph(), s.graph()
		for _, op := range ops[1:] {
			full.Add(op)
			if rapid.Bool().Draw(rt, "known") {
				partial.Add(op) // без батьків чекатиме в буфері
			}
		}
		for {
			page, more := full.Page(partial.Heads(), rapid.IntRange(1, 1000).Draw(rt, "limit"))
			for _, op := range page {
				if partial.Has(op.ID()) {
					continue // прийшла з буфера
				}
				if res, err := partial.Add(op); err != nil || res.Status != StatusAccepted {
					rt.Fatalf("page out of order: %v %v", res.Status, err)
				}
			}
			if !more {
				break
			}
		}
		if !slices.Equal(full.Order(), partial.Order()) {
			rt.Fatal("graphs differ after all pages")
		}
	})
}
