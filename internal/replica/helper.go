package replica

import (
	"crypto/ed25519"
	"errors"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/net"
	"github.com/KolyaSotnichenko/holdfast/internal/sync"
)

// Помічник на телефоні (LC-9): той самий клієнт, але без ключа людини. Він лише тримає копії
// та віддає їх хостам.

// ErrNoAuthor: помічник не створює операцій (LC-9b).
var ErrNoAuthor = errors.New("replica: a helper does not write")

// NewHelper відновлює помічника з диска. limit це скільки байтів операцій він може тримати.
func NewHelper(node ed25519.PrivateKey, limit int, cfg Config, env sync.Env, obs Observer) (*Client, error) {
	return newClient(node, nil, limit, cfg, env, obs)
}

// Hold відкриває простір із доведеннями доступу, які людина підписала для цього вузла.
func (c *Client) Hold(id core.ID, hosts []net.NodeID, proofs []*net.Access) {
	c.space(id).proofs = proofs
	c.Open(id, hosts)
}

// Forget припиняє тримати простір і видаляє його з диска.
func (c *Client) Forget(id core.ID) {
	sp := c.spaces[id]
	if sp == nil {
		return
	}
	sp.Drop()
	c.com.Drop(id)
	delete(c.spaces, id)
	c.watchPools()
}

// Bytes повертає, скільки байтів операцій тримає клієнт.
func (c *Client) Bytes() (n int) {
	for _, sp := range c.spaces {
		n += sp.Bytes()
	}
	return n
}

// Over каже, що копія простору не вмістилася в межу.
func (c *Client) Over(id core.ID) bool { return c.spaces[id] != nil && c.spaces[id].over }

// Retry дає просторові ще одну спробу після того, як звільнилося місце.
func (c *Client) Retry(id core.ID) {
	if sp := c.spaces[id]; sp != nil {
		sp.over = false
		sp.announced = sp.announced.Add(-c.cfg.HeadsEvery)
	}
}

// Settled каже, що зараз помічникові нема чого робити з простором: сам він має все, а кожен
// активний хост, який відповідає, оголосив повну копію.
func (c *Client) Settled(id core.ID) bool {
	sp := c.spaces[id]
	if sp == nil || sp.Syncing() || !c.reachable(sp) {
		return false
	}
	for _, n := range c.view.active(sp.Graph()) {
		if c.view.status(n) == Alive && !c.view.complete[hostSpace{n, id}] {
			return false
		}
	}
	return true
}
