package node

import (
	"context"
	"crypto/ed25519"
	"path/filepath"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/link"
	"github.com/KolyaSotnichenko/holdfast/internal/net"
	"github.com/KolyaSotnichenko/holdfast/internal/net/p2p"
	"github.com/KolyaSotnichenko/holdfast/internal/replica"
)

const (
	discoverEvery   = 5 * time.Second
	discoverTimeout = 20 * time.Second
)

// Client це запущений легкий клієнт.
type Client struct {
	base
	user   ed25519.PrivateKey
	client *replica.Client // належить циклу подій
	pooled time.Time       // коли востаннє змінено пул якогось простору; у циклі подій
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
	go discover(c.loop, c.net, func(f func()) error { return c.Do(func(*replica.Client) error { f(); return nil }) }, func() *replica.Client { return c.client })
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
	grants, addrs, err := link.DecodeGrants(codes)
	if err != nil {
		return nil, err
	}
	_, err = c.net.AddAddrs(addrs)
	return grants, err
}

// Create створює простір із пулом із кодів згод. module це правила застосунку, nil
// означає без правил.
func (c *Client) Create(m core.Manifest, module []byte, codes []string) (id core.ID, err error) {
	grants, err := c.grants(codes)
	if err != nil {
		return id, err
	}
	err = c.Do(func(r *replica.Client) error {
		id, err = r.CreateSpace(m, module, grants)
		c.pooled = time.Now()
		return err
	})
	return id, err
}

// AddHosts додає до чинного пулу хости з кодів згод.
func (c *Client) AddHosts(space core.ID, codes []string) error {
	grants, err := c.grants(codes)
	if err != nil {
		return err
	}
	return c.Do(func(r *replica.Client) error {
		c.pooled = time.Now()
		return r.AddHosts(space, grants)
	})
}

// Introduced каже, що активні хости нового пулу вже знають адреси решти або що чекати
// далі марно (NET-5a). Раніше завершувати роботу не варто: запасний хост ніхто б не
// знайшов.
func (c *Client) Introduced(space core.ID) bool {
	var active, pool []net.NodeID
	late := true
	c.Do(func(r *replica.Client) error {
		late = time.Since(c.pooled) > 3*c.opts.Replica.Heartbeat
		st, _ := r.Status(space)
		active = st.Active
		if sp := r.Space(space); sp != nil && sp.Graph() != nil {
			for _, g := range sp.Graph().Pool() {
				pool = append(pool, g.Host())
			}
		}
		return nil
	})
	return late || c.net.Acquainted(active, pool)
}

// DropHost прибирає хост із пулу.
func (c *Client) DropHost(space core.ID, host net.NodeID) error {
	return c.Do(func(r *replica.Client) error { return r.DropHost(space, host) })
}

// Join відкриває простір за посиланням або запрошенням. Щоб за запрошенням попросити
// доступ, є Ask.
func (c *Client) Join(invite string) (core.ID, error) {
	if link.IsInvite(invite) {
		i, err := link.DecodeInvite(invite)
		if err != nil {
			return core.ID{}, err
		}
		hosts, err := c.net.AddInviteAddrs(i.Addrs)
		if err != nil {
			return core.ID{}, err
		}
		return i.Space, c.Do(func(r *replica.Client) error {
			r.SetGuest(i.Space, ed25519.NewKeyFromSeed(i.Seed[:]))
			r.Open(i.Space, hosts)
			return nil
		})
	}
	id, addrs, err := link.DecodeSpace(invite)
	if err != nil {
		return id, err
	}
	hosts, err := c.net.AddAddrs(addrs)
	if err != nil {
		return id, err
	}
	return id, c.Do(func(r *replica.Client) error { r.Open(id, hosts); return nil })
}

// Ask просить доступ за запрошенням (ACL-10). Простір має бути вже завантажено.
func (c *Client) Ask(invite, name string) error {
	i, err := link.DecodeInvite(invite)
	if err != nil {
		return err
	}
	return c.Do(func(r *replica.Client) error { return r.Ask(i.Space, ed25519.NewKeyFromSeed(i.Seed[:]), name) })
}

// Invite повертає запрошення, за яким люди можуть просити доступ (OPS-5a).
func (c *Client) Invite(space core.ID) (string, error) {
	i := link.Invite{Space: space}
	var active []net.NodeID
	err := c.Do(func(r *replica.Client) error {
		key, err := r.Invite(space)
		if err != nil {
			return err
		}
		i.Seed = [32]byte(key.Seed())
		st, _ := r.Status(space)
		active = st.Active
		return nil
	})
	if err != nil {
		return "", err
	}
	i.Addrs = c.net.InviteAddrs(active)
	return i.Encode(), nil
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
		addrs = append(addrs, link.Pick(c.net.AddrsOf(n), func(a string) string { return a }, link.MaxAddrs/len(active))...)
	}
	return link.EncodeSpace(space, addrs), err
}

// discover шукає в DHT хости просторів, які ніхто з відомих хостів не віддає (LC-3b). do
// виконує функцію в циклі подій, client можна брати лише там.
func discover(l *loop, t *p2p.Transport, do func(func()) error, client func() *replica.Client) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		<-l.quit
		cancel()
	}()
	for {
		select {
		case <-ctx.Done():
			return
		case <-time.After(discoverEvery):
		}
		var lost []core.ID
		do(func() {
			for _, id := range client().Spaces() {
				if client().Lost(id) {
					lost = append(lost, id)
				}
			}
		})
		for _, id := range lost {
			attempt, done := context.WithTimeout(ctx, discoverTimeout)
			hosts := t.FindHosts(attempt, id)
			done()
			if len(hosts) > 0 {
				do(func() {
					if client().Space(id) != nil { // помічник міг уже відмовитися від простору
						client().Open(id, hosts)
					}
				})
			}
		}
	}
}
