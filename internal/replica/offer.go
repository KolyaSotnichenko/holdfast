package replica

import (
	"io"
	"slices"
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

// relayed це прохання, яке хост передав і чекає на відповідь.
type relayed struct {
	asker, host net.NodeID
	owner       core.PublicKey
	at          time.Time
}

const (
	maxRelayed   = 1024 // NET-6
	maxRelayedBy = 8    // від одного вузла
	relayWait    = 15 * time.Second
	maxRelays    = 3 // стількох посередників клієнт просить про один хост
)

// handleAskVia передає прохання далі або, якщо воно вже до нас, відповідає на нього (HOST-7f).
func (h *Host) handleAskVia(from net.NodeID, m *net.AskVia) {
	if m.Host == h.self {
		if !slices.Contains(h.peers(), from) {
			return
		}
		if g := h.offerTo(from, m.Owner); g != nil {
			h.env.Send(from, &net.OfferVia{Host: h.self, Owner: m.Owner, Grant: g.Encode()})
		}
		return
	}
	if h.view.status(m.Host) != Alive || !h.introduces(from, m.Host) {
		return
	}
	now := h.env.Clock.Now()
	by := 0
	h.relayed = slices.DeleteFunc(h.relayed, func(r relayed) bool {
		old := now.Sub(r.at) >= relayWait || r.asker == from && r.host == m.Host && r.owner == m.Owner
		if !old && r.asker == from {
			by++
		}
		return old
	})
	if by >= maxRelayedBy || len(h.relayed) >= maxRelayed {
		return
	}
	h.relayed = append(h.relayed, relayed{from, m.Host, m.Owner, now})
	h.env.Send(m.Host, m)
}

// introduces каже, чи є простір, який вузол asker може читати і який тримає host.
func (h *Host) introduces(asker, host net.NodeID) bool {
	for _, sp := range h.spaces {
		if sp.Graph() != nil && slices.Contains(hostsOf(sp.Graph().Pool()), host) && h.mayRead(sp, asker) {
			return true
		}
	}
	return false
}

func (h *Host) handleOfferVia(from net.NodeID, m *net.OfferVia) {
	if from != m.Host {
		return
	}
	now := h.env.Clock.Now()
	h.relayed = slices.DeleteFunc(h.relayed, func(r relayed) bool {
		if r.host != from || r.owner != m.Owner {
			return false
		}
		if now.Sub(r.at) < relayWait {
			h.env.Send(r.asker, m)
		}
		return true
	})
}

// AskSpace просить у хостів місце для своїх просторів: напряму (HOST-7a) і через хости, з
// якими вони мають спільний пул (HOST-7f). Відповіді отримає OnOffer, від одного хоста їх може
// бути дві.
func (c *Client) AskSpace(hosts ...net.NodeID) {
	owner := core.PublicKeyOf(c.author)
	for _, h := range hosts {
		c.env.Send(h, &net.Ask{Owner: owner})
	}
	// Хост старої версії закриває потік на невідомому повідомленні, тож прямі прохання йдуть першими.
	for _, h := range hosts {
		for _, relay := range c.relays(h, hosts) {
			c.env.Send(relay, &net.AskVia{Host: h, Owner: owner})
		}
	}
}

// relays повертає, кого просити передати прохання хосту host: спершу тих, хто є з ним в одному
// пулі, а далі решту asked. Чи знає посередник цей хост, він перевірить сам.
func (c *Client) relays(host net.NodeID, asked []net.NodeID) []net.NodeID {
	var near []net.NodeID
	for _, sp := range c.spaces {
		if sp.Graph() == nil {
			continue
		}
		if pool := hostsOf(sp.Graph().Pool()); slices.Contains(pool, host) {
			near = append(near, pool...)
		}
	}
	var nodes []net.NodeID
	for _, n := range append(uniqueExcept(near, c.self), asked...) {
		if len(nodes) < maxRelays && n != host && c.view.status(n) == Alive && !slices.Contains(nodes, n) {
			nodes = append(nodes, n)
		}
	}
	return nodes
}

// Acquaintances повертає хости всіх просторів, відкритих у клієнті (HOST-7d).
func (c *Client) Acquaintances() []net.NodeID { return c.peers() }

func (c *Client) handleOffer(host net.NodeID, raw []byte) {
	if c.OnOffer == nil {
		return
	}
	if len(raw) == 0 {
		c.OnOffer(host, nil)
		return
	}
	g, err := core.DecodeGrant(raw)
	if err != nil || g.Host() != host || g.Owner != core.PublicKeyOf(c.author) {
		return // підробка: справжня відповідь ще може надійти
	}
	c.OnOffer(host, g)
}
