package replica

import (
	"crypto/ed25519"
	"maps"
	"slices"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
)

// Consents це рішення оператора хоста: на що він погодився, від чого відмовився і
// що заблокував. Це налаштування, а не дані: вони зберігаються окремо від Store і
// мають пережити втрату диска з даними.
type Consents struct {
	// OnChange, якщо задано, викликається після кожної зміни й до того, як про неї
	// дізнається хтось інший. Тут налаштування треба зберегти (STORE-3).
	OnChange func()

	grants  []*core.Grant
	ended   map[core.ID]time.Time // коли скасовано згоду
	leaves  map[core.ID]*core.Leave
	full    map[fullKey]bool
	blocked map[core.ID]bool
	banned  map[core.PublicKey]bool
	offer   Offer
	offered map[core.ID]bool // згоди, які хост роздав сам
}

// fullKey: квоту вичерпано для простору за конкретною згодою. Нова згода починає
// облік спочатку (HOST-6a).
type fullKey struct{ grant, space core.ID }

// NewConsents повертає налаштування хоста, який ще ні на що не погодився.
func NewConsents() *Consents {
	return &Consents{ended: map[core.ID]time.Time{}, leaves: map[core.ID]*core.Leave{}, full: map[fullKey]bool{},
		blocked: map[core.ID]bool{}, banned: map[core.PublicKey]bool{}, offered: map[core.ID]bool{}}
}

func (c *Consents) changed() {
	if c.OnChange != nil {
		c.OnChange()
	}
}

// Give додає згоду, яку хост підписав.
func (c *Consents) Give(g *core.Grant) {
	c.grants = append(c.grants, g)
	c.changed()
}

// Grants повертає всі згоди, які хост давав, зокрема скасовані.
func (c *Consents) Grants() []*core.Grant { return slices.Clone(c.grants) }

// Withdrawn каже, чи скасовано згоду.
func (c *Consents) Withdrawn(g *core.Grant) bool { return c.leaves[g.ID()] != nil }

// markFull запам'ятовує, що за згодою g простір більше не вміщується (HOST-6a).
func (c *Consents) markFull(g *core.Grant, space core.ID) {
	if key := (fullKey{g.ID(), space}); !c.full[key] {
		c.full[key] = true
		c.changed()
	}
}

func (c *Consents) setBlocked(space core.ID, on bool) {
	if c.blocked[space] != on {
		setFlag(c.blocked, space, on)
		c.changed()
	}
}

func (c *Consents) setBanned(owner core.PublicKey, on bool) {
	if c.banned[owner] != on {
		setFlag(c.banned, owner, on)
		c.changed()
	}
}

func setFlag[K comparable](m map[K]bool, k K, on bool) {
	if on {
		m[k] = true
	} else {
		delete(m, k)
	}
}

// withdraw скасовує згоду.
func (c *Consents) withdraw(key ed25519.PrivateKey, g *core.Grant, now time.Time) {
	id := g.ID()
	if c.leaves[id] == nil {
		c.leaves[id], c.ended[id] = core.SignLeave(key, id), now
		c.changed()
	}
}

func (c *Consents) isBlocked(space core.ID, owner core.PublicKey) bool {
	return c.blocked[space] || c.banned[owner]
}

// Allows каже, чи діє зараз згода зберігати простір (HOST-1).
func (c *Consents) Allows(space core.ID, owner core.PublicKey, now time.Time) bool {
	return c.active(space, owner, now) != nil
}

// active повертає чинну згоду. Згода саме на простір важливіша за згоду для
// власника, новіша важливіша за старішу.
func (c *Consents) active(space core.ID, owner core.PublicKey, now time.Time) *core.Grant {
	if c.isBlocked(space, owner) {
		return nil
	}
	var best *core.Grant
	for _, g := range c.grants {
		if g.Covers(space, owner) && c.leaves[g.ID()] == nil && !expired(g, now) &&
			(best == nil || g.Space != core.ID{} || best.Space == core.ID{}) {
			best = g
		}
	}
	return best
}

// endedAt каже, коли закінчилася остання згода на простір. Нульовий час означає, що
// її ніколи не було.
func (c *Consents) endedAt(space core.ID, owner core.PublicKey) time.Time {
	var last time.Time
	for _, g := range c.grants {
		if !g.Covers(space, owner) {
			continue
		}
		end, left := c.ended[g.ID()]
		if expiry := time.Unix(int64(g.Expires), 0); g.Expires != 0 && (!left || expiry.Before(end)) {
			end = expiry
		}
		if end.After(last) {
			last = end
		}
	}
	return last
}

// mayAccept каже, чи варто починати копіювати простір, власника якого ще не
// знаємо.
func (c *Consents) mayAccept(space core.ID, now time.Time) bool {
	if c.blocked[space] {
		return false
	}
	return slices.ContainsFunc(c.grants, func(g *core.Grant) bool {
		return (g.Space == core.ID{} || g.Space == space) && c.leaves[g.ID()] == nil && !expired(g, now)
	})
}

// leaveList повертає кодування відмов у сталому порядку.
func (c *Consents) leaveList() [][]byte {
	var out [][]byte
	for _, id := range slices.SortedFunc(maps.Keys(c.leaves), core.ID.Compare) {
		out = append(out, c.leaves[id].Encode())
	}
	return out
}

// fullList повертає простори, для яких чинна згода не вміщує нових операцій.
func (c *Consents) fullList() []core.ID {
	var out []core.ID
	for k := range c.full {
		out = append(out, k.space)
	}
	slices.SortFunc(out, core.ID.Compare)
	return slices.Compact(out)
}

func expired(g *core.Grant, now time.Time) bool {
	return g.Expires != 0 && now.Unix() >= int64(g.Expires)
}
