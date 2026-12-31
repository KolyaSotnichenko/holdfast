package core

import (
	"errors"
	"testing"
)

// T-PRIV-4 (PRIV-1, PRIV-2, ACL-10a): хост не може прочитати вміст, але відкидає операції,
// форма яких не відповідає виду простору, і ключі від тих, хто не має права їх роздавати.
func TestPRIV4PrivateSpaceForms(t *testing.T) {
	admin, writer, reader, guest, person := testKey(2), testKey(3), testKey(4), testKey(5), testKey(6)
	share := KeyShare{Check: &ID{1}, Boxes: []Box{{To: PublicKeyOf(writer), CT: []byte{1}}}}.Encode()
	sealed := JoinRequest{Key: PublicKeyOf(person), Boxes: []Box{{To: PublicKeyOf(admin), CT: []byte{1}}}}.Encode()

	s := newSpace(t, func(m *Manifest) { m.Private = true })
	a := s.grant(s.owner, admin, RoleAdmin, s.genesis)
	b := s.grant(admin, writer, RoleWriter, a)
	c := s.grant(admin, reader, RoleReader, b)
	d := s.grant(admin, guest, RoleGuest, c)
	g := s.graph()
	s.add(g, a, b, c, d, s.op(s.owner, KindKeys, share, d), s.op(admin, KindKeys, share, d),
		s.op(guest, KindJoin, sealed, d), s.data(writer, "x", d))
	for name, op := range map[string]*Op{"writer": s.op(writer, KindKeys, share, d), "guest": s.op(guest, KindKeys, share, d)} {
		if _, err := g.Add(op); !errors.Is(err, ErrForbidden) {
			t.Errorf("%s shares keys: %v", name, err)
		}
	}
	s.reject(g, s.op(writer, KindData, []byte("plain text"), d), ErrPlain)
	s.reject(g, s.join(guest, person, "Іван", d), ErrPlain)

	public := newSpace(t, nil)
	inv := public.grant(public.owner, guest, RoleGuest, public.genesis)
	g = public.graph()
	public.add(g, inv)
	public.reject(g, public.op(public.owner, KindKeys, share, inv), ErrForbidden)
	public.reject(g, public.op(guest, KindJoin, sealed, inv), ErrPlain)
}

// PRIV-2: межі й форма операції keys.
func TestKeysPayloadIsChecked(t *testing.T) {
	key := testKey(1)
	box := Box{To: PublicKeyOf(key), CT: []byte{1}}
	many := make([]Box, MaxBoxes+1)
	for i := range many {
		many[i] = box
	}
	for name, k := range map[string]KeyShare{
		"no boxes":                {Check: &ID{1}},
		"too many boxes":          {Check: &ID{1}, Boxes: many},
		"box for a missing key":   {Boxes: []Box{box}},
		"too many previous keys":  {Check: &ID{1}, Prev: make([]Envelope, MaxPrev+1), Boxes: []Box{box}},
		"short previous key":      {Check: &ID{1}, Prev: []Envelope{{CT: []byte{1}}}, Boxes: []Box{box}},
		"enormous encrypted name": {Check: &ID{1}, Boxes: []Box{{To: box.To, CT: make([]byte, maxBoxCT+1)}}},
	} {
		if _, err := Sign(key, Body{Space: ID{1}, Parents: []ID{{1}}, Kind: KindKeys, Payload: k.Encode()}); !errors.Is(err, ErrBadKeys) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestMembers(t *testing.T) {
	admin, writer, gone := testKey(2), testKey(3), testKey(4)
	s := newSpace(t, nil)
	a := s.grant(s.owner, admin, RoleAdmin, s.genesis)
	b := s.grant(admin, gone, RoleWriter, a)
	c := s.grant(admin, writer, RoleWriter, b)
	d := s.revoke(admin, gone, c)
	g := s.graph()
	s.add(g, a, b, c, d)
	got := g.Members()
	want := []Member{{PublicKeyOf(s.owner), RoleOwner}, {PublicKeyOf(admin), RoleAdmin}, {PublicKeyOf(writer), RoleWriter}}
	if len(got) != len(want) {
		t.Fatalf("got %v", got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("member %d is %v, want %v", i, got[i], want[i])
		}
	}
}
