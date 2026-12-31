package sync

import (
	"bytes"
	"errors"
	"slices"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/net"
	"github.com/KolyaSotnichenko/holdfast/internal/store"
)

// Config це параметри синхронізації.
type Config struct {
	PageBytes   int           // розмір сторінки (SYNC-1)
	PullTimeout time.Duration // скільки чекати на сторінку
	PullTries   int           // скільки разів поспіль повторювати запит
}

// DefaultConfig це типові значення.
var DefaultConfig = Config{PageBytes: 1 << 20, PullTimeout: 10 * time.Second, PullTries: 6}

var (
	// ErrEvicted: операцію викинуто з буфера, бо забракло місця (OP-4a).
	ErrEvicted = errors.New("sync: evicted while waiting for parents")
	errOrder   = errors.New("sync: stored operations out of order")
)

// Handler вирішує за вузол те, що різниться для хоста й клієнта.
type Handler interface {
	// Admit каже, чи можна зберігати простір із таким genesis.
	Admit(s *Space, genesis *core.Op) net.Code
	// Room каже, чи є місце ще на size байтів від from.
	Room(s *Space, from net.NodeID, op *core.Op, size int) net.Code
	// Accepted: операція щойно потрапила до графа, але ще не на диск.
	Accepted(s *Space, op *core.Op, from net.NodeID)
	// Rejected: операція ніколи не стане валідною або її викинуто з буфера.
	Rejected(s *Space, id core.ID, from net.NodeID, err error)
	// Durable: операція пройшла fsync.
	Durable(s *Space, id core.ID)
}

// Space це локальна копія одного простору.
type Space struct {
	id  core.ID
	cfg Config
	env Env
	com *Committer
	h   Handler

	g       *core.Graph // nil, доки немає genesis
	durable map[core.ID]bool
	bytes   int
	dropped bool

	heads    []core.ID // кеш для графа з headsLen операцій
	headsLen int

	claims map[net.NodeID][]core.ID // останні голови, які оголосив вузол
	seq    uint64
	pull   *pull
}

// pull це запит, на який чекаємо.
type pull struct {
	from  net.NodeID
	seq   uint64
	tries int
	had   int // скільки операцій було на момент запиту
}

// Outcome каже, що сталося з отриманою операцією. Порожній Code означає, що її
// прийнято, вона вже була або чекає на батьків.
type Outcome struct {
	ID   core.ID
	Code net.Code
}

// NewSpace створює порожню копію.
func NewSpace(id core.ID, cfg Config, env Env, com *Committer, h Handler) *Space {
	return &Space{id: id, cfg: cfg, env: env, com: com, h: h,
		durable: map[core.ID]bool{}, claims: map[net.NodeID][]core.ID{}}
}

func (s *Space) ID() core.ID { return s.id }

// Graph повертає граф або nil, доки genesis не отримано.
func (s *Space) Graph() *core.Graph { return s.g }

// Bytes повертає розмір прийнятих операцій і тих, що чекають на батьків.
func (s *Space) Bytes() int {
	if s.g == nil {
		return 0
	}
	return s.bytes + s.g.PendingBytes()
}

// Durable каже, чи пройшла операція fsync.
func (s *Space) Durable(id core.ID) bool { return s.durable[id] }

// Syncing каже, що копія ще наздоганяє інші.
func (s *Space) Syncing() bool { return s.g == nil || s.pull != nil }

// Pulling каже, що є запит, на який ще чекаємо.
func (s *Space) Pulling() bool { return s.pull != nil }

// Len повертає кількість операцій у графі.
func (s *Space) Len() int {
	if s.g == nil {
		return 0
	}
	return s.g.Len()
}

// Heads повертає голови графа. Змінювати їх не можна.
func (s *Space) Heads() []core.ID {
	if n := s.Len(); n != s.headsLen {
		s.heads, s.headsLen = s.g.Heads(), n
	}
	return s.heads
}

// Claimed повертає відомі нам операції, які вузол node визнав своїми: голови з його
// останнього повідомлення та їхніх предків.
func (s *Space) Claimed(node net.NodeID) []core.ID {
	if s.g == nil {
		return nil
	}
	return s.g.Ancestors(s.claims[node])
}

// Restore додає операцію, прочитану з диска під час запуску.
func (s *Space) Restore(raw []byte) error {
	op, err := core.Decode(raw)
	if err != nil {
		return err
	}
	if s.g == nil {
		if s.g, err = core.NewGraph(op, core.Limits{}, s.env.Rules); err != nil {
			return err
		}
	} else if res, err := s.g.Add(op); err != nil {
		return err
	} else if res.Status != core.StatusAccepted {
		return errOrder
	}
	s.bytes += len(raw)
	s.durable[op.ID()] = true
	return nil
}

// Drop зупиняє роботу з копією. Видалити її з диска має той, хто викликає.
func (s *Space) Drop() { s.dropped, s.pull = true, nil }

// Announce надсилає свої голови.
func (s *Space) Announce(to net.NodeID, invite, reply bool) {
	s.env.Send(to, &net.Heads{Space: s.id, Heads: s.Heads(), Invite: invite, Reply: reply})
}

// HandleHeads відповідає своїми головами й запитує те, чого бракує (SYNC-1). Без answer
// лише запитує: у приватного простору чужинцеві голів не показують (PRIV-5).
func (s *Space) HandleHeads(from net.NodeID, m *net.Heads, answer bool) {
	s.claim(from, m.Heads)
	if answer && !m.Reply {
		s.Announce(from, false, true)
	}
	if s.pull == nil && s.lacks(from) {
		s.sendPull(from, 1)
	}
}

// maxClaims обмежує кількість вузлів, чиї голови пам'ятаємо (NET-6): нових ключів
// зловмисник може зробити скільки завгодно.
const maxClaims = 64

// claim запам'ятовує голови вузла. Коли місця бракує, забуває когось поза пулом,
// але хостів пулу не забуває ніколи.
func (s *Space) claim(from net.NodeID, heads []core.ID) {
	if _, known := s.claims[from]; !known && len(s.claims) >= maxClaims {
		var pool []*core.Grant
		if s.g != nil {
			pool = s.g.Pool()
		}
		var victim *net.NodeID
		for n := range s.claims {
			if slices.ContainsFunc(pool, func(g *core.Grant) bool { return g.Host() == n }) ||
				s.pull != nil && s.pull.from == n {
				continue
			}
			if victim == nil || bytes.Compare(n[:], victim[:]) < 0 { // сталий вибір потрібен симулятору
				victim = &n
			}
		}
		if victim == nil {
			return
		}
		delete(s.claims, *victim)
	}
	s.claims[from] = heads
}

// Heard повертає голови з останнього повідомлення вузла, якщо ми їх пам'ятаємо.
func (s *Space) Heard(node net.NodeID) (heads []core.ID, ok bool) {
	heads, ok = s.claims[node]
	return heads, ok
}

// lacks каже, чи оголосив вузол голови, яких ми не маємо.
func (s *Space) lacks(from net.NodeID) bool {
	return slices.ContainsFunc(s.claims[from], func(id core.ID) bool { return s.g == nil || !s.g.Has(id) })
}

// HandlePull відповідає сторінкою. Каже, чи вона остання.
func (s *Space) HandlePull(from net.NodeID, m *net.Pull) (last bool) {
	reply := &net.Ops{Space: s.id, Seq: m.Seq}
	more := false
	if s.g != nil {
		var ops []*core.Op
		ops, more = s.g.Page(m.Have, s.cfg.PageBytes)
		for _, op := range ops {
			reply.Ops = append(reply.Ops, op.Encode())
		}
	}
	s.env.Send(from, reply)
	return !more
}

func (s *Space) sendPull(from net.NodeID, tries int) {
	if s.dropped {
		return
	}
	s.seq++
	p := &pull{from: from, seq: s.seq, tries: tries, had: s.Len()}
	s.pull = p
	s.env.Send(from, &net.Pull{Space: s.id, Seq: p.seq, Have: s.Heads()})
	s.env.Clock.After(s.cfg.PullTimeout, func() {
		if s.pull == p {
			s.pullTimedOut(p)
		}
	})
}

// pullTimedOut повторює запит, за змоги в іншого вузла.
func (s *Space) pullTimedOut(p *pull) {
	s.pull = nil
	if p.tries >= s.cfg.PullTries {
		return // наступні голови почнуть спочатку
	}
	if next, ok := s.source(p.from); ok {
		s.sendPull(next, p.tries+1)
	}
}

// source обирає вузол, який має те, чого нам бракує. Вузол avoid береться
// останнім.
func (s *Space) source(avoid net.NodeID) (net.NodeID, bool) {
	var nodes []net.NodeID
	for n := range s.claims {
		if n != avoid && s.lacks(n) {
			nodes = append(nodes, n)
		}
	}
	if len(nodes) == 0 {
		return avoid, s.lacks(avoid)
	}
	return slices.MinFunc(nodes, func(a, b net.NodeID) int { return bytes.Compare(a[:], b[:]) }), true
}

// HandleOps перевіряє й додає отримані операції. Якщо оголошених голів усе ще бракує,
// просить наступну сторінку.
func (s *Space) HandleOps(from net.NodeID, m *net.Ops) []Outcome {
	outcomes := make([]Outcome, 0, len(m.Ops))
	for _, raw := range m.Ops {
		outcomes = append(outcomes, s.add(from, raw))
	}
	if p := s.pull; p != nil && m.Seq == p.seq && from == p.from {
		s.pull = nil
		if s.Len() == p.had {
			delete(s.claims, from) // цей вузол нам не допоміг
		}
	}
	if s.pull == nil {
		if next, ok := s.source(from); ok {
			s.sendPull(next, 1)
		}
	}
	return outcomes
}

// add перевіряє одну операцію до запису (SYNC-2).
func (s *Space) add(from net.NodeID, raw []byte) Outcome {
	id := core.IDOf(raw)
	if s.g != nil && s.g.Has(id) {
		return Outcome{ID: id}
	}
	if s.g == nil && id != s.id {
		return Outcome{id, net.CodeNotHeld}
	}
	op, err := core.Decode(raw)
	if err != nil {
		s.h.Rejected(s, id, from, err)
		return Outcome{id, net.CodeInvalid}
	}
	if s.g == nil {
		if op.Kind() != core.KindGenesis {
			return Outcome{id, net.CodeInvalid}
		}
		if code := s.h.Admit(s, op); code != "" {
			return Outcome{id, code}
		}
	}
	if code := s.h.Room(s, from, op, len(raw)); code != "" {
		return Outcome{id, code}
	}
	if s.insert(from, op) != nil {
		return Outcome{id, net.CodeInvalid}
	}
	return Outcome{ID: id}
}

// Append додає власну операцію вузла self.
func (s *Space) Append(self net.NodeID, op *core.Op) error { return s.insert(self, op) }

func (s *Space) insert(from net.NodeID, op *core.Op) error {
	if s.g == nil {
		g, err := core.NewGraph(op, core.Limits{}, s.env.Rules)
		if err != nil {
			return err
		}
		s.g = g
		s.keep(from, op)
		return nil
	}
	res, err := s.g.Add(op)
	for _, id := range res.Accepted {
		s.keep(from, s.g.Get(id))
	}
	for _, r := range res.Rejected {
		s.h.Rejected(s, r.ID, from, r.Err)
	}
	for _, id := range res.Evicted {
		s.h.Rejected(s, id, from, ErrEvicted)
	}
	if err != nil {
		s.h.Rejected(s, op.ID(), from, err)
		return err
	}
	if res.Status == core.StatusPending && !slices.Contains(s.claims[from], op.ID()) {
		// Хто надіслав операцію, той має і її предків.
		s.claim(from, append(slices.Clone(s.claims[from]), op.ID()))
	}
	return nil
}

// keep ставить прийняту операцію в чергу на диск.
func (s *Space) keep(from net.NodeID, op *core.Op) {
	raw, id := op.Encode(), op.ID()
	s.bytes += len(raw)
	s.com.Put(store.Record{Space: s.id, ID: id, Raw: raw}, func() {
		if !s.dropped {
			s.durable[id] = true
			s.h.Durable(s, id)
		}
	})
	s.h.Accepted(s, op, from)
}
