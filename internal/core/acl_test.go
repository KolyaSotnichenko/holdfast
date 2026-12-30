package core

import (
	"crypto/ed25519"
	"math/rand/v2"
	"slices"
	"testing"
)

func (s *space) grant(by, to ed25519.PrivateKey, role Role, parents ...*Op) *Op {
	s.t.Helper()
	return s.op(by, KindACL, ACLChange{Key: PublicKeyOf(to), Role: role}.Encode(), parents...)
}

func (s *space) revoke(by, from ed25519.PrivateKey, parents ...*Op) *Op {
	s.t.Helper()
	return s.op(by, KindACL, ACLChange{Key: PublicKeyOf(from), Revoke: true}.Encode(), parents...)
}

func (s *space) wantRole(g *Graph, key ed25519.PrivateKey, want Role) {
	s.t.Helper()
	if got := g.Role(PublicKeyOf(key)); got != want {
		s.t.Errorf("role is %q, want %q", got, want)
	}
}

// T-ACL-1 (ACL-1, ACL-2, ACL-4, HOST-3, RULE-1).
func TestACL1WhoMayDoWhat(t *testing.T) {
	admin, admin2, writer, reader, stranger := testKey(2), testKey(3), testKey(4), testKey(5), testKey(6)
	setup := func(t *testing.T, open bool) (*space, *Graph, *Op) {
		s := newSpace(t, func(m *Manifest) { m.Private, m.Open = true, open })
		a := s.grant(s.owner, admin, RoleAdmin, s.genesis)
		b := s.grant(s.owner, admin2, RoleAdmin, a)
		c := s.grant(admin, writer, RoleWriter, b)
		d := s.grant(admin, reader, RoleReader, c)
		g := s.graph()
		s.add(g, a, b, c, d)
		return s, g, d
	}
	owner := testKey(1)
	for _, tc := range []struct {
		name string
		op   func(*space, *Op) *Op
		ok   bool
	}{
		{"owner writes", func(s *space, p *Op) *Op { return s.data(owner, "", p) }, true},
		{"admin writes", func(s *space, p *Op) *Op { return s.data(admin, "", p) }, true},
		{"writer writes", func(s *space, p *Op) *Op { return s.data(writer, "", p) }, true},
		{"reader writes", func(s *space, p *Op) *Op { return s.data(reader, "", p) }, false},
		{"stranger writes", func(s *space, p *Op) *Op { return s.data(stranger, "", p) }, false},

		{"writer grants", func(s *space, p *Op) *Op { return s.grant(writer, stranger, RoleWriter, p) }, false},
		{"writer revokes", func(s *space, p *Op) *Op { return s.revoke(writer, reader, p) }, false},
		{"reader grants", func(s *space, p *Op) *Op { return s.grant(reader, stranger, RoleWriter, p) }, false},
		{"stranger grants to itself", func(s *space, p *Op) *Op { return s.grant(stranger, stranger, RoleWriter, p) }, false},

		{"admin grants writer", func(s *space, p *Op) *Op { return s.grant(admin, stranger, RoleWriter, p) }, true},
		{"admin revokes writer", func(s *space, p *Op) *Op { return s.revoke(admin, writer, p) }, true},
		{"admin makes an admin", func(s *space, p *Op) *Op { return s.grant(admin, writer, RoleAdmin, p) }, false},
		{"admin revokes an admin", func(s *space, p *Op) *Op { return s.revoke(admin, admin2, p) }, false},
		{"admin demotes an admin", func(s *space, p *Op) *Op { return s.grant(admin, admin2, RoleWriter, p) }, false},
		{"admin revokes itself", func(s *space, p *Op) *Op { return s.revoke(admin, admin, p) }, false},

		{"owner makes an admin", func(s *space, p *Op) *Op { return s.grant(owner, writer, RoleAdmin, p) }, true},
		{"owner revokes an admin", func(s *space, p *Op) *Op { return s.revoke(owner, admin, p) }, true},
		{"admin revokes the owner", func(s *space, p *Op) *Op { return s.revoke(admin, owner, p) }, false},
		{"owner revokes itself", func(s *space, p *Op) *Op { return s.revoke(owner, owner, p) }, false},
		{"owner demotes itself", func(s *space, p *Op) *Op { return s.grant(owner, owner, RoleWriter, p) }, false},

		{"owner sets hosts", func(s *space, p *Op) *Op { return s.op(owner, KindHosts, s.hosts(owner), p) }, true},
		{"admin sets hosts", func(s *space, p *Op) *Op { return s.op(admin, KindHosts, s.hosts(admin), p) }, false},
		{"owner sets rules", func(s *space, p *Op) *Op { return s.op(owner, KindRules, EncodeRules(nil), p) }, true},
		{"admin sets rules", func(s *space, p *Op) *Op { return s.op(admin, KindRules, EncodeRules(nil), p) }, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, g, parent := setup(t, false)
			if op := tc.op(s, parent); tc.ok {
				s.add(g, op)
			} else {
				s.reject(g, op, ErrForbidden)
			}
		})
	}
	t.Run("open space", func(t *testing.T) {
		s, g, parent := setup(t, true)
		s.add(g, s.data(stranger, "", parent))
		s.reject(g, s.grant(stranger, stranger, RoleWriter, parent), ErrForbidden)
	})
	t.Run("reader role needs a private space", func(t *testing.T) {
		s := newSpace(t, nil)
		s.reject(s.graph(), s.grant(s.owner, reader, RoleReader, s.genesis), ErrForbidden)
	})
}

// ACL-3: важать лише предки, а не те, що вузол встиг дізнатися.
func TestRoleComesFromAncestors(t *testing.T) {
	writer := testKey(2)
	s := newSpace(t, nil)
	grant := s.grant(s.owner, writer, RoleWriter, s.genesis)
	g := s.graph()
	s.add(g, grant)
	s.reject(g, s.data(writer, "does not refer to the grant", s.genesis), ErrForbidden)
	s.add(g, s.data(writer, "refers to the grant", grant))
}

// ACL-3 (OP-6): без відкликань перемагає остання видача в канонічному порядку,
// хоч якою з двох паралельних вона буде.
func TestConcurrentGrantsFollowCanonicalOrder(t *testing.T) {
	key := testKey(2)
	s := newSpace(t, nil)
	a := s.grant(s.owner, key, RoleWriter, s.genesis)
	b := s.grant(s.owner, key, RoleAdmin, s.genesis)
	want := RoleAdmin
	if a.ID().Compare(b.ID()) > 0 {
		want = RoleWriter
	}
	for _, ops := range [][]*Op{{a, b}, {b, a}} {
		g := s.graph()
		s.add(g, ops...)
		s.wantRole(g, key, want)
	}
}

// T-ACL-2 (ACL-3).
func TestACL2ConcurrentRevocationWins(t *testing.T) {
	target := testKey(2)
	s := newSpace(t, nil)
	for seed := range uint64(300) {
		rng := rand.New(rand.NewPCG(seed, 2))
		base := s.genesis
		var ops []*Op
		if rng.IntN(2) == 0 { // ціль може вже мати роль
			base = s.grant(s.owner, target, RoleWriter, s.genesis)
			ops = append(ops, base)
		}
		// Кілька гілок, які не бачать одна одну. Перша відкликає, друга видає,
		// решта робить щось із цього.
		var tips []*Op
		for branch := range 2 + rng.IntN(4) {
			tip := base
			for step := range rng.IntN(3) {
				tip = s.data(s.owner, string([]byte{byte(branch), byte(step)}), tip)
				ops = append(ops, tip)
			}
			if branch == 0 || branch > 1 && rng.IntN(2) == 0 {
				tip = s.revoke(s.owner, target, tip)
			} else {
				tip = s.grant(s.owner, target, []Role{RoleWriter, RoleAdmin}[rng.IntN(2)], tip)
			}
			if !slices.ContainsFunc(ops, func(o *Op) bool { return o.ID() == tip.ID() }) {
				ops, tips = append(ops, tip), append(tips, tip)
			}
		}
		merge := s.data(s.owner, "merge", tips...)
		ops = append(ops, merge)
		write := s.data(target, "after the merge", merge)
		regrant := s.grant(s.owner, target, RoleWriter, merge)
		for range 4 {
			rng.Shuffle(len(ops), func(i, j int) { ops[i], ops[j] = ops[j], ops[i] })
			g := s.graph()
			for _, op := range ops {
				if _, err := g.Add(op); err != nil {
					t.Fatalf("seed %d: %v", seed, err)
				}
			}
			s.wantRole(g, target, RoleNone)
			s.reject(g, write, ErrForbidden)
			// Видача, яка бачила відкликання, знову діє.
			s.add(g, regrant)
			s.wantRole(g, target, RoleWriter)
			if t.Failed() {
				t.Fatalf("seed %d", seed)
			}
		}
	}
}

// T-ACL-3 фіксує відоме обмеження ACL-5: відкликаний автор і далі може
// створювати валідні операції, якщо не посилається на відкликання, хоч вони й не діють. Якщо цей тест
// впав, поведінка змінилася, і разом із нею треба змінити SPEC.
func TestACL3RevokedAuthorCanBackdate(t *testing.T) {
	writer := testKey(2)
	s := newSpace(t, nil)
	grant := s.grant(s.owner, writer, RoleWriter, s.genesis)
	revoke := s.revoke(s.owner, writer, grant)
	g := s.graph()
	s.add(g, grant, revoke)
	s.wantRole(g, writer, RoleNone)
	s.reject(g, s.data(writer, "honest", revoke), ErrForbidden)
	backdated := s.data(writer, "backdated", grant)
	s.add(g, backdated)
	s.wantEffective(g, false, backdated)
}

// T-ACL-4 (ACL-3a).
func TestACL4AdminCannotTouchAdminByBackdating(t *testing.T) {
	mallory, victim := testKey(2), testKey(3)
	s := newSpace(t, nil)
	a := s.grant(s.owner, mallory, RoleAdmin, s.genesis)
	b := s.grant(s.owner, victim, RoleAdmin, a)
	// Обидві операції вдають, що не бачили призначення b.
	revoke := s.revoke(mallory, victim, a)
	for i := range 20 { // різні ID, щоб видача стала й перед b, і після неї
		demote := s.grant(mallory, victim, RoleWriter, a, s.data(mallory, string(rune('a'+i)), a))
		for _, ops := range [][]*Op{{b, revoke}, {revoke, b}} {
			g := s.graph()
			s.add(g, a)
			s.add(g, ops...)
			s.wantRole(g, victim, RoleAdmin)
			s.add(g, s.data(mallory, string(rune('a'+i)), a), demote)
			s.wantRole(g, victim, RoleAdmin)
			// Власник і далі може зняти адміна.
			s.add(g, s.revoke(s.owner, victim, b))
			s.wantRole(g, victim, RoleNone)
		}
	}
}

// ACL-3a: якщо власник сам понизив адміна, відкликання від іншого адміна не
// може повернути стару роль.
func TestAdminRevocationNeverRaisesRole(t *testing.T) {
	admin, target := testKey(2), testKey(3)
	s := newSpace(t, nil)
	a := s.grant(s.owner, admin, RoleAdmin, s.genesis)
	revoke := s.revoke(admin, target, a)
	for i := range 20 {
		up := s.grant(s.owner, target, RoleAdmin, revoke, s.data(s.owner, string(rune('a'+i)), a))
		down := s.grant(s.owner, target, RoleWriter, a)
		if up.ID().Compare(down.ID()) > 0 {
			continue
		}
		g := s.graph()
		s.add(g, a, revoke, s.data(s.owner, string(rune('a'+i)), a), up, down)
		order := g.Order()
		if slices.Index(order, up.ID()) > slices.Index(order, down.ID()) {
			continue // остання видача власника справді admin
		}
		s.wantRole(g, target, RoleNone)
		return
	}
	t.Fatal("не знайшлося потрібного порядку")
}

// wantEffective перевіряє чинність уже прийнятих операцій.
func (s *space) wantEffective(g *Graph, want bool, ops ...*Op) {
	s.t.Helper()
	effective := g.Effective()
	for _, op := range ops {
		if !g.Has(op.ID()) {
			s.t.Errorf("%q is not in the graph", op.Payload())
		}
		if got := slices.Contains(effective, op.ID()); got != want {
			s.t.Errorf("%s %q: effective is %v, want %v", op.Kind(), op.Payload(), got, want)
		}
	}
}

// T-ACL-5 (ACL-6).
func TestACL5RevokedAdminLosesBackdatedPower(t *testing.T) {
	mallory, friend, writer := testKey(2), testKey(3), testKey(4)
	s := newSpace(t, nil)
	a := s.grant(s.owner, mallory, RoleAdmin, s.genesis)
	seen := s.grant(mallory, writer, RoleWriter, a) // власник це бачив
	early := s.data(writer, "early", seen)
	cut := s.revoke(s.owner, mallory, early)

	late := s.grant(mallory, friend, RoleWriter, a)
	kick := s.revoke(mallory, writer, early)
	own := s.data(mallory, "own", a)
	hidden := s.data(friend, "hidden", late) // не посилається на cut
	for _, ops := range [][]*Op{
		{a, seen, early, cut, late, kick, own, hidden},
		{a, late, own, hidden, seen, early, kick, cut},
	} {
		g := s.graph()
		s.add(g, ops...) // усе валідне, тож зберігається
		s.wantEffective(g, false, late, kick, own, hidden)
		s.wantEffective(g, true, s.genesis, a, seen, early, cut)
		s.wantRole(g, friend, RoleNone)
		s.wantRole(g, writer, RoleWriter)
		// Хто посилається і на cut, той уже не має прав і за предками.
		s.reject(g, s.data(friend, "below", cut, late), ErrForbidden)
		s.add(g, s.data(writer, "goes on", cut, kick))
	}
}

// T-ACL-6 (ACL-7).
func TestACL6OwnerUndoesDamage(t *testing.T) {
	mallory, friend, writer := testKey(2), testKey(3), testKey(4)
	s := newSpace(t, nil)
	a := s.grant(s.owner, mallory, RoleAdmin, s.genesis)
	b := s.grant(s.owner, writer, RoleWriter, a)
	work := s.data(writer, "work", b)
	// Відкликання від старої точки ховає роботу writer-а.
	kick := s.revoke(mallory, writer, b)
	invite := s.grant(mallory, friend, RoleWriter, kick)
	g := s.graph()
	s.add(g, a, b, work, kick, invite)
	s.wantEffective(g, false, work)
	s.wantRole(g, writer, RoleNone)

	// Відкликання від усіх голів визнало б цю шкоду. Власник бере точку b.
	s.add(g, s.revoke(s.owner, mallory, b))
	s.wantEffective(g, true, work)
	s.wantEffective(g, false, kick, invite)
	s.wantRole(g, writer, RoleWriter)
	s.wantRole(g, friend, RoleNone)
}

// T-ACL-7 (ACL-8, OP-9).
func TestACL7HonestOfflineWriteIsStoredButNotEffective(t *testing.T) {
	writer := testKey(2)
	s := newSpace(t, nil)
	grant := s.grant(s.owner, writer, RoleWriter, s.genesis)
	before := s.data(writer, "before", grant)
	offline := s.data(writer, "offline", before)
	g := s.graph()
	s.add(g, grant, before, offline)
	s.wantEffective(g, true, before, offline)
	revoke := s.revoke(s.owner, writer, before)
	s.add(g, revoke)
	s.wantEffective(g, true, before)
	s.wantEffective(g, false, offline)
	// Нова видача дає писати далі, але не повертає старий запис.
	regrant := s.grant(s.owner, writer, RoleWriter, revoke)
	again := s.data(writer, "again", regrant, offline)
	s.add(g, regrant, again)
	s.wantEffective(g, true, again)
	s.wantEffective(g, false, offline)
}

// ACL-6, пункт 3: відкликання від адміна не зачіпає записів іншого адміна.
func TestAdminCannotHideAdminsWrites(t *testing.T) {
	mallory, victim := testKey(2), testKey(3)
	s := newSpace(t, nil)
	a := s.grant(s.owner, mallory, RoleAdmin, s.genesis)
	b := s.grant(s.owner, victim, RoleAdmin, a)
	work := s.data(victim, "work", b)
	g := s.graph()
	s.add(g, a, b, work, s.revoke(mallory, victim, a))
	s.wantEffective(g, true, work)
	s.add(g, s.revoke(s.owner, victim, b))
	s.wantEffective(g, false, work)
}

// T-ACL-8 (ACL-4).
func TestACL8RevokedKeyIsBlockedInOpenSpace(t *testing.T) {
	stranger := testKey(2)
	s := newSpace(t, func(m *Manifest) { m.Open = true })
	first := s.data(stranger, "first", s.genesis)
	block := s.revoke(s.owner, stranger, first)
	g := s.graph()
	s.add(g, first, block)
	s.reject(g, s.data(stranger, "spam", block), ErrForbidden)
	backdated := s.data(stranger, "backdated", first)
	s.add(g, backdated)
	s.wantEffective(g, true, first)
	s.wantEffective(g, false, backdated)
	unblock := s.grant(s.owner, stranger, RoleWriter, block)
	s.add(g, unblock, s.data(stranger, "back", unblock))
	s.add(g, s.data(testKey(3), "somebody else", block))
}

// T-ACL-9 (ACL-2).
func TestACL9GrantCannotLowerRole(t *testing.T) {
	key := testKey(2)
	s := newSpace(t, func(m *Manifest) { m.Private = true })
	admin := s.grant(s.owner, key, RoleAdmin, s.genesis)
	g := s.graph()
	s.add(g, admin)
	s.reject(g, s.grant(s.owner, key, RoleWriter, admin), ErrForbidden)
	s.reject(g, s.grant(s.owner, key, RoleReader, admin), ErrForbidden)
	revoke := s.revoke(s.owner, key, admin)
	lower := s.grant(s.owner, key, RoleWriter, revoke)
	s.add(g, revoke, lower)
	s.wantRole(g, key, RoleWriter)
	s.reject(g, s.grant(s.owner, key, RoleReader, lower), ErrForbidden)
}
