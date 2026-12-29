package replica

import (
	"slices"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/net"
)

// holdCheck перевіряє перед видаленням зайвої копії, що R хостів вищого рангу
// мають усі операції й пообіцяли їх не видаляти (REP-5a).
type holdCheck struct {
	started time.Time
	targets []*holdTarget
}

type holdTarget struct {
	node      net.NodeID
	confirmed int // стільки перших операцій графа підтверджено
	nonce     [32]byte
	ids       []core.ID // запитано зараз
}

// reviewSurplus веде зайву копію до видалення. surplus каже, що зараз хост не
// активний і має повну копію.
func (h *Host) reviewSurplus(sp *held, surplus bool) {
	now := h.env.Clock.Now()
	switch {
	case !surplus:
		sp.surplusSince, sp.check = time.Time{}, nil
		return
	case sp.surplusSince.IsZero():
		sp.surplusSince = now
	}
	if now.Sub(sp.surplusSince) < h.cfg.Surplus || now.Before(sp.promised) {
		sp.check = nil
		return
	}
	if sp.check != nil && now.Sub(sp.check.started) >= h.cfg.Hold-h.cfg.HoldMargin {
		sp.check = nil // обіцянки ось-ось закінчаться, починаємо спочатку
	}
	if sp.check == nil {
		sp.check = h.newCheck(sp, now)
		if sp.check == nil {
			return
		}
	}
	for _, t := range sp.check.targets { // нові операції та загублені відповіді
		h.askHold(sp, t)
	}
	h.finishCheck(sp)
}

// outranking повертає придатні хости вищого рангу. Якщо цей хост сам непридатний,
// вищими вважаються всі.
func (h *Host) outranking(g *core.Graph) []net.NodeID {
	hosts := h.view.eligible(g)
	if i := slices.Index(hosts, h.self); i >= 0 {
		return hosts[:i]
	}
	return hosts
}

// newCheck обирає R найвищих придатних хостів вищого рангу. Якщо їх менше, копія
// ще потрібна.
func (h *Host) newCheck(sp *held, now time.Time) *holdCheck {
	g := sp.Graph()
	r := int(g.Manifest().R)
	higher := h.outranking(g)
	c := &holdCheck{started: now}
	for _, n := range higher {
		if len(c.targets) < r && h.view.status(n) == Alive {
			c.targets = append(c.targets, &holdTarget{node: n})
		}
	}
	if len(c.targets) < r {
		return nil
	}
	return c
}

// askHold просить довести наступну частину операцій.
func (h *Host) askHold(sp *held, t *holdTarget) {
	if t.ids == nil { // інакше повторюємо запит, на який ще немає відповіді
		ids := sp.Graph().Since(t.confirmed)
		if len(ids) == 0 {
			return
		}
		t.ids, t.nonce = ids[:min(len(ids), net.MaxChallenge)], newNonce(h.env.Rand)
	}
	h.env.Send(t.node, &net.Challenge{Space: sp.ID(), Nonce: t.nonce, IDs: t.ids, Hold: true})
}

// proof каже, чи це була відповідь на запит цієї перевірки.
func (c *holdCheck) proof(h *Host, sp *held, from net.NodeID, m *net.Proof) bool {
	for _, t := range c.targets {
		if t.node != from || t.ids == nil || t.nonce != m.Nonce {
			continue
		}
		if m.Promise && proves(sp.Graph(), t.nonce, t.ids, m) {
			t.confirmed += len(t.ids)
			t.ids = nil
			h.askHold(sp, t)
		} else {
			t.ids = nil // спитаємо знову з наступним heartbeat
		}
		return true
	}
	return false
}

// finishCheck видаляє копію, якщо все підтверджено й обіцянки ще діють.
func (h *Host) finishCheck(sp *held) {
	c, now := sp.check, h.env.Clock.Now()
	if now.Before(sp.promised) || now.Sub(c.started) >= h.cfg.Hold-h.cfg.HoldMargin {
		return
	}
	var confirmed []net.NodeID
	for _, t := range c.targets {
		if t.confirmed < sp.Len() {
			return
		}
		confirmed = append(confirmed, t.node)
	}
	unfit := !slices.Contains(h.view.eligible(sp.Graph()), h.self)
	// Поки тривала перевірка, пул або придатність хостів могли змінитися.
	higher := h.outranking(sp.Graph())
	if slices.ContainsFunc(confirmed, func(n net.NodeID) bool { return !slices.Contains(higher, n) }) {
		sp.check = nil
		return
	}
	h.drop(sp, Event{Kind: EventDrop, Space: sp.ID(), Hosts: confirmed, Since: c.started, Unfit: unfit})
}
