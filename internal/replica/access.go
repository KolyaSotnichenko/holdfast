package replica

import (
	"crypto/ed25519"
	"slices"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/net"
	"github.com/KolyaSotnichenko/holdfast/internal/sync"
	"github.com/KolyaSotnichenko/holdfast/internal/vault"
)

// Доступ до приватного простору (розділ 13 SPEC): хост віддає його лише своїм (PRIV-5), а
// клієнт шифрує й розшифровує вміст.

const (
	maxKeysPerNode = 2               // ключ людини й ключ запрошення
	accessAgain    = 5 * time.Second // не частіше доводимо доступ хосту, який відмовив
)

// ErrOpenPrivate: писати всім і читати лише своїм водночас не можна.
var ErrOpenPrivate = core.ErrBadManifest

// mayRead каже, чи віддавати простір вузлу node.
func (h *Host) mayRead(sp *held, node net.NodeID) bool {
	g := sp.Graph()
	if g == nil || !g.Manifest().Private || slices.Contains(hostsOf(g.Pool()), node) {
		return true
	}
	return slices.ContainsFunc(sp.readers[node], func(k core.PublicKey) bool { return g.Role(k) != core.RoleNone })
}

func (h *Host) handleAccess(from net.NodeID, m *net.Access) {
	sp := h.spaces[m.Space]
	if sp == nil || sp.Graph() == nil || slices.Contains(sp.readers[from], m.Key) ||
		sp.Graph().Role(m.Key) == core.RoleNone || !core.VerifyAccess(m.Key, m.Space, from, m.Sig) {
		return
	}
	keys := sp.readers[from]
	if keys == nil && len(sp.readers) >= maxSubs { // NET-6
		for n := range sp.readers {
			if _, active := sp.subs[n]; !active {
				delete(sp.readers, n)
			}
		}
		if len(sp.readers) >= maxSubs {
			return
		}
	}
	if len(keys) == maxKeysPerNode {
		keys = keys[1:]
	}
	sp.readers[from] = append(slices.Clone(keys), m.Key)
}

func (h *Host) refuseAccess(space core.ID, to net.NodeID) {
	h.env.Send(to, &net.Refuse{Space: space, Code: net.CodeNoAccess})
}

// SetGuest запам'ятовує ключ запрошення: доки людину не впустили, приватний простір їй
// віддають лише за ним.
func (c *Client) SetGuest(id core.ID, guest ed25519.PrivateKey) { c.space(id).guest = guest }

// prove доводить хосту, що простір можна нам віддавати (PRIV-5).
func (c *Client) prove(to net.NodeID, sp *opened) {
	for _, p := range sp.proofs {
		c.env.Send(to, p)
	}
	for _, key := range []ed25519.PrivateKey{sp.guest, c.author} {
		if key != nil {
			c.env.Send(to, &net.Access{Space: sp.ID(), Key: core.PublicKeyOf(key), Sig: core.SignAccess(key, sp.ID(), c.self)})
		}
	}
}

func (c *Client) role(sp *opened) core.Role {
	if sp.Graph() == nil || c.author == nil {
		return core.RoleNone
	}
	return sp.Graph().Role(core.PublicKeyOf(c.author))
}

func isPrivate(s *sync.Space) bool { return s.Graph() != nil && s.Graph().Manifest().Private }

// announce надсилає хосту свої голови, а для приватного простору спершу доводить доступ.
func (c *Client) announce(sp *opened, to net.NodeID, invite bool) {
	if isPrivate(sp.Space) {
		c.prove(to, sp)
	}
	sp.Announce(to, invite, false)
}

// denied: хост не віддає простір, бо не знає, хто ми. Клієнт, який щойно відкрив посилання,
// ще й сам не знав, що простір приватний.
func (c *Client) denied(from net.NodeID, sp *opened) {
	now := c.env.Clock.Now()
	if last, ok := sp.proved[from]; ok && now.Sub(last) < accessAgain {
		return
	}
	if len(sp.proved) >= maxKnown {
		clear(sp.proved)
	}
	sp.proved[from] = now
	c.prove(from, sp)
	sp.Announce(from, false, false)
}

// serves каже, чи віддавати вузлу свою копію: приватний простір лише хостам його пулу.
func (c *Client) serves(sp *opened, to net.NodeID) bool {
	return !isPrivate(sp.Space) || slices.Contains(hostsOf(sp.Graph().Pool()), to)
}

// keys повертає ключі приватного простору або nil, якщо простір не приватний.
func (c *Client) keys(sp *opened) *vault.Vault {
	if sp.vault == nil && c.author != nil && isPrivate(sp.Space) {
		v, err := vault.New(c.author, sp.Graph(), c.env.Rand)
		if err != nil {
			panic(err) // ключ людини завжди має правильний розмір
		}
		sp.vault = v
	}
	return sp.vault
}

// Read повертає вміст операції data, у приватному просторі розшифрований.
func (c *Client) Read(op *core.Op) ([]byte, error) {
	sp := c.spaces[op.Space()]
	if sp == nil || sp.Graph() == nil {
		return nil, ErrUnknownSpace
	}
	if c.author == nil && isPrivate(sp.Space) {
		return nil, ErrNoAuthor
	}
	if v := c.keys(sp); v != nil {
		return v.Open(op)
	}
	return op.Payload(), nil
}

// HasKey каже, чи може людина шифрувати записи простору. У неприватному це не потрібно.
func (c *Client) HasKey(id core.ID) bool {
	sp := c.spaces[id]
	if sp == nil || sp.Graph() == nil || c.author == nil && isPrivate(sp.Space) {
		return false
	}
	v := c.keys(sp)
	return v == nil || v.Ready()
}

// Name повертає ім'я з прохання про доступ, порожнє, якщо прочитати його не можна.
func (c *Client) Name(id core.ID, r core.JoinRequest) string {
	if sp := c.spaces[id]; sp != nil && len(r.Boxes) > 0 {
		if v := c.keys(sp); v != nil {
			return v.Name(r)
		}
	}
	return r.Name
}

// shareKeys створює операції keys, яких бракує: перший ключ, новий після відкликання або
// скриньки для тих, кого щойно впустили (PRIV-2c, PRIV-3). Робить це лише власник чи адмін.
func (c *Client) shareKeys(sp *opened) error {
	if !isPrivate(sp.Space) {
		return nil
	}
	if role := c.role(sp); role != core.RoleOwner && role != core.RoleAdmin {
		return nil
	}
	for {
		payload, err := c.keys(sp).Plan()
		if err != nil || payload == nil {
			return err
		}
		if _, err := c.appendBy(c.author, sp, core.KindKeys, payload); err != nil {
			return err
		}
	}
}
