package replica

import (
	"crypto/sha256"
	"slices"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/net"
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
}

type hostSpace struct {
	host  net.NodeID
	space core.ID
}

func newView(self net.NodeID, cfg *Config, now func() time.Time) *view {
	return &view{self: self, cfg: cfg, now: now, seen: map[net.NodeID]time.Time{}, left: map[core.ID]bool{},
		full: map[net.NodeID][]core.ID{}, unreliable: map[hostSpace]bool{}}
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
		}
	}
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
}

func (v *view) spaceStatus(g *core.Graph) SpaceStatus {
	return SpaceStatus{v.active(g), len(v.eligible(g)) < int(g.Manifest().R)}
}
