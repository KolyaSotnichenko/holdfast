package p2p

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	stdnet "net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/libp2p/go-libp2p/core/protocol"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/net"
)

type message struct {
	from net.NodeID
	raw  string
}

// testNode це вузол, який запам'ятовує отримане.
type testNode struct {
	*Transport
	id net.NodeID

	mu  sync.Mutex
	got []message
}

func key(name string) ed25519.PrivateKey {
	return ed25519.NewKeyFromSeed([]byte(fmt.Sprintf("%-32s", name)))
}

var loopback = []string{"/ip4/127.0.0.1/udp/0/quic-v1", "/ip4/127.0.0.1/udp/0/webrtc-direct", "/ip4/127.0.0.1/tcp/0"}

func start(t *testing.T, name string, change func(*Config)) *testNode {
	t.Helper()
	cfg := Config{Key: key(name), Listen: loopback}
	if change != nil {
		change(&cfg)
	}
	n := &testNode{id: core.PublicKeyOf(cfg.Key)}
	var err error
	n.Transport, err = New(cfg, func(from net.NodeID, raw []byte) {
		n.mu.Lock()
		defer n.mu.Unlock()
		n.got = append(n.got, message{from, string(raw)})
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { n.Close() })
	return n
}

func asClient(c *Config) { c.Listen = nil }

func (n *testNode) has(from net.NodeID, raw []byte) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	for _, m := range n.got {
		if m == (message{from, string(raw)}) {
			return true
		}
	}
	return false
}

func (n *testNode) learn(t *testing.T, addrs []string) {
	t.Helper()
	if _, err := n.AddAddrs(addrs); err != nil {
		t.Fatal(err)
	}
}

// until повторює step, доки він не поверне true: транспорт має право губити
// повідомлення.
func until(t *testing.T, what string, step func() bool) {
	t.Helper()
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(50 * time.Millisecond) {
		if step() {
			return
		}
	}
	t.Fatalf("%s: not in 30 s", what)
}

func send(from, to *testNode, m net.Message) func() bool {
	raw := net.Encode(m)
	return func() bool {
		from.Send(to.id, m.Protocol(), raw)
		return to.has(from.id, raw)
	}
}

func TestBothDirectionsOverOneConnection(t *testing.T) {
	for _, network := range []string{"quic-v1", "webrtc-direct", "tcp"} {
		t.Run(network, func(t *testing.T) {
			host := start(t, "host", nil)
			client := start(t, "client", asClient)
			for _, a := range host.Addrs() {
				if strings.Contains(a, network) {
					client.learn(t, []string{a})
				}
			}
			until(t, "client to host", send(client, host, &net.Ping{}))
			// Адреси клієнта немає, відповідь іде тим самим з'єднанням (D-11).
			until(t, "host to client", send(host, client, &net.Pong{}))
			big := &net.Ops{Seq: 1, Ops: [][]byte{bytes.Repeat([]byte{7}, 1<<20)}}
			until(t, "a full page", send(host, client, big))
			if got := client.Addrs(); len(got) != 0 {
				t.Errorf("client announces addresses %v", got)
			}
		})
	}
}

// T-NET-3 (NET-2a): поганий потік закривають, а інші повідомлення й далі доходять.
func TestNET3BadFramesAreDropped(t *testing.T) {
	host := start(t, "host", nil)
	peer := start(t, "peer", asClient)
	peer.learn(t, host.Addrs())
	until(t, "connection", send(peer, host, &net.Ping{}))

	ping := net.Encode(&net.Ping{})
	for name, frame := range map[string][]byte{
		"oversized":      binary.AppendUvarint(nil, maxFrame+1),
		"endless length": bytes.Repeat([]byte{0xff}, 20),
		"wrong protocol": append(binary.AppendUvarint(nil, uint64(len(ping))), ping...),
		"garbage":        {3, 0xff, 0xff, 0xff},
		"empty":          {0},
	} {
		s, err := peer.host.NewStream(context.Background(), host.host.ID(), protocol.ID(net.ProtoSync))
		if err != nil {
			t.Fatal(err)
		}
		s.Write(frame)
		s.SetReadDeadline(time.Now().Add(10 * time.Second))
		if _, err := s.Read(make([]byte, 1)); err == nil || os.IsTimeout(err) {
			t.Errorf("%s: stream is still open (%v)", name, err)
		}
	}
	host.mu.Lock()
	for _, m := range host.got {
		if m.raw != string(ping) {
			t.Errorf("handler got %x", m.raw)
		}
	}
	n := len(host.got)
	host.mu.Unlock()
	until(t, "messages after bad streams", func() bool {
		peer.Send(host.id, net.ProtoHost, ping)
		host.mu.Lock()
		defer host.mu.Unlock()
		return len(host.got) > n
	})
}

// T-NET-4 (NET-5): хости не знають адрес одне одного й не мають DHT, але спільний
// клієнт з'єднаний з обома. Адреси самого клієнта ніхто не роздає.
func TestNET4HostsMeetThroughAClient(t *testing.T) {
	a, b := start(t, "a", nil), start(t, "b", nil)
	client := start(t, "client", asClient)
	client.learn(t, append(a.Addrs(), b.Addrs()...))
	until(t, "client to a", send(client, a, &net.Ping{}))
	until(t, "client to b", send(client, b, &net.Ping{}))
	until(t, "a to b", send(a, b, &net.Ping{}))
	if len(a.AddrsOf(b.id)) == 0 {
		t.Error("a did not remember the address of b")
	}
	until(t, "b knows a", func() bool { b.Send(a.id, net.ProtoHost, net.Encode(&net.Pong{})); return len(b.AddrsOf(a.id)) > 0 })
	if got := a.AddrsOf(client.id); len(got) != 0 {
		t.Errorf("a knows addresses of the client: %v", got)
	}
}

// Підказка з чужою адресою не дає видати себе за інший вузол.
func TestWrongAddressDoesNotImpersonate(t *testing.T) {
	liar, victim := start(t, "liar", nil), start(t, "victim", nil)
	client := start(t, "client", asClient)
	for _, a := range liar.Addrs() {
		base, _, _ := strings.Cut(a, "/p2p/")
		client.learn(t, []string{base + "/p2p/" + victim.host.ID().String()})
	}
	for range 20 {
		client.Send(victim.id, net.ProtoHost, net.Encode(&net.Ping{}))
		time.Sleep(50 * time.Millisecond)
	}
	liar.mu.Lock()
	defer liar.mu.Unlock()
	if len(liar.got) != 0 || client.Connected(victim.id) {
		t.Error("message for the victim reached the liar")
	}
}

// Вузол, який перезапустився на іншому порту, знаходять знову, а книга переживає
// перезапуск.
func TestReconnectAfterRestart(t *testing.T) {
	path := filepath.Join(t.TempDir(), "addrs")
	host := start(t, "host", nil)
	client := start(t, "client", func(c *Config) { c.Listen, c.BookPath = nil, path })
	client.learn(t, host.Addrs())
	until(t, "first message", send(client, host, &net.Ping{}))
	addrs := host.Addrs()
	host.Close()
	client.Close()

	fixed := func(c *Config) {
		c.Listen = nil
		for _, a := range addrs {
			base, _, _ := strings.Cut(a, "/p2p/")
			c.Listen = append(c.Listen, base)
		}
	}
	host = start(t, "host", fixed)
	client = start(t, "client", func(c *Config) { c.Listen, c.BookPath = nil, path })
	until(t, "after both restarted", send(client, host, &net.Ping{}))
	host.Close()
	host = start(t, "host", fixed)
	until(t, "after the host restarted", send(client, host, &net.Ping{}))
}

// NET-3, NET-3a: пошук простору й адреси через DHT.
func TestDHTFindsHosts(t *testing.T) {
	seed := start(t, "seed", nil)
	withSeed := func(c *Config) { c.Bootstrap = seed.Addrs() }
	host := start(t, "host", withSeed)
	client := start(t, "client", func(c *Config) { c.Listen = nil; withSeed(c) })
	space := core.ID{1, 2, 3}
	ctx := context.Background()
	until(t, "provide", func() bool { return host.Provide(ctx, space) == nil })
	until(t, "host found", func() bool {
		found := client.FindHosts(ctx, space)
		return len(found) == 1 && found[0] == host.id
	})
	until(t, "message by NodeID only", send(client, host, &net.Ping{}))
	if key := spaceKey(space); bytes.Contains(key.Bytes(), space[:]) {
		t.Error("DHT key reveals the SpaceID")
	}
}

// LC-5: адреса WebRTC не міняється після перезапуску, інакше старі посилання не
// працювали б. Зовнішню адресу для браузерів вузол виводить із адреси QUIC.
func TestBrowserAddressIsStable(t *testing.T) {
	addrs := func() (out []string) {
		n := start(t, "host", func(c *Config) {
			c.Listen = []string{"/ip4/127.0.0.1/udp/0/quic-v1", "/ip4/127.0.0.1/udp/0/webrtc-direct"}
			c.Announce = []string{"/ip4/203.0.113.5/udp/4717/quic-v1"}
		})
		defer n.Close()
		for _, a := range n.Addrs() {
			if strings.HasPrefix(a, "/ip4/203.0.113.5/udp/4717/webrtc-direct/certhash/") {
				out = append(out, a)
			}
		}
		return out
	}
	first, second := addrs(), addrs()
	if len(first) != 1 || len(second) != 1 || first[0] != second[0] {
		t.Errorf("before %v, after %v", first, second)
	}
}

// T-LC-5 (LC-5a). Телефон перейшов в іншу мережу й прийшов знову, а старе з'єднання для
// хоста ще здається живим. Відповіді мають іти новим.
func TestLC5RepliesFollowTheNewConnection(t *testing.T) {
	t.Parallel()
	host := start(t, "host", nil)
	before := start(t, "client", asClient)
	before.learn(t, host.Addrs())
	until(t, "first connection", send(before, host, &net.Ping{}))
	until(t, "reply over it", send(host, before, &net.Pong{}))
	time.Sleep(staleAfter + 500*time.Millisecond)

	after := start(t, "client", asClient)
	after.learn(t, host.Addrs())
	until(t, "second connection", send(after, host, &net.Heads{Space: core.ID{1}}))
	until(t, "reply over the new one", send(host, after, &net.Heads{Space: core.ID{2}}))
}

// Після Close порт вільний одразу: вузол можна зупинити й запустити в тому самому процесі (GUI-8).
func TestCloseFreesThePort(t *testing.T) {
	for range 3 {
		_, key, _ := ed25519.GenerateKey(rand.Reader)
		tr, err := New(Config{Key: key, Listen: []string{"/ip4/127.0.0.1/udp/29417/quic-v1", "/ip4/127.0.0.1/udp/29417/webrtc-direct", "/ip4/127.0.0.1/tcp/29417"}},
			func(net.NodeID, []byte) {})
		if err != nil {
			t.Fatal(err)
		}
		tr.Close()
		c, err := stdnet.ListenPacket("udp", "127.0.0.1:29417")
		if err != nil {
			t.Fatal(err)
		}
		c.Close()
	}
}
