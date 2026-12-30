package replica

import (
	"crypto/sha256"
	"maps"
	"slices"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/net"
	"github.com/KolyaSotnichenko/holdfast/internal/sync"
)

// Status це думка вузла про те, чи живий інший вузол (REP-2).
type Status int

const (
	Alive Status = iota
	Suspect
	Down
)

// Rank повертає хости за спаданням SHA-256(SpaceID || NodeID) (REP-1).
func Rank(space core.ID, hosts []net.NodeID) []net.NodeID {
	score := make(map[net.NodeID][sha256.Size]byte, len(hosts))
	for _, h := range hosts {
		score[h] = sha256.Sum256(append(slices.Clone(space[:]), h[:]...))
	}
	ranked := slices.Clone(hosts)
	slices.SortFunc(ranked, func(a, b net.NodeID) int {
		x, y := score[a], score[b]
		return slices.Compare(y[:], x[:])
	})
	return ranked
}

// view це погляд вузла на інші хости. Різні вузли можуть бачити різне, і це
// безпечно (REP-5).
type view struct {
	self net.NodeID
	cfg  *Config
	now  func() time.Time

	seen       map[net.NodeID]time.Time
	left       map[core.ID]bool // скасовані згоди
	full       map[net.NodeID][]core.ID
	unreliable map[hostSpace]bool
	complete   map[hostSpace]bool      // хости, які оголосили повну копію (REP-9a)
	behind     map[hostSpace]time.Time // відколи хост не показує всього, що ми знаємо (LC-3)
}

type hostSpace struct {
	host  net.NodeID
	space core.ID
}

func newView(self net.NodeID, cfg *Config, now func() time.Time) *view {
	return &view{self: self, cfg: cfg, now: now, seen: map[net.NodeID]time.Time{}, left: map[core.ID]bool{},
		full: map[net.NodeID][]core.ID{}, unreliable: map[hostSpace]bool{},
		complete: map[hostSpace]bool{}, behind: map[hostSpace]time.Time{}}
}

// heard фіксує ознаку життя. Враховуються лише вузли, за якими стежимо.
func (v *view) heard(node net.NodeID) {
	if _, ok := v.seen[node]; ok {
		v.seen[node] = v.now()
	}
}

// watch стежить рівно за вузлами nodes. Новий вузол спершу вважаємо живим.
func (v *view) watch(nodes []net.NodeID) {
	keep := make(map[net.NodeID]bool, len(nodes))
	for _, n := range nodes {
		keep[n] = true
		if _, ok := v.seen[n]; !ok {
			v.seen[n] = v.now()
		}
	}
	for n := range v.seen {
		if !keep[n] {
			delete(v.seen, n)
			delete(v.full, n)
			maps.DeleteFunc(v.complete, func(k hostSpace, _ bool) bool { return k.host == n })
			maps.DeleteFunc(v.behind, func(k hostSpace, _ time.Time) bool { return k.host == n })
		}
	}
}

// rounds пам'ятає, скільки операцій було під час двох останніх звірок голів. Копію
// вважаємо повною за операціями до попередньої звірки: новіші могли ще не дійти.
type rounds struct{ last, before int }

func (r *rounds) next(known int) {
	if r.last == 0 {
		r.last = known
	}
	r.before, r.last = r.last, known
}

// claimed оновлює, чи має хост повну копію, за головами, які він оголосив (REP-9a).
func (v *view) claimed(node net.NodeID, s *sync.Space, heads []core.ID, r rounds) {
	key := hostSpace{node, s.ID()}
	g := s.Graph()
	if _, watched := v.seen[node]; !watched || g == nil {
		return
	}
	since, late := v.behind[key]
	if !late {
		since = v.now()
	}
	v.behind[key] = since
	switch {
	case len(heads) == 0:
		delete(v.complete, key)
	case slices.ContainsFunc(heads, func(id core.ID) bool { return !g.Has(id) }):
		// Хост знає більше за нас. Порівняємо, коли наздоженемо.
	case covers(g, heads, r.before):
		v.complete[key] = true
		delete(v.behind, key)
	default:
		delete(v.complete, key)
	}
}

// recheck повторює claimed для хоста, про якого є сумнів. Самого сумніву не створює:
// голови могли застаріти.
func (v *view) recheck(node net.NodeID, s *sync.Space, heads []core.ID, r rounds) {
	if _, late := v.behind[hostSpace{node, s.ID()}]; late {
		v.claimed(node, s, heads, r)
	}
}

// covers каже, чи є серед heads та їхніх предків перші n операцій графа.
func covers(g *core.Graph, heads []core.ID, n int) bool {
	have := make(map[core.ID]bool, n)
	for _, id := range g.Ancestors(heads) {
		have[id] = true
	}
	return !slices.ContainsFunc(g.Since(0)[:n], func(id core.ID) bool { return !have[id] })
}

// learn запам'ятовує, що хост сказав про себе.
func (v *view) learn(node net.NodeID, state net.HostState) {
	if _, ok := v.seen[node]; !ok && node != v.self {
		return // не з наших пулів
	}
	for _, raw := range state.Leaves {
		if l, err := core.DecodeLeave(raw); err == nil && l.Host() == node {
			v.left[l.Grant()] = true
		}
	}
	v.full[node] = state.Full
}

func (v *view) status(node net.NodeID) Status {
	at, ok := v.seen[node]
	if node == v.self || !ok {
		return Alive
	}
	switch silent := v.now().Sub(at); {
	case silent >= v.cfg.Down:
		return Down
	case silent >= v.cfg.Suspect:
		return Suspect
	default:
		return Alive
	}
}

func hostsOf(grants []*core.Grant) []net.NodeID {
	hosts := make([]net.NodeID, len(grants))
	for i, g := range grants {
		hosts[i] = g.Host()
	}
	return hosts
}

// eligible повертає хости чинного пулу, які можуть зберігати простір, за рангом:
// без недоступних, без тих, чия згода не діє (HOST-2a, HOST-4a), без хостів із
// малою квотою (HOST-6a, HOST-6b) і без ненадійних (REP-8a).
func (v *view) eligible(g *core.Graph) []net.NodeID {
	space, m, now := g.Space(), g.Manifest(), v.now()
	var hosts []net.NodeID
	for _, grant := range g.Pool() {
		h := grant.Host()
		if v.left[grant.ID()] || expired(grant, now) || v.status(h) == Down ||
			grant.Space != (core.ID{}) && grant.Quota < m.MaxBytes ||
			slices.Contains(v.full[h], space) || v.unreliable[hostSpace{h, space}] {
			continue
		}
		hosts = append(hosts, h)
	}
	return Rank(space, hosts)
}

// active повертає активний набір: перші R придатних хостів, а якщо серед них
// відповідають менше ніж W, то ще й наступні, які відповідають (REP-3b).
func (v *view) active(g *core.Graph) []net.NodeID {
	hosts, m := v.eligible(g), g.Manifest()
	n := min(int(m.R), len(hosts))
	set := slices.Clone(hosts[:n])
	responding := 0
	for _, h := range set {
		if v.status(h) == Alive {
			responding++
		}
	}
	for _, h := range hosts[n:] {
		if responding >= int(m.W) {
			break
		}
		if v.status(h) == Alive {
			set = append(set, h)
			responding++
		}
	}
	return set
}

// SpaceStatus це те, що застосунок показує користувачеві про простір.
type SpaceStatus struct {
	Active   []net.NodeID
	Degraded bool // придатних хостів менше за R (REP-9)
	Copies   int  // хостів, які відповідають і мають повну копію (REP-9a)
	Want     int  // R
	// Behind: активні хости, які відповідають, але довго не показують усього, що ми
	// знаємо: щось приховують або відстали (LC-3).
	Behind []net.NodeID
}

func (v *view) spaceStatus(g *core.Graph) SpaceStatus {
	hosts, want := v.eligible(g), int(g.Manifest().R)
	st := SpaceStatus{Active: v.active(g), Degraded: len(hosts) < want, Want: want}
	for _, h := range hosts {
		if v.status(h) == Alive && v.complete[hostSpace{h, g.Space()}] {
			st.Copies++
		}
	}
	for _, h := range st.Active {
		since, late := v.behind[hostSpace{h, g.Space()}]
		if late && v.status(h) == Alive && v.now().Sub(since) > v.cfg.BehindAfter {
			st.Behind = append(st.Behind, h)
		}
	}
	return st
}
