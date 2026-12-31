package replica

import (
	"io"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/net"
)

// Offer це межі, у яких хост сам дає місце тим, хто попросить (HOST-7). Нульовий Offer
// означає, що не дає.
type Offer struct {
	Quota uint64 // байтів одній людині
	Total uint64 // байтів усім разом
}

const (
	offersPerOrigin = 5 // нових ключів за offerWindow з однієї адреси (HOST-7b)
	offerWindow     = 24 * time.Hour
	maxOrigins      = 4096 // NET-6
)

// Offer повертає чинні межі роздачі, скільки байтів уже обіцяно і скільком людям.
func (c *Consents) Offer(now time.Time) (o Offer, promised uint64, people int) {
	for _, g := range c.grants {
		if c.offered[g.ID()] && c.leaves[g.ID()] == nil && !expired(g, now) {
			promised, people = promised+g.Quota, people+1
		}
	}
	return c.offer, promised, people
}

// Offered каже, чи хост роздав цю згоду сам.
func (c *Consents) Offered(g *core.Grant) bool { return c.offered[g.ID()] }

// SetOffer змінює межі роздачі. Уже даних згод не чіпає (HOST-7c).
func (h *Host) SetOffer(o Offer) {
	if h.consents.offer != o {
		h.consents.offer = o
		h.consents.changed()
	}
}

func (h *Host) handleAsk(from net.NodeID, m *net.Ask) {
	reply := &net.Offer{}
	if g := h.offerTo(from, m.Owner); g != nil {
		reply.Grant = g.Encode()
	}
	// Налаштування могли не записатися на диск. Тоді вузол уже зупинено, і Send мовчить.
	h.env.Send(from, reply)
}

// offerTo повертає згоду для власника або nil (HOST-7a, HOST-7b).
func (h *Host) offerTo(from net.NodeID, owner core.PublicKey) *core.Grant {
	now := h.env.Clock.Now()
	if h.consents.banned[owner] {
		return nil
	}
	// Простору з нульовим ID не буває, тож так знаходяться лише згоди для власника.
	if g := h.consents.active(core.ID{}, owner, now); g != nil && g.Owner == owner {
		return g
	}
	o, promised, _ := h.consents.Offer(now)
	if o.Quota == 0 || o.Quota > o.Total || promised > o.Total-o.Quota || !h.admitOrigin(from, now) {
		return nil
	}
	terms := core.GrantTerms{Owner: owner, Quota: o.Quota}
	if _, err := io.ReadFull(h.env.Rand, terms.Nonce[:]); err != nil {
		return nil
	}
	g, err := core.SignGrant(h.key, terms)
	if err != nil {
		return nil // нульовий ключ власника
	}
	h.consents.offered[g.ID()] = true
	h.consents.Give(g)
	return g
}

// admitOrigin рахує нові згоди для мережевої адреси вузла.
func (h *Host) admitOrigin(from net.NodeID, now time.Time) bool {
	if h.Origin == nil {
		return true
	}
	origin := h.Origin(from)
	if origin == "" {
		return false // з'єднання вже закрито, відповісти однаково нікому
	}
	for o, times := range h.recent {
		if now.Sub(times[len(times)-1]) >= offerWindow {
			delete(h.recent, o)
		}
	}
	var recent []time.Time
	for _, at := range h.recent[origin] {
		if now.Sub(at) < offerWindow {
			recent = append(recent, at)
		}
	}
	if len(recent) >= offersPerOrigin || recent == nil && len(h.recent) >= maxOrigins {
		return false
	}
	h.recent[origin] = append(recent, now)
	return true
}

// AskSpace просить у хоста місце для своїх просторів (HOST-7a). Відповідь отримає
// OnOffer.
func (c *Client) AskSpace(host net.NodeID) {
	c.env.Send(host, &net.Ask{Owner: core.PublicKeyOf(c.author)})
}

func (c *Client) handleOffer(from net.NodeID, m *net.Offer) {
	if c.OnOffer == nil {
		return
	}
	if len(m.Grant) == 0 {
		c.OnOffer(from, nil)
		return
	}
	g, err := core.DecodeGrant(m.Grant)
	if err != nil || g.Host() != from || g.Owner != core.PublicKeyOf(c.author) {
		g = nil
	}
	c.OnOffer(from, g)
}
