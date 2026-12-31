package node

import (
	"context"
	"crypto/ed25519"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/link"
	hnet "github.com/KolyaSotnichenko/holdfast/internal/net"
	"github.com/KolyaSotnichenko/holdfast/internal/net/p2p"
	"github.com/KolyaSotnichenko/holdfast/internal/replica"
)

var loopback = []string{"/ip4/127.0.0.1/udp/0/quic-v1", "/ip4/127.0.0.1/tcp/0"}

func options(t *testing.T, dir string, bootstrap []string) Options {
	return Options{Dir: dir, Replica: replica.DefaultConfig.Faster(20), Listen: loopback, Bootstrap: bootstrap,
		Logf: func(f string, a ...any) { t.Logf(f, a...) }}
}

func startHost(t *testing.T, dir string, bootstrap []string) *Host {
	t.Helper()
	h, err := OpenHost(options(t, dir, bootstrap))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	return h
}

func startClient(t *testing.T, dir string, bootstrap []string) *Client {
	t.Helper()
	c, err := OpenClient(options(t, dir, bootstrap), func(replica.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c
}

func until(t *testing.T, what string, done func() bool) {
	t.Helper()
	for end := time.Now().Add(60 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if done() {
			return
		}
	}
	t.Fatalf("%s: not in 60 s", what)
}

// newSpace створює простір на хостах.
func newSpace(t *testing.T, c *Client, r, w uint64, hosts ...*Host) core.ID {
	t.Helper()
	var codes []string
	for _, h := range hosts {
		code, err := h.Allow(core.GrantTerms{Owner: c.User(), Quota: 1 << 30})
		if err != nil {
			t.Fatal(err)
		}
		codes = append(codes, code)
	}
	id, err := c.Create(core.Manifest{R: r, W: w}, nil, codes)
	if err != nil {
		t.Fatal(err)
	}
	until(t, "space saved", func() bool { return c.saved(id) })
	return id
}

func (c *Client) saved(id core.ID) bool {
	unsaved := 1
	c.Do(func(r *replica.Client) error { _, unsaved = r.Queued(id); return nil })
	return unsaved == 0
}

func (c *Client) write(t *testing.T, id core.ID, text string) (op core.ID) {
	t.Helper()
	if err := c.Do(func(r *replica.Client) error {
		o, err := r.Append(id, core.KindData, []byte(text))
		if err == nil {
			op = o.ID()
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return op
}

func (c *Client) has(space, op core.ID) (ok bool) {
	c.Do(func(r *replica.Client) error {
		sp := r.Space(space)
		ok = sp != nil && sp.Graph() != nil && sp.Graph().Has(op)
		return nil
	})
	return ok
}

// T-NET-5a: щойно Introduced дозволив клієнтові піти, кожен активний хост уже знає адресу
// запасного. Heartbeat хостів тут довгий, тож покладатися на нього не можна.
func TestNET5aHostsMeetBeforeTheAuthorLeaves(t *testing.T) {
	var hosts []*Host
	for range 4 {
		opts := options(t, t.TempDir(), nil)
		opts.Replica = replica.DefaultConfig
		h, err := OpenHost(opts)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { h.Close() })
		hosts = append(hosts, h)
	}
	c := startClient(t, t.TempDir(), nil)
	id := newSpace(t, c, 3, 2, hosts...)
	start := time.Now()
	until(t, "hosts introduced", func() bool { return c.Introduced(id) })
	took := time.Since(start)
	c.Close()
	if limit := 3 * c.opts.Replica.Heartbeat; took >= limit {
		t.Errorf("left after the limit of %s, not when the hosts met", limit)
	}
	for _, h := range hosts {
		var active bool
		h.loop.do(func() { active = h.host.Space(id) != nil })
		for _, other := range hosts {
			if active && other != h && len(h.net.AddrsOf(other.ID())) == 0 {
				t.Errorf("host %s does not know where %s is", h.ID(), other.ID())
			}
		}
	}
}

// T-NET-2 (NET-3, REP-6a): самозванець оголошує себе в DHT хостом простору й охоче
// підписує квитанції. Клієнт бачить його серед підказок, але хостом не вважає.
func TestNET2ForgedDHTRecord(t *testing.T) {
	seed := startHost(t, t.TempDir(), nil)
	boot := seed.Addrs()
	owner := startClient(t, t.TempDir(), boot)
	hosts := []*Host{startHost(t, t.TempDir(), boot), startHost(t, t.TempDir(), boot)}
	space := newSpace(t, owner, 2, 2, hosts...)

	key := ed25519.NewKeyFromSeed(make([]byte, 32))
	fake := core.PublicKeyOf(key)
	writes := make(chan string, 1000)
	var liar *p2p.Transport
	ready := make(chan struct{})
	liar, err := p2p.New(p2p.Config{Key: key, Listen: loopback, Bootstrap: boot}, func(from hnet.NodeID, raw []byte) {
		<-ready
		m, err := hnet.Decode(raw)
		if err != nil {
			return
		}
		switch m := m.(type) {
		case *hnet.Ops:
			if m.Receipts {
				writes <- m.Name()
			}
		case *hnet.Ping:
			liar.Send(from, hnet.ProtoHost, hnet.Encode(&hnet.Pong{}))
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	close(ready)
	defer liar.Close()
	ctx := context.Background()
	until(t, "forged record", func() bool { return liar.Provide(ctx, space) == nil })

	// Читач знає лише SpaceID.
	reader := startClient(t, t.TempDir(), boot)
	until(t, "reader sees the liar and a real host in the DHT", func() bool {
		found := reader.net.FindHosts(ctx, space)
		return slices.Contains(found, fake) && len(found) > 1
	})
	if _, err := reader.Join(link.EncodeSpace(space, nil)); err != nil {
		t.Fatal(err)
	}
	op := owner.write(t, space, "hello")
	until(t, "reader found the space by its id", func() bool { return reader.has(space, op) })

	// Квитанція від чужого вузла, навіть справжня, нічого не додає.
	for _, h := range hosts {
		h.Close()
	}
	op = owner.write(t, space, "nobody stores this")
	receipt := hnet.Encode(&hnet.Receipt{Raw: core.SignReceipt(key, space, op).Encode()})
	reader.write(t, newSpaceID(t, reader), "x") // клієнт живий і приймає записи
	if _, err := owner.net.AddAddrs(liar.Addrs()); err != nil {
		t.Fatal(err)
	}
	owner.net.Send(fake, hnet.ProtoHost, hnet.Encode(&hnet.Ping{}))
	until(t, "liar is connected to the owner", func() bool { return liar.Connected(ownerNode(t, owner)) })
	for range 20 {
		liar.Send(ownerNode(t, owner), hnet.ProtoStore, receipt)
		time.Sleep(20 * time.Millisecond)
	}
	if owner.saved(space) {
		t.Error("a receipt from an outsider made the write saved")
	}
	for _, c := range []*Client{owner, reader} {
		c.Do(func(r *replica.Client) error {
			if st, _ := r.Status(space); slices.Contains(st.Active, fake) {
				t.Error("the liar is in the active set")
			}
			return nil
		})
	}
	select {
	case w := <-writes:
		t.Errorf("client sent a %s to the liar", w)
	default:
	}
}

// newSpaceID створює локальний простір без хостів.
func newSpaceID(t *testing.T, c *Client) (id core.ID) {
	t.Helper()
	if err := c.Do(func(r *replica.Client) error {
		op, err := r.Create(core.Manifest{R: 1, W: 1})
		if err == nil {
			id = op.ID()
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

func ownerNode(t *testing.T, c *Client) hnet.NodeID {
	t.Helper()
	key, err := loadKey(filepath.Join(c.opts.Dir, fileNodeKey), false)
	if err != nil {
		t.Fatal(err)
	}
	return core.PublicKeyOf(key)
}

// T-STORE-3 (STORE-3): згода й відмова переживають перезапуск. Відмова вже у файлі,
// коли Leave повертається.
func TestSTORE3ConsentsSurviveRestart(t *testing.T) {
	dir := t.TempDir()
	h := startHost(t, dir, nil)
	code, err := h.Allow(core.GrantTerms{Owner: core.PublicKey{1}, Quota: 7})
	if err != nil {
		t.Fatal(err)
	}
	g, addrs, err := link.DecodeGrant(code)
	if err != nil || len(addrs) == 0 || g.Host() != h.ID() || g.Quota != 7 {
		t.Fatalf("bad code: %+v, %v, %v", g, addrs, err)
	}
	h.Close()

	h = startHost(t, dir, nil)
	if s, err := h.Status(); err != nil || len(s.Grants) != 1 || s.Grants[0].Withdrawn {
		t.Fatalf("status after restart: %+v, %v", s, err)
	}
	if err := h.Leave(g.ID()); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, fileConsents))
	if err != nil {
		t.Fatal(err)
	}
	if saved, err := replica.DecodeConsents(raw); err != nil || !saved.Withdrawn(g) {
		t.Errorf("withdrawal is not in the file: %v", err)
	}
	if err := h.Leave(g.ID()); !errors.Is(err, ErrUnknownGrant) {
		t.Errorf("second Leave: %v", err)
	}
}

// STORE-3, STORE-4: якщо зберегти відмову не вдалося, хост зупиняється.
func TestUnsavedConsentStopsTheHost(t *testing.T) {
	h := startHost(t, t.TempDir(), nil)
	disk := errors.New("disk is gone")
	h.loop.do(func() { h.consents.OnChange = func() { h.fail(disk) } })
	if _, err := h.Allow(core.GrantTerms{Owner: core.PublicKey{1}}); !errors.Is(err, disk) {
		t.Errorf("err = %v", err)
	}
	select {
	case <-h.Failed():
	case <-time.After(10 * time.Second):
		t.Error("host still works")
	}
}

// Без файлу зі згодами хост видалив би всі дані, тому він не запускається.
func TestMissingConsentsAreAnError(t *testing.T) {
	dir := t.TempDir()
	startHost(t, dir, nil).Close()
	if err := os.Remove(filepath.Join(dir, fileConsents)); err != nil {
		t.Fatal(err)
	}
	if h, err := OpenHost(options(t, dir, nil)); !errors.Is(err, ErrNoConsents) {
		t.Errorf("err = %v", err)
		h.Close()
	}
}

// T-REP-12 (REP-5b): після розходження годинників хост починає спочатку, але всі
// дані на місці й запис працює далі.
func TestREP12ClockJumpRestartsTheLogic(t *testing.T) {
	skew := make(chan time.Duration, 1)
	skew <- 0
	h, err := openHost(options(t, t.TempDir(), nil), func() (time.Duration, time.Time) {
		mono, wall := systemClocks()
		s := <-skew
		skew <- s
		return mono, wall.Add(s)
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { h.Close() })
	c := startClient(t, t.TempDir(), nil)
	space := newSpace(t, c, 1, 1, h)
	var before *replica.Host
	h.loop.do(func() { before = h.host })
	ops := []core.ID{c.write(t, space, "before the sleep")}
	<-skew
	skew <- 4 * time.Minute
	ops = append(ops, c.write(t, space, "after the sleep"))
	until(t, "writes saved", func() bool { return c.saved(space) })
	h.loop.do(func() {
		if h.host == before {
			t.Error("the logic was not restarted")
		}
		for _, op := range ops {
			if !h.host.Space(space).Durable(op) {
				t.Error("operation is lost")
			}
		}
	})
}

func TestClockWatch(t *testing.T) {
	var mono time.Duration
	wall := time.Unix(1_900_000_000, 0)
	w := newClockWatch(func() (time.Duration, time.Time) { return mono, wall })
	step := func(m, r time.Duration) bool {
		mono, wall = mono+m, wall.Add(r)
		return w.jumped()
	}
	for range 1000 { // звичайне підлаштування годинника
		if step(30*time.Second, 30*time.Second+15*time.Millisecond) {
			t.Fatal("slow drift is a jump")
		}
	}
	if !step(time.Second, time.Hour) || step(time.Second, time.Second) {
		t.Error("sleep must be noticed once")
	}
	if !step(time.Second, -time.Hour) {
		t.Error("clock set back must be noticed")
	}
}

// T-OPS-2 (OPS-4): без токена хост нічого не робить і нічого не розповідає.
func TestOPS2ControlNeedsToken(t *testing.T) {
	dir, other := t.TempDir(), t.TempDir()
	h := startHost(t, dir, nil)
	startHost(t, other, nil)
	if resp, err := Call(dir, Request{Cmd: "status"}); err != nil || resp.Status.Node != h.ID().String() {
		t.Fatalf("status: %+v, %v", resp, err)
	}
	token := filepath.Join(dir, fileToken)
	foreign, err := os.ReadFile(filepath.Join(other, fileToken))
	if err != nil {
		t.Fatal(err)
	}
	for name, content := range map[string][]byte{"empty": nil, "foreign": foreign} {
		if err := os.WriteFile(token, content, 0o600); err != nil {
			t.Fatal(err)
		}
		for _, cmd := range []string{"status", "stop"} {
			resp, err := Call(dir, Request{Cmd: cmd})
			if err == nil || !strings.Contains(err.Error(), "bad token") || resp.Status != nil {
				t.Errorf("%s token, %s: %+v, %v", name, cmd, resp, err)
			}
		}
	}
	select {
	case <-h.StopRequested():
		t.Error("stopped without a token")
	default:
	}
	for _, f := range []string{fileToken, fileSocket, fileNodeKey, fileConsents, fileData} {
		if info, err := os.Stat(filepath.Join(dir, f)); err != nil || info.Mode().Perm()&0o077 != 0 {
			t.Errorf("%s is open to others: %v, %v", f, info.Mode(), err)
		}
	}
}

// Пул можна змінити на ходу: дані переходять на новий хост.
func TestPoolChanges(t *testing.T) {
	a, b, c := startHost(t, t.TempDir(), nil), startHost(t, t.TempDir(), nil), startHost(t, t.TempDir(), nil)
	owner := startClient(t, t.TempDir(), nil)
	space := newSpace(t, owner, 2, 1, a, b)
	op := owner.write(t, space, "text")
	until(t, "saved", func() bool { return owner.saved(space) })
	code, err := c.Allow(core.GrantTerms{Space: space, Quota: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	if err := owner.AddHosts(space, []string{code}); err != nil {
		t.Fatal(err)
	}
	if err := owner.DropHost(space, a.ID()); err != nil {
		t.Fatal(err)
	}
	until(t, "new host has the data", func() (ok bool) {
		c.loop.do(func() { sp := c.host.Space(space); ok = sp != nil && sp.Durable(op) })
		return ok
	})
	if err := owner.DropHost(space, b.ID()); err != nil {
		t.Fatal(err)
	}
	if err := owner.DropHost(space, c.ID()); !errors.Is(err, replica.ErrFewHosts) {
		t.Errorf("empty pool: %v", err)
	}
	if _, err := owner.Create(core.Manifest{R: 3, W: 2}, nil, []string{code}); !errors.Is(err, replica.ErrFewHosts) {
		t.Errorf("one host for W = 2: %v", err)
	}
}
