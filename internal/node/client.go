package node

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/net"
	"github.com/KolyaSotnichenko/holdfast/internal/replica"
)

// ErrFewHosts: хостів менше, ніж квитанцій потрібно для «збережено».
var ErrFewHosts = errors.New("node: not enough hosts")

const (
	discoverEvery   = 5 * time.Second
	discoverTimeout = 20 * time.Second
)

// Client це запущений легкий клієнт.
type Client struct {
	base
	user   ed25519.PrivateKey
	client *replica.Client // належить циклу подій
}

// OpenClient запускає клієнта. Якщо теки немає, створює її разом із ключами. observe
// викликається з циклу подій: блокувати його й викликати методи Client звідти не
// можна.
func OpenClient(opts Options, observe replica.Observer) (_ *Client, err error) {
	opts.Listen, opts.Announce = nil, nil // LC-5
	fresh, err := prepareDir(opts.Dir)
	if err != nil {
		return nil, err
	}
	c := &Client{base: base{opts: opts}}
	key, err := loadKey(filepath.Join(opts.Dir, fileNodeKey), fresh)
	if err != nil {
		return nil, err
	}
	if c.user, err = loadUser(opts.Dir, fresh); err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			c.Close()
		}
	}()
	if err = c.open(key); err != nil {
		return nil, err
	}
	c.client, err = replica.NewClient(key, c.user, opts.Replica, c.newEnv(), func(e replica.Event) {
		if e.Kind == replica.EventDiskFailed {
			c.fail(e.Err)
		}
		observe(e)
	})
	if err != nil {
		return nil, err
	}
	c.proc = c.client
	c.start()
	go c.discover()
	return c, nil
}

func loadUser(dir string, create bool) (ed25519.PrivateKey, error) {
	return loadKey(filepath.Join(dir, fileUserKey), create)
}

// UserKey повертає публічний ключ користувача з теки клієнта, не запускаючи його.
// Якщо ключа ще немає, створює.
func UserKey(dir string) (core.PublicKey, error) {
	fresh, err := prepareDir(dir)
	if err != nil {
		return core.PublicKey{}, err
	}
	key, err := loadUser(dir, fresh)
	if err != nil {
		return core.PublicKey{}, err
	}
	return core.PublicKeyOf(key), nil
}

// User повертає публічний ключ користувача.
func (c *Client) User() core.PublicKey { return core.PublicKeyOf(c.user) }

// Do виконує f у циклі подій клієнта.
func (c *Client) Do(f func(*replica.Client) error) error {
	err := ErrClosed
	c.loop.do(func() {
		if err = c.err; err == nil {
			err = f(c.client)
		}
	})
	return err
}

// grants розбирає коди згод і запам'ятовує адреси хостів.
func (c *Client) grants(codes []string) ([]*core.Grant, error) {
	var grants []*core.Grant
	for _, code := range codes {
		g, addrs, err := DecodeGrant(code)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(grants, func(o *core.Grant) bool { return o.Host() == g.Host() }) {
			return nil, fmt.Errorf("%w: two codes from host %s", ErrBadCode, g.Host())
		}
		if _, err := c.net.AddAddrs(addrs); err != nil {
			return nil, err
		}
		grants = append(grants, g)
	}
	return grants, nil
}

// Create створює простір із пулом із кодів згод. Згоди мають бути для власника:
// SpaceID до створення ніхто не знає.
func (c *Client) Create(m core.Manifest, codes []string) (id core.ID, err error) {
	grants, err := c.grants(codes)
	if err != nil {
		return id, err
	}
	if uint64(len(grants)) < m.W || len(grants) > core.MaxPool {
		return id, fmt.Errorf("%w: got %d, need from %d to %d", ErrFewHosts, len(grants), m.W, core.MaxPool)
	}
	for _, g := range grants {
		if g.Owner != c.User() {
			return id, fmt.Errorf("%w: grant of host %s is not for your key %s", ErrBadCode, g.Host(), c.User())
		}
	}
	rand.Read(m.Nonce[:])
	err = c.Do(func(r *replica.Client) error {
		op, err := r.Create(m)
		if err != nil {
			return err
		}
		id = op.ID()
		_, err = r.SetHosts(id, grants)
		return err
	})
	return id, err
}

// AddHosts додає до чинного пулу хости з кодів згод. Нова згода хоста, який уже є в
// пулі, замінює стару.
func (c *Client) AddHosts(space core.ID, codes []string) error {
	added, err := c.grants(codes)
	if err != nil {
		return err
	}
	return c.changePool(space, func(pool []*core.Grant) []*core.Grant {
		pool = slices.DeleteFunc(pool, func(g *core.Grant) bool {
			return slices.ContainsFunc(added, func(a *core.Grant) bool { return a.Host() == g.Host() })
		})
		return append(pool, added...)
	})
}

// DropHost прибирає хост із пулу.
func (c *Client) DropHost(space core.ID, host net.NodeID) error {
	return c.changePool(space, func(pool []*core.Grant) []*core.Grant {
		return slices.DeleteFunc(pool, func(g *core.Grant) bool { return g.Host() == host })
	})
}

func (c *Client) changePool(space core.ID, change func([]*core.Grant) []*core.Grant) error {
	return c.Do(func(r *replica.Client) error {
		sp := r.Space(space)
		if sp == nil || sp.Graph() == nil {
			return replica.ErrUnknownSpace
		}
		pool := change(sp.Graph().Pool())
		if w := sp.Graph().Manifest().W; uint64(len(pool)) < w || len(pool) > core.MaxPool {
			return fmt.Errorf("%w: the pool would have %d, need from %d to %d", ErrFewHosts, len(pool), w, core.MaxPool)
		}
		_, err := r.SetHosts(space, pool)
		return err
	})
}

// Join відкриває простір за посиланням.
func (c *Client) Join(link string) (core.ID, error) {
	id, addrs, err := DecodeSpace(link)
	if err != nil {
		return id, err
	}
	hosts, err := c.net.AddAddrs(addrs)
	if err != nil {
		return id, err
	}
	return id, c.Do(func(r *replica.Client) error { r.Open(id, hosts); return nil })
}

// Link повертає посилання на простір з адресами активних хостів.
func (c *Client) Link(space core.ID) (string, error) {
	var active []net.NodeID
	err := c.Do(func(r *replica.Client) error {
		st, _ := r.Status(space)
		active = st.Active
		return nil
	})
	var addrs []string
	for _, n := range active {
		own := publicFirst(c.net.AddrsOf(n))
		addrs = append(addrs, own[:min(len(own), codeAddrs/max(len(active), 1))]...)
	}
	return EncodeSpace(space, addrs), err
}

// discover шукає в DHT хости просторів, у яких ніхто не відповідає (LC-3b).
func (c *Client) discover() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-c.loop.quit
		cancel()
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(discoverEvery):
		}
		var lost []core.ID
		c.Do(func(r *replica.Client) error {
			for _, id := range r.Spaces() {
				if !r.Reachable(id) {
					lost = append(lost, id)
				}
			}
			return nil
		})
		for _, id := range lost {
			attempt, done := context.WithTimeout(ctx, discoverTimeout)
			hosts := c.net.FindHosts(attempt, id)
			done()
			if len(hosts) > 0 {
				c.Do(func(r *replica.Client) error { r.Open(id, hosts); return nil })
			}
		}
	}
}
