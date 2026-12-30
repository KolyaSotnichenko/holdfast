package core

import (
	"bytes"
	"encoding/binary"
	"errors"
	"testing"
)

// prefixRules це підставний рушій: «модуль» приймає payload, який починається з байтів
// самого модуля.
type prefixRules struct{ inputs [][]byte }

func (e *prefixRules) Check(module []byte) error {
	if bytes.Equal(module, []byte("broken")) {
		return errors.New("broken module")
	}
	return nil
}

func (e *prefixRules) Validate(id ID, module, input []byte) error {
	e.inputs = append(e.inputs, input)
	if id != RulesID(module) {
		return errors.New("wrong module id")
	}
	if n := binary.LittleEndian.Uint32(input[76:]); !bytes.HasPrefix(input[len(input)-int(n):], module) {
		return errors.New("bad prefix")
	}
	return nil
}

// RULE-1b: діють правила з предків операції, а не ті, що вузол знає зараз.
func TestRulesComeFromAncestors(t *testing.T) {
	s := newSpace(t, nil)
	s.engine = &prefixRules{}
	before := s.data(s.owner, "anything", s.genesis)
	a := s.op(s.owner, KindRules, EncodeRules([]byte("a")), before)
	b := s.op(s.owner, KindRules, EncodeRules([]byte("b")), a)
	off := s.op(s.owner, KindRules, EncodeRules(nil), b)
	for _, tc := range []struct {
		name string
		op   *Op
		ok   bool
	}{
		{"fits a", s.data(s.owner, "a1", a), true},
		{"breaks a", s.data(s.owner, "b1", a), false},
		{"b replaced a", s.data(s.owner, "b2", b), true},
		{"a no longer works", s.data(s.owner, "a2", b), false},
		{"concurrent with the rules", s.data(s.owner, "zzz", before), true},
		{"switched off", s.data(s.owner, "zzz", off), true},
		{"broken module", s.op(s.owner, KindRules, EncodeRules([]byte("broken")), off), false},
		// Правила стосуються лише data (RULE-2b).
		{"acl is not checked", s.op(s.owner, KindACL, ACLChange{Key: PublicKeyOf(testKey(9)), Role: RoleWriter}.Encode(), a), true},
	} {
		g := s.graph()
		s.add(g, before, a, b, off)
		if _, err := g.Add(tc.op); (err == nil) != tc.ok {
			t.Errorf("%s: got %v, want ok=%v", tc.name, err, tc.ok)
		}
	}
}

// RULE-1b: із двох паралельних операцій rules діє остання в порядку OP-6, однакова за
// будь-якого порядку доставки.
func TestConcurrentRulesFollowCanonicalOrder(t *testing.T) {
	s := newSpace(t, nil)
	s.engine = &prefixRules{}
	a := s.op(s.owner, KindRules, EncodeRules([]byte("a")), s.genesis)
	b := s.op(s.owner, KindRules, EncodeRules([]byte("b")), s.genesis)
	good, bad := "b", "a"
	if a.ID().Compare(b.ID()) > 0 {
		good, bad = bad, good
	}
	for _, order := range [][]*Op{{a, b}, {b, a}} {
		g := s.graph()
		s.add(g, order...)
		s.add(g, s.data(s.owner, good, a, b))
		if _, err := g.Add(s.data(s.owner, bad, a, b)); !errors.Is(err, ErrRejected) {
			t.Errorf("got %v, want ErrRejected", err)
		}
		if got := string(g.Rules()); got != good {
			t.Errorf("Rules() = %q, want %q", got, good)
		}
	}
}

// RULE-1b: хеш у маніфесті закріплює перший модуль.
func TestManifestNamesTheFirstModule(t *testing.T) {
	id := RulesID([]byte("a"))
	s := newSpace(t, func(m *Manifest) { m.Rules = &id })
	s.engine = &prefixRules{}
	g := s.graph()
	if _, err := g.Add(s.data(s.owner, "a", s.genesis)); !errors.Is(err, ErrRejected) {
		t.Errorf("data before the rules: got %v, want ErrRejected", err)
	}
	if _, err := g.Add(s.op(s.owner, KindRules, EncodeRules([]byte("b")), s.genesis)); !errors.Is(err, ErrBadRules) {
		t.Errorf("another first module: got %v, want ErrBadRules", err)
	}
	a := s.op(s.owner, KindRules, EncodeRules([]byte("a")), s.genesis)
	s.add(g, a, s.data(s.owner, "a", a))
	s.add(g, s.op(s.owner, KindRules, EncodeRules([]byte("b")), a))
}

func TestRulesNeedAnEngine(t *testing.T) {
	s := newSpace(t, nil)
	if _, err := s.graph().Add(s.op(s.owner, KindRules, EncodeRules([]byte("a")), s.genesis)); !errors.Is(err, ErrBadRules) {
		t.Errorf("got %v, want ErrBadRules", err)
	}
}

// RULE-2a: розклад байтів входу є частиною формату.
func TestRuleInputLayout(t *testing.T) {
	s := newSpace(t, nil)
	e := &prefixRules{}
	s.engine = e
	writer := testKey(2)
	grant := s.op(s.owner, KindACL, ACLChange{Key: PublicKeyOf(writer), Role: RoleWriter}.Encode(), s.genesis)
	rules := s.op(s.owner, KindRules, EncodeRules([]byte("h")), grant)
	op := s.data(writer, "hi", rules)
	s.add(s.graph(), grant, rules, op)

	want := []byte{1, 0, 0, 0, 2, 0, 0, 0}
	author, owner := PublicKeyOf(writer), PublicKeyOf(s.owner)
	id, parent := op.ID(), rules.ID()
	want = append(append(want, author[:]...), id[:]...)
	want = append(want, 1, 0, 0, 0, 2, 0, 0, 0)
	want = append(append(want, parent[:]...), owner[:]...)
	want = append(want, 4, 0, 0, 0, byte(len(rules.Payload())), 0, 0, 0, 'h', 'i')
	if len(e.inputs) != 1 || !bytes.Equal(e.inputs[0], want) {
		t.Errorf("got  %x\nwant %x", e.inputs, want)
	}
}
