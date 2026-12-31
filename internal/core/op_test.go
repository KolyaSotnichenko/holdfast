package core

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"os"
	"slices"
	"strings"
	"testing"
)

// testKey повертає сталу пару ключів для n.
func testKey(n byte) ed25519.PrivateKey {
	return ed25519.NewKeyFromSeed(bytes.Repeat([]byte{n}, ed25519.SeedSize))
}

func testManifest(owner ed25519.PrivateKey) Manifest {
	return Manifest{Owner: PublicKeyOf(owner), R: 3, W: 2, MaxBytes: 1 << 30, Nonce: [32]byte{1}}
}

func mustSign(t testing.TB, key ed25519.PrivateKey, body Body) *Op {
	t.Helper()
	op, err := Sign(key, body)
	if err != nil {
		t.Fatalf("Sign: %v", err)
	}
	return op
}

func genesisOp(t testing.TB, owner ed25519.PrivateKey, m Manifest) *Op {
	t.Helper()
	return mustSign(t, owner, Body{Kind: KindGenesis, Payload: m.Encode()})
}

// sampleOps повертає по валідній операції кожного типу.
func sampleOps(t testing.TB) []*Op {
	owner := testKey(1)
	m := testManifest(owner)
	g := genesisOp(t, owner, m)
	m.Rules, m.Private, m.Open = &ID{9}, true, true
	g2 := genesisOp(t, owner, m)
	child := func(kind Kind, payload []byte, parents ...ID) *Op {
		return mustSign(t, owner, Body{Space: g.ID(), Parents: parents, Kind: kind, Payload: payload})
	}
	return []*Op{
		g, g2,
		child(KindData, nil, g.ID()),
		child(KindData, []byte("hello"), ID{1}, ID{2}, ID{3}),
		child(KindData, bytes.Repeat([]byte{7}, 300), g.ID()),
		child(KindACL, ACLChange{Key: PublicKeyOf(testKey(2)), Role: RoleWriter}.Encode(), g.ID()),
		child(KindACL, ACLChange{Key: PublicKeyOf(testKey(2)), Revoke: true}.Encode(), g.ID()),
		child(KindHosts, EncodeHosts([]*Grant{testGrant(t, 5, GrantTerms{Space: g.ID()}), testGrant(t, 6, GrantTerms{Owner: PublicKeyOf(owner)})}), g.ID()),
		child(KindRules, EncodeRules([]byte("module")), g.ID()),
		child(KindJoin, JoinRequest{Key: PublicKeyOf(testKey(2)), Boxes: []Box{{To: PublicKeyOf(owner), CT: []byte{1}}}}.Encode(), g.ID()),
		child(KindKeys, KeyShare{Check: &ID{7}, Prev: []Envelope{{Key: ID{1}, CT: make([]byte, 48)}},
			Boxes: []Box{{To: PublicKeyOf(owner), CT: []byte{1}}, {To: PublicKeyOf(owner), Of: ID{1}, CT: []byte{2}}}}.Encode(), g.ID()),
		child(KindKeys, KeyShare{Boxes: []Box{{To: PublicKeyOf(owner), Of: ID{1}, CT: []byte{2}}}}.Encode(), g.ID()),
	}
}

// T-OP-1 (OP-2).
func TestOP1EncodingIsDeterministic(t *testing.T) {
	again := sampleOps(t)
	for i, op := range sampleOps(t) {
		if !bytes.Equal(op.Encode(), again[i].Encode()) {
			t.Errorf("op %d: two encodings of the same fields differ", i)
		}
		got, err := Decode(op.Encode())
		if err != nil {
			t.Fatalf("op %d: Decode: %v", i, err)
		}
		// Кодуємо знову з розібраних полів, а не беремо збережені байти.
		if !bytes.Equal(encodeOp(got), op.Encode()) {
			t.Errorf("op %d: decode and re-encode changed the bytes", i)
		}
		if got.ID() != op.ID() {
			t.Errorf("op %d: ID changed after decode", i)
		}
	}
}

// T-OP-1: фіксує сам формат, щоб його зміну було видно. Байти звірено з
// незалежною реалізацією CBOR та Ed25519.
func TestOP1GoldenVector(t *testing.T) {
	op := mustSign(t, testKey(1), Body{Space: ID{0xaa}, Parents: []ID{{1}, {2}}, Kind: KindData, Payload: []byte("hi")})
	if got := hex.EncodeToString(op.Encode()); got != goldenOp {
		t.Errorf("encoding changed:\n got %s\nwant %s", got, goldenOp)
	}
	if got := op.ID().String(); got != goldenID {
		t.Errorf("ID changed: got %s, want %s", got, goldenID)
	}
}

// T-OP-1: інші CBOR-записи тих самих даних відхиляються.
func TestOP1NonDeterministicEncodingRejected(t *testing.T) {
	raw := mustSign(t, testKey(1), Body{Space: ID{0xaa}, Parents: []ID{{1}}, Kind: KindData, Payload: []byte("hi")}).Encode()
	replace := func(old, new string) []byte {
		if bytes.Count(raw, []byte(old)) != 1 {
			t.Fatalf("%q must occur once", old)
		}
		return bytes.Replace(raw, []byte(old), []byte(new), 1)
	}
	for name, bad := range map[string][]byte{
		"long integer":       replace("\x61v\x01", "\x61v\x18\x01"),
		"long byte string":   replace("payload\x42hi", "payload\x58\x02hi"),
		"indefinite string":  replace("payload\x42hi", "payload\x5f\x42hi\xff"),
		"text for bytes":     replace("payload\x42hi", "payload\x62hi"),
		"trailing byte":      append(bytes.Clone(raw), 0),
		"indefinite map":     append(append([]byte{0xbf}, raw[1:]...), 0xff),
		"huge length prefix": replace("payload\x42hi", "payload\x5b\xff\xff\xff\xff\xff\xff\xff\xffhi"),
		"empty":              {},
	} {
		if _, err := Decode(bad); err == nil || errors.Is(err, ErrBadSignature) {
			t.Errorf("%s: got %v, want a format error", name, err)
		}
	}
	for n := range raw {
		if _, err := Decode(raw[:n]); !errors.Is(err, ErrMalformed) {
			t.Fatalf("truncated to %d bytes: got %v, want ErrMalformed", n, err)
		}
	}
}

// T-OP-2 (OP-2, ID-3).
func TestOP2EveryBitIsProtected(t *testing.T) {
	for i, op := range sampleOps(t) {
		raw := op.Encode()
		for pos := range raw {
			for bit := range 8 {
				raw[pos] ^= 1 << bit
				if _, err := Decode(raw); err == nil {
					t.Errorf("op %d: flipping bit %d of byte %d still verifies", i, bit, pos)
				}
				raw[pos] ^= 1 << bit
			}
		}
	}
}

// T-OP-3 (ID-3).
func TestOP3ForeignDomainRejected(t *testing.T) {
	key := testKey(1)
	op := mustSign(t, key, Body{Space: ID{0xaa}, Parents: []ID{{1}}, Kind: KindData})
	resign := func(message []byte) []byte {
		forged := *op
		forged.sig = [64]byte(ed25519.Sign(key, message))
		return encodeOp(&forged)
	}
	body := encodeBody(op)
	if _, err := Decode(resign(signedMessage(domainOp, body))); err != nil {
		t.Fatalf("control with the right domain: %v", err)
	}
	for name, message := range map[string][]byte{
		"receipt domain": signedMessage("holdfast/receipt/v1", body),
		"later version":  signedMessage("holdfast/op/v2", body),
		"no domain":      body,
	} {
		if _, err := Decode(resign(message)); !errors.Is(err, ErrBadSignature) {
			t.Errorf("%s: got %v, want ErrBadSignature", name, err)
		}
	}
}

// T-ID-1 (ID-5). Стандартна бібліотека приймає слабкі ключі, тому перевіряємо, що
// Decode суворіший за неї.
func TestID1WeakKeysRejected(t *testing.T) {
	good := mustSign(t, testKey(1), Body{Space: ID{0xaa}, Parents: []ID{{1}}, Kind: KindData})
	seen := []opVector{{"valid", good.Encode(), good.ID().String()}}
	keys := map[string]string{
		"order 4":               "0000000000000000000000000000000000000000000000000000000000000000",
		"order 4, sign":         "0000000000000000000000000000000000000000000000000000000000000080",
		"identity":              "0100000000000000000000000000000000000000000000000000000000000000",
		"identity, sign":        "0100000000000000000000000000000000000000000000000000000000000080",
		"order 2":               "ecffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f",
		"order 2, sign":         "ecffffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff",
		"order 8, first":        "26e8958fc2b227b045c3f489f2ef98f0d5dfac05d3c63339b13802886d53fc05",
		"order 8, first, sign":  "26e8958fc2b227b045c3f489f2ef98f0d5dfac05d3c63339b13802886d53fc85",
		"order 8, second":       "c7176a703d4dd84fba3c0b760d10670f2a2053fa2c39ccc64ec7fd7792ac037a",
		"order 8, second, sign": "c7176a703d4dd84fba3c0b760d10670f2a2053fa2c39ccc64ec7fd7792ac03fa",
		"y = p":                 "edffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f",
		"y = p + 1":             "eeffffffffffffffffffffffffffffffffffffffffffffffffffffffffffff7f",
	}
	for name, text := range keys {
		t.Run(name, func(t *testing.T) {
			key, err := hex.DecodeString(text)
			if err != nil {
				t.Fatal(err)
			}
			// R дорівнює нейтральному елементу, S дорівнює нулю: така пара
			// підписує кожне восьме повідомлення або й частіше.
			op := &Op{author: PublicKey(key), body: Body{Space: ID{0xaa}, Parents: []ID{{1}}, Kind: KindData}}
			op.sig[0] = 1
			for i := range 1000 {
				op.body.Payload = []byte{byte(i), byte(i >> 8)}
				if ed25519.Verify(key, signedMessage(domainOp, encodeBody(op)), op.sig[:]) {
					seen = append(seen, opVector{Name: name, Op: encodeOp(op)})
					if _, err := Decode(encodeOp(op)); !errors.Is(err, ErrBadSignature) {
						t.Errorf("got %v, want ErrBadSignature", err)
					}
					return
				}
			}
			t.Fatal("the standard library accepts no message, so the test proves nothing")
		})
	}
	t.Run("S + L", func(t *testing.T) {
		op := mustSign(t, testKey(1), Body{Space: ID{0xaa}, Parents: []ID{{1}}, Kind: KindData})
		order, _ := hex.DecodeString("edd3f55c1a631258d69cf7a2def9de1400000000000000000000000000000010")
		carry := 0
		for i, b := range order {
			carry += int(op.sig[32+i]) + int(b)
			op.sig[32+i] = byte(carry)
			carry >>= 8
		}
		seen = append(seen, opVector{Name: "S + L", Op: encodeOp(op)})
		if _, err := Decode(encodeOp(op)); !errors.Is(err, ErrBadSignature) {
			t.Errorf("got %v, want ErrBadSignature", err)
		}
	})
	slices.SortFunc(seen, func(a, b opVector) int { return strings.Compare(a.Name, b.Name) })
	checkVectors(t, seen)
}

// opVector це операція для перевірки SDK (T-ID-2). ID порожній, якщо її слід відхилити.
type opVector struct {
	Name string
	Op   []byte
	ID   string
}

var update = flag.Bool("update", false, "перезаписати testdata/ops.json")

func checkVectors(t *testing.T, seen []opVector) {
	t.Helper()
	const file = "testdata/ops.json"
	want, err := json.MarshalIndent(seen, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	if want = append(want, '\n'); *update {
		if err := errors.Join(os.MkdirAll("testdata", 0o755), os.WriteFile(file, want, 0o644)); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := os.ReadFile(file); err != nil || !bytes.Equal(got, want) {
		t.Errorf("%s is out of date, run with -update: %v", file, err)
	}
}

// T-OP-6 (OP-1). Кожне правило перевіряємо і під час підписання, і під час
// отримання, бо зловмисний автор не користується нашим Sign.
func TestOP6Limits(t *testing.T) {
	parents := func(n int) []ID {
		ids := make([]ID, n)
		for i := range ids {
			ids[i] = ID{byte(i + 1)}
		}
		return ids
	}
	space := ID{0xaa}
	big := make([]byte, MaxPayload+1)
	for _, tc := range []struct {
		name string
		body Body
		want error
	}{
		{"largest payload", Body{space, parents(1), KindData, big[:MaxPayload]}, nil},
		{"payload over limit", Body{space, parents(1), KindData, big}, ErrPayloadTooLarge},
		{"16 parents", Body{space, parents(16), KindData, big[:MaxPayload]}, nil},
		{"17 parents", Body{space, parents(17), KindData, nil}, ErrBadParents},
		{"no parents", Body{space, nil, KindData, nil}, ErrBadParents},
		{"unsorted parents", Body{space, []ID{{2}, {1}}, KindData, nil}, ErrBadParents},
		{"repeated parent", Body{space, []ID{{1}, {1}}, KindData, nil}, ErrBadParents},
		{"unknown kind", Body{space, parents(1), "other", nil}, ErrBadKind},
		{"broken rules payload", Body{space, parents(1), KindRules, []byte("x")}, ErrBadRules},
		{"broken acl payload", Body{space, parents(1), KindACL, []byte("x")}, ErrBadACL},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Sign(testKey(1), tc.body); !errors.Is(err, tc.want) {
				t.Errorf("Sign: got %v, want %v", err, tc.want)
			}
			if _, err := Decode(forge(testKey(1), tc.body)); !errors.Is(err, tc.want) {
				t.Errorf("Decode: got %v, want %v", err, tc.want)
			}
		})
	}
}

// forge правильно підписує body, але пропускає всі перевірки Sign.
func forge(key ed25519.PrivateKey, body Body) []byte {
	op := &Op{body: body, author: PublicKeyOf(key)}
	op.sig = [64]byte(ed25519.Sign(key, signedMessage(domainOp, encodeBody(op))))
	return encodeOp(op)
}

// OP-3.
func TestGenesisRules(t *testing.T) {
	owner := testKey(1)
	good := testManifest(owner)
	change := func(f func(*Manifest)) []byte {
		m := good
		f(&m)
		return m.Encode()
	}
	for _, tc := range []struct {
		name string
		body Body
		want error
	}{
		{"valid", Body{Kind: KindGenesis, Payload: good.Encode()}, nil},
		{"has a space", Body{Space: ID{1}, Kind: KindGenesis, Payload: good.Encode()}, ErrBadManifest},
		{"has a parent", Body{Parents: []ID{{1}}, Kind: KindGenesis, Payload: good.Encode()}, ErrBadParents},
		{"empty manifest", Body{Kind: KindGenesis}, ErrBadManifest},
		{"trailing bytes", Body{Kind: KindGenesis, Payload: append(good.Encode(), 0)}, ErrBadManifest},
		{"signed by someone else", Body{Kind: KindGenesis, Payload: change(func(m *Manifest) { m.Owner[0] ^= 1 })}, ErrBadManifest},
		{"W is zero", Body{Kind: KindGenesis, Payload: change(func(m *Manifest) { m.W = 0 })}, ErrBadManifest},
		{"W above R", Body{Kind: KindGenesis, Payload: change(func(m *Manifest) { m.W = 4 })}, ErrBadManifest},
		{"R above the pool limit", Body{Kind: KindGenesis, Payload: change(func(m *Manifest) { m.R = 17 })}, ErrBadManifest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := Decode(forge(owner, tc.body)); !errors.Is(err, tc.want) {
				t.Errorf("got %v, want %v", err, tc.want)
			}
		})
	}
}

// Усе, що приймає Decode, має рівно одне кодування.
func FuzzDecode(f *testing.F) {
	for _, op := range sampleOps(f) {
		f.Add(op.Encode())
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		op, err := Decode(raw)
		if err == nil && !bytes.Equal(encodeOp(op), raw) {
			t.Error("accepted a second encoding of the same operation")
		}
	})
}
