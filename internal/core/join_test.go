package core

import (
	"crypto/ed25519"
	"errors"
	"strings"
	"testing"
)

func (s *space) join(guest, person ed25519.PrivateKey, name string, parents ...*Op) *Op {
	s.t.Helper()
	return s.op(guest, KindJoin, JoinRequest{Key: PublicKeyOf(person), Name: name}.Encode(), parents...)
}

func names(g *Graph) (out string) {
	for _, r := range g.Requests(g.Effective()) {
		out += r.Name + " "
	}
	return strings.TrimSpace(out)
}

// T-JOIN-1 (ACL-9, ACL-10): ключ запрошення вміє лише просити, і просити вміє лише він.
func TestJOIN1GuestOnlyAsks(t *testing.T) {
	admin, writer, guest, person := testKey(2), testKey(3), testKey(4), testKey(5)
	s := newSpace(t, nil)
	a := s.grant(s.owner, admin, RoleAdmin, s.genesis)
	w := s.grant(admin, writer, RoleWriter, a)
	inv := s.grant(admin, guest, RoleGuest, w)
	g := s.graph()
	s.add(g, a, w, inv, s.join(guest, person, "Іван", inv))
	for name, op := range map[string]*Op{
		"guest writes":        s.data(guest, "", inv),
		"guest grants":        s.grant(guest, person, RoleWriter, inv),
		"guest sets rules":    s.op(guest, KindRules, EncodeRules(nil), inv),
		"owner asks":          s.join(s.owner, person, "Іван", inv),
		"writer asks":         s.join(writer, person, "Іван", inv),
		"stranger asks":       s.join(person, person, "Іван", inv),
		"guest before invite": s.join(guest, person, "Іван", w),
		"writer invites":      s.grant(writer, person, RoleGuest, inv),
		"grant lowers":        s.grant(admin, writer, RoleGuest, inv),
		"admin made a guest":  s.grant(admin, admin, RoleGuest, inv),
	} {
		if _, err := g.Add(op); !errors.Is(err, ErrForbidden) {
			t.Errorf("%s: got %v, want ErrForbidden", name, err)
		}
	}
	for _, name := range []string{"", "  ", strings.Repeat("a", MaxJoinName+1), "\xff"} {
		_, err := Sign(guest, Body{Space: s.genesis.ID(), Parents: sortedIDs(inv), Kind: KindJoin,
			Payload: JoinRequest{Key: PublicKeyOf(person), Name: name}.Encode()})
		if !errors.Is(err, ErrBadJoin) {
			t.Errorf("name %q: got %v, want ErrBadJoin", name, err)
		}
	}
}

// T-JOIN-2 (ACL-11).
func TestJOIN2PendingRequests(t *testing.T) {
	guest, ivan, taras := testKey(4), testKey(5), testKey(6)
	setup := func() (*space, *Graph, *Op) {
		s := newSpace(t, nil)
		inv := s.grant(s.owner, guest, RoleGuest, s.genesis)
		a := s.join(guest, ivan, "Іван", inv)
		b := s.join(guest, taras, "Тарас", a)
		g := s.graph()
		s.add(g, inv, a, b)
		return s, g, b
	}
	want := func(t *testing.T, g *Graph, want string) {
		t.Helper()
		if got := names(g); got != want {
			t.Errorf("pending %q, want %q", got, want)
		}
	}
	t.Run("answered", func(t *testing.T) {
		s, g, last := setup()
		want(t, g, "Іван Тарас")
		yes := s.grant(s.owner, ivan, RoleWriter, last)
		s.add(g, yes)
		want(t, g, "Тарас")
		no := s.revoke(s.owner, taras, yes)
		s.add(g, no)
		want(t, g, "")
		// Відмова не назавжди: можна попросити знову.
		s.add(g, s.join(guest, taras, "Тарас Ш.", no))
		want(t, g, "Тарас Ш.")
	})
	t.Run("latest name", func(t *testing.T) {
		s, g, last := setup()
		s.add(g, s.join(guest, ivan, "Ваня", last))
		want(t, g, "Тарас Ваня")
	})
	t.Run("invite closed", func(t *testing.T) {
		s, g, last := setup()
		off := s.revoke(s.owner, guest, last)
		s.add(g, off)
		want(t, g, "")
		s.reject(g, s.join(guest, testKey(7), "Чужий", off), ErrForbidden)
		// Прохання повз відкликання валідне (ACL-5), але не діє (ACL-6).
		s.add(g, s.join(guest, testKey(7), "Чужий", last))
		want(t, g, "")
	})
}

// Ключ запрошення сталий для людини, простору й номера і різний, щойно щось із них інше.
func TestInviteKeyIsDerived(t *testing.T) {
	a, b := testKey(1), testKey(2)
	base := InviteKey(a, ID{1}, 0)
	if !base.Equal(InviteKey(a, ID{1}, 0)) {
		t.Error("not deterministic")
	}
	for _, other := range []ed25519.PrivateKey{a, InviteKey(b, ID{1}, 0), InviteKey(a, ID{2}, 0), InviteKey(a, ID{1}, 1)} {
		if base.Equal(other) {
			t.Error("two different invites share a key")
		}
	}
}
