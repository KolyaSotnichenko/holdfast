package core

import (
	"crypto/ed25519"
	"errors"
	"math/rand/v2"
	"slices"
	"testing"
)

// space допомагає тестам підписувати операції для одного графа.
type space struct {
	t       testing.TB
	owner   ed25519.PrivateKey
	genesis *Op
	engine  RulesEngine
}

func newSpace(t testing.TB, change func(*Manifest)) *space {
	owner := testKey(1)
	m := testManifest(owner)
	if change != nil {
		change(&m)
	}
	return &space{t: t, owner: owner, genesis: genesisOp(t, owner, m)}
}

func (s *space) graph() *Graph {
	s.t.Helper()
	g, err := NewGraph(s.genesis, Limits{}, s.engine)
	if err != nil {
		s.t.Fatal(err)
	}
	return g
}

func (s *space) op(key ed25519.PrivateKey, kind Kind, payload []byte, parents ...*Op) *Op {
	s.t.Helper()
	return mustSign(s.t, key, Body{Space: s.genesis.ID(), Parents: sortedIDs(parents...), Kind: kind, Payload: payload})
}

func (s *space) data(key ed25519.PrivateKey, text string, parents ...*Op) *Op {
	s.t.Helper()
	payload := []byte(text)
	if s.genesis.manifest.Private {
		payload = Envelope{CT: append(make([]byte, tagSize), text...)}.Encode()
	}
	return s.op(key, KindData, payload, parents...)
}

func sortedIDs(ops ...*Op) []ID {
	ids := make([]ID, len(ops))
	for i, op := range ops {
		ids[i] = op.ID()
	}
	slices.SortFunc(ids, ID.Compare)
	return ids
}

func (s *space) add(g *Graph, ops ...*Op) {
	s.t.Helper()
	for _, op := range ops {
		if res, err := g.Add(op); err != nil || res.Status != StatusAccepted {
			s.t.Fatalf("Add: status %v, error %v", res.Status, err)
		}
	}
}

func (s *space) reject(g *Graph, op *Op, want error) {
	s.t.Helper()
	res, err := g.Add(op)
	if !errors.Is(err, want) || res.Status != StatusRejected {
		s.t.Errorf("Add: status %v, error %v, want %v", res.Status, err, want)
	}
	if g.Has(op.ID()) {
		s.t.Error("a rejected operation is in the graph")
	}
}

// T-OP-4 (OP-4).
func TestOP4ParentFromAnotherSpaceRejected(t *testing.T) {
	a := newSpace(t, nil)
	b := newSpace(t, func(m *Manifest) { m.Nonce[0]++ })
	foreign := b.data(b.owner, "foreign", b.genesis)
	mixed := a.data(a.owner, "mixed", a.genesis, foreign)
	below := a.data(a.owner, "below", mixed)

	t.Run("operation of another space", func(t *testing.T) {
		a.reject(a.graph(), foreign, ErrWrongSpace)
		a.reject(a.graph(), b.genesis, ErrWrongSpace)
	})
	t.Run("foreign parent seen first", func(t *testing.T) {
		g := a.graph()
		a.reject(g, foreign, ErrWrongSpace)
		a.reject(g, mixed, ErrInvalidParent)
		a.reject(g, below, ErrInvalidParent)
	})
	t.Run("foreign parent seen last", func(t *testing.T) {
		g := a.graph()
		for _, op := range []*Op{below, mixed} {
			if res, err := g.Add(op); err != nil || res.Status != StatusPending {
				t.Fatalf("status %v, error %v, want pending", res.Status, err)
			}
		}
		res, err := g.Add(foreign)
		if !errors.Is(err, ErrWrongSpace) {
			t.Fatalf("got %v, want ErrWrongSpace", err)
		}
		var got []ID
		for _, r := range res.Rejected {
			if !errors.Is(r.Err, ErrInvalidParent) {
				t.Errorf("waiting operation: got %v, want ErrInvalidParent", r.Err)
			}
			got = append(got, r.ID)
		}
		if !slices.Equal(got, []ID{mixed.ID(), below.ID()}) {
			t.Errorf("rejected %v, want mixed and below", got)
		}
		if g.Len() != 1 {
			t.Errorf("graph has %d operations, want only genesis", g.Len())
		}
	})
}

// OP-4.
func TestUnknownParentsWait(t *testing.T) {
	s := newSpace(t, nil)
	a := s.data(s.owner, "a", s.genesis)
	b := s.data(s.owner, "b", a)
	c := s.data(s.owner, "c", a, b)
	g := s.graph()

	res, err := g.Add(c)
	if err != nil || res.Status != StatusPending || !slices.Equal(res.Missing, sortedIDs(a, b)) {
		t.Fatalf("c: %+v, %v", res, err)
	}
	// Самої b вже не бракує: c тепер потрібна лише a.
	if res, _ := g.Add(b); res.Status != StatusPending || !slices.Equal(res.Missing, sortedIDs(a)) {
		t.Fatalf("b: %+v", res)
	}
	if res, _ := g.Add(c); res.Status != StatusPending || !slices.Equal(res.Missing, sortedIDs(a)) {
		t.Fatalf("c again: %+v", res)
	}
	if g.Has(c.ID()) || g.Len() != 1 {
		t.Fatal("a waiting operation must not be in the graph")
	}
	res, err = g.Add(a)
	if err != nil || !slices.Equal(res.Accepted, []ID{a.ID(), b.ID(), c.ID()}) {
		t.Fatalf("a: %+v, %v", res, err)
	}
	if res, _ := g.Add(a); res.Status != StatusKnown || len(res.Accepted) != 0 {
		t.Fatalf("a again: %+v", res)
	}
	if !slices.Equal(g.Heads(), sortedIDs(c)) {
		t.Errorf("heads %v, want c", g.Heads())
	}
}

// OP-4: буфер обмежений, а викинута операція може повернутися.
func TestPendingBufferIsBounded(t *testing.T) {
	s := newSpace(t, nil)
	a := s.data(s.owner, "a", s.genesis)
	waiting := []*Op{s.data(s.owner, "1", a), s.data(s.owner, "2", a), s.data(s.owner, "3", a)}
	size := len(waiting[0].Encode())
	for name, limits := range map[string]Limits{
		"by count": {PendingOps: 2, PendingBytes: 1 << 20},
		"by bytes": {PendingOps: 100, PendingBytes: 2 * size},
	} {
		t.Run(name, func(t *testing.T) {
			g, err := NewGraph(s.genesis, limits, nil)
			if err != nil {
				t.Fatal(err)
			}
			var evicted []ID
			for _, op := range waiting {
				res, _ := g.Add(op)
				evicted = append(evicted, res.Evicted...)
			}
			if !slices.Equal(evicted, []ID{waiting[0].ID()}) {
				t.Fatalf("evicted %v, want the oldest", evicted)
			}
			if s.add(g, a); g.Len() != 4 {
				t.Fatalf("graph has %d operations, want 4", g.Len())
			}
			s.add(g, waiting[0])
		})
	}
}

// OP-6 на графі, де топологічний порядок і порядок ID розходяться.
func TestCanonicalOrder(t *testing.T) {
	s := newSpace(t, nil)
	x := s.data(s.owner, "x", s.genesis)
	y := s.data(s.owner, "y", s.genesis)
	if x.ID().Compare(y.ID()) > 0 {
		x, y = y, x
	}
	// Дитина y, менша за x, все одно має стояти після y.
	var z *Op
	for i := 0; z == nil || z.ID().Compare(x.ID()) > 0; i++ {
		z = s.data(s.owner, string(rune('a'+i)), y)
	}
	g := s.graph()
	s.add(g, y, z, x)
	want := []ID{s.genesis.ID(), x.ID(), y.ID(), z.ID()}
	if got := g.Order(); !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}

// randomOps будує історію кількох авторів, де є й заборонені операції, і
// операції під ними, і паралельні зміни прав.
func randomOps(s *space, rng *rand.Rand, n int) []*Op {
	keys := []ed25519.PrivateKey{s.owner, testKey(2), testKey(3), testKey(4)}
	roles := []Role{RoleWriter, RoleWriter, RoleAdmin, RoleGuest}
	ops := []*Op{s.genesis}
	seen := map[ID]bool{}
	guide := s.graph() // лише допомагає вибирати батьків
	valid := []*Op{s.genesis}
	add := func(op *Op) {
		if seen[op.ID()] { // однакові поля дають однакову операцію
			return
		}
		seen[op.ID()] = true
		ops = append(ops, op)
		if _, err := guide.Add(op); err == nil {
			valid = append(valid, op)
		}
	}
	for len(ops) < n {
		var parents []*Op
		for range 1 + rng.IntN(3) {
			// Здебільшого будуємо на валідних операціях, інакше невалідним
			// буде майже все. Беремо недавні, щоб граф був глибокий і широкий.
			from := valid
			if rng.IntN(15) == 0 {
				from = ops
			}
			back := 1 + rng.IntN(min(len(from), 12))
			if p := from[len(from)-back]; !slices.Contains(parents, p) {
				parents = append(parents, p)
			}
		}
		// Частіше беремо власника, щоб більшість історії була валідна.
		key := keys[max(0, rng.IntN(len(keys)+1)-1)]
		if rng.IntN(6) == 0 {
			add(s.join(key, testKey(9), string(rune('a'+len(ops))), parents...))
			continue
		}
		if rng.IntN(2) == 0 {
			add(s.data(key, string(rune('a'+len(ops))), parents...))
			continue
		}
		change := ACLChange{Key: PublicKeyOf(keys[1+rng.IntN(3)]), Revoke: rng.IntN(2) == 0}
		if !change.Revoke {
			change.Role = roles[rng.IntN(len(roles))]
		}
		add(s.op(key, KindACL, change.Encode(), parents...))
	}
	return ops[1:]
}

// T-OP-5 (OP-5, OP-6, INV-3, INV-4): будь-який порядок доставки дає той самий
// граф, порядок і ролі, і вони збігаються з буквальним прочитанням SPEC.
func TestOP5DeliveryOrderDoesNotMatter(t *testing.T) {
	closed := newSpace(t, nil)
	open := newSpace(t, func(m *Manifest) { m.Open = true })
	accepted, rejected, ineffective := 0, 0, 0
	for seed := range uint64(300) {
		rng := rand.New(rand.NewPCG(seed, 5))
		s := closed
		if seed%4 == 3 {
			s = open
		}
		ops := randomOps(s, rng, 30)
		model := newModel(s.genesis, ops)
		accepted += len(model.valid)
		rejected += len(ops) + 1 - len(model.valid)
		wantOrder := model.order(model.valid)
		var wantEffective []ID
		for _, id := range wantOrder {
			if model.effective(id) {
				wantEffective = append(wantEffective, id)
			}
		}
		ineffective += len(wantOrder) - len(wantEffective)
		for range 5 {
			rng.Shuffle(len(ops), func(i, j int) { ops[i], ops[j] = ops[j], ops[i] })
			g := s.graph()
			for _, op := range ops {
				g.Add(op)
				if rng.IntN(4) == 0 {
					g.Add(ops[rng.IntN(len(ops))]) // дублікати й передчасні операції
				}
			}
			if got := g.Order(); !slices.Equal(got, wantOrder) {
				t.Fatalf("seed %d: order differs from the model:\n got %v\nwant %v", seed, got, wantOrder)
			}
			if got := g.Effective(); !slices.Equal(got, wantEffective) {
				t.Fatalf("seed %d: effective operations differ from the model:\n got %v\nwant %v", seed, got, wantEffective)
			}
			for n := range byte(4) {
				key := PublicKeyOf(testKey(n + 1))
				if got, want := g.Role(key), model.role(model.valid, key); got != want {
					t.Fatalf("seed %d: role of key %d is %q, want %q", seed, n+1, got, want)
				}
			}
		}
	}
	// Захист від генератора, який перестав щось перевіряти.
	if accepted < 1000 || rejected < 1000 || ineffective < 200 {
		t.Errorf("generator is lopsided: %d accepted, %d rejected, %d ineffective", accepted, rejected, ineffective)
	}
}
