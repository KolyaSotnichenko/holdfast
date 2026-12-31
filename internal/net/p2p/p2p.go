// Package p2p це Transport поверх libp2p: QUIC і TCP, пошук адрес і DHT (розділ 14
// SPEC). Він лише доставляє байти: кому довіряти, вирішує логіка вище.
package p2p

import (
	"context"
	"crypto/ed25519"
	"errors"
	"fmt"
	"io"
	stdnet "net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/libp2p/go-libp2p"
	dht "github.com/libp2p/go-libp2p-kad-dht"
	"github.com/libp2p/go-libp2p/core/crypto"
	"github.com/libp2p/go-libp2p/core/event"
	"github.com/libp2p/go-libp2p/core/host"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/protocol"
	rcmgr "github.com/libp2p/go-libp2p/p2p/host/resource-manager"
	"github.com/libp2p/go-libp2p/p2p/security/noise"
	libp2pquic "github.com/libp2p/go-libp2p/p2p/transport/quic"
	"github.com/libp2p/go-libp2p/p2p/transport/quicreuse"
	"github.com/libp2p/go-libp2p/p2p/transport/tcp"
	libp2pwebrtc "github.com/libp2p/go-libp2p/p2p/transport/webrtc"
	ma "github.com/multiformats/go-multiaddr"
	manet "github.com/multiformats/go-multiaddr/net"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/link"
	"github.com/KolyaSotnichenko/holdfast/internal/net"
)

// Config описує вузол мережі.
type Config struct {
	Key       ed25519.PrivateKey
	Listen    []string // порожній у клієнта: він лише ініціює з'єднання (LC-5)
	Announce  []string // додаткові адреси, наприклад зовнішня адреса за NAT
	Bootstrap []string // адреси з /p2p/, через які вузол входить у DHT
	PortMap   bool     // просити роутер відкрити порт через UPnP або NAT-PMP
	BookPath  string   // файл адресної книги, порожній: лише в пам'яті

	// Logf отримує події мережі, корисні для діагностики. Може бути nil.
	Logf func(format string, args ...any)
}

// Transport реалізує net.Transport.
type Transport struct {
	host    host.Host
	dht     *dht.IpfsDHT
	book    *book
	boot    []peer.AddrInfo
	logf    func(string, ...any)
	handler func(net.NodeID, []byte)

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup

	sockets sockets
	finding chan struct{} // місткість це межа одночасних пошуків адрес

	mu     sync.Mutex
	out    map[route]*outbox
	peers  map[peer.ID]*remote
	listen map[peer.ID][]ma.Multiaddr // що назвали про себе з'єднані вузли
}

var _ net.Transport = (*Transport)(nil)

// New запускає вузол мережі. handler отримує кожне повідомлення разом зі справжнім
// відправником, з багатьох горутин одночасно. Доки він не повернувся, з того самого
// потоку нічого не читається.
func New(cfg Config, handler func(from net.NodeID, raw []byte)) (_ *Transport, err error) {
	key, err := crypto.UnmarshalEd25519PrivateKey(cfg.Key)
	if err != nil {
		return nil, err
	}
	boot, err := parseAddrs(cfg.Bootstrap)
	if err != nil {
		return nil, err
	}
	var announce []ma.Multiaddr
	for _, s := range cfg.Announce {
		a, err := ma.NewMultiaddr(s)
		if err != nil {
			return nil, fmt.Errorf("p2p: bad announce address %q: %w", s, err)
		}
		announce = append(announce, a)
		// Браузер приходить на той самий порт UDP. Відбиток сертифіката libp2p допише.
		if port, last := ma.SplitLast(a); last != nil && last.Protocol().Code == ma.P_QUIC_V1 &&
			slices.ContainsFunc(cfg.Listen, func(l string) bool { return strings.HasSuffix(l, "/webrtc-direct") }) {
			announce = append(announce, port.Encapsulate(ma.StringCast("/webrtc-direct")))
		}
	}
	t := &Transport{boot: boot, logf: cfg.Logf, handler: handler, out: map[route]*outbox{}, peers: map[peer.ID]*remote{},
		listen: map[peer.ID][]ma.Multiaddr{}, finding: make(chan struct{}, maxFinding)}
	if t.logf == nil {
		t.logf = func(string, ...any) {}
	}
	if t.book, err = openBook(cfg.BookPath); err != nil {
		return nil, err
	}
	t.ctx, t.cancel = context.WithCancel(context.Background())
	defer func() {
		if err != nil {
			t.Close()
		}
	}()
	opts := []libp2p.Option{
		libp2p.Identity(key),
		libp2p.Security(noise.ID, noise.New),
		libp2p.QUICReuse(quicreuse.NewConnManager, quicreuse.OverrideListenUDP(t.sockets.listen)),
		libp2p.Transport(libp2pquic.NewTransport),
		libp2p.Transport(tcp.NewTCPTransport),
		libp2p.Transport(libp2pwebrtc.New), // для браузерів (LC-5)
		libp2p.DisableRelay(),
		libp2p.DisableMetrics(),
		libp2p.UserAgent("holdfast"),
		libp2p.AddrsFactory(func(addrs []ma.Multiaddr) []ma.Multiaddr {
			return ma.Unique(append(slices.Clone(announce), addrs...))
		}),
	}
	limits := rcmgr.DefaultLimits
	libp2p.SetDefaultServiceLimits(&limits)
	manager, err := rcmgr.NewResourceManager(rcmgr.NewFixedLimiter(limits.AutoScale()), rcmgr.WithLimitPerSubnet(
		[]rcmgr.ConnLimitPerSubnet{{ConnCount: connsPerAddress, PrefixLength: 32}},
		[]rcmgr.ConnLimitPerSubnet{{ConnCount: connsPerAddress, PrefixLength: 56}}))
	if err != nil {
		return nil, err
	}
	opts = append(opts, libp2p.ResourceManager(manager))
	if cfg.PortMap {
		opts = append(opts, libp2p.NATPortMap())
	}
	mode := dht.ModeServer
	if len(cfg.Listen) == 0 {
		opts = append(opts, libp2p.NoListenAddrs)
		mode = dht.ModeClient
	} else {
		opts = append(opts, libp2p.ListenAddrStrings(cfg.Listen...))
	}
	if t.host, err = libp2p.New(opts...); err != nil {
		return nil, fmt.Errorf("p2p: %w", err)
	}
	if t.dht, err = dht.New(t.host, dht.Mode(mode), dht.ProtocolPrefix("/holdfast"), dht.DisableValues(),
		dht.BootstrapPeers(boot...)); err != nil {
		return nil, fmt.Errorf("p2p: %w", err)
	}
	for _, p := range net.Protocols {
		t.host.SetStreamHandler(protocol.ID(p), func(s network.Stream) { t.receive(p, s) })
	}
	t.host.SetStreamHandler(protoPeers, t.answerPeers)
	t.host.Network().Notify(&network.NotifyBundle{ConnectedF: t.replaceStale})
	sub, err := t.host.EventBus().Subscribe(new(event.EvtPeerIdentificationCompleted))
	if err != nil {
		return nil, err
	}
	t.goDo(func() { t.watchIdentified(sub) })
	t.goDo(t.joinDHT)
	return t, nil
}

func (t *Transport) goDo(f func()) {
	t.wg.Go(f)
}

// Close закриває всі з'єднання й чекає, доки зупиняться всі горутини, крім
// обробників вхідних потоків.
func (t *Transport) Close() error {
	t.mu.Lock() // після цього Send не створить нових горутин
	t.cancel()
	t.mu.Unlock()
	var errs []error
	if t.dht != nil {
		errs = append(errs, t.dht.Close())
	}
	if t.host != nil {
		errs = append(errs, t.host.Close())
	}
	t.wg.Wait()
	t.sockets.close()
	return errors.Join(errs...)
}

// sockets пам'ятає сокети UDP. Після закриття вузла libp2p лишає їх відкритими до кінця процесу,
// а застосунок, у якому вимкнули роздачу місця, працює далі.
type sockets struct {
	mu   sync.Mutex
	open []io.Closer
}

func (s *sockets) listen(network string, addr *stdnet.UDPAddr) (stdnet.PacketConn, error) {
	conn, err := stdnet.ListenUDP(network, addr)
	if err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.open = append(s.open, conn)
	return conn, nil
}

func (s *sockets) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.open {
		c.Close() // помилка означає, що libp2p уже закрила його сама
	}
	s.open = nil
}

// peerID переводить NodeID в ідентифікатор libp2p.
func peerID(n net.NodeID) (peer.ID, error) {
	key, err := crypto.UnmarshalEd25519PublicKey(n[:])
	if err != nil {
		return "", err
	}
	return peer.IDFromPublicKey(key)
}

// nodeID робить зворотне. Вузли з ключами іншого типу для нас не існують.
func nodeID(p peer.ID) (n net.NodeID, ok bool) {
	key, err := p.ExtractPublicKey()
	if err != nil || key.Type() != crypto.Ed25519 {
		return n, false
	}
	raw, err := key.Raw()
	if err != nil || len(raw) != len(n) {
		return n, false
	}
	return net.NodeID(raw), true
}

// parseAddrs розбирає адреси вигляду /ip4/…/p2p/ID.
func parseAddrs(list []string) ([]peer.AddrInfo, error) {
	var addrs []ma.Multiaddr
	for _, s := range list {
		a, err := ma.NewMultiaddr(s)
		if err != nil {
			return nil, fmt.Errorf("p2p: bad address %q: %w", s, err)
		}
		addrs = append(addrs, a)
	}
	infos, err := peer.AddrInfosFromP2pAddrs(addrs...)
	if err != nil {
		return nil, fmt.Errorf("p2p: address needs /p2p/ID: %w", err)
	}
	return infos, nil
}

// Addrs повертає власні адреси разом із /p2p/ID. У клієнта їх немає.
func (t *Transport) Addrs() []string { return fullAddrs(t.host.ID(), t.host.Addrs()) }

// Public каже, чи є серед власних адрес така, що видима з інтернету: своя чи та, яку відкрив роутер.
func (t *Transport) Public() bool { return slices.ContainsFunc(t.host.Addrs(), manet.IsPublicAddr) }

// AddrsOf повертає відомі адреси вузла з адресної книги.
func (t *Transport) AddrsOf(n net.NodeID) []string {
	id, err := peerID(n)
	if err != nil {
		return nil
	}
	return fullAddrs(id, t.book.get(id))
}

func fullAddrs(id peer.ID, addrs []ma.Multiaddr) []string {
	if len(addrs) == 0 {
		return nil // libp2p повернула б саме /p2p/ID
	}
	full, err := peer.AddrInfoToP2pAddrs(&peer.AddrInfo{ID: id, Addrs: addrs})
	if err != nil {
		return nil
	}
	out := make([]string, len(full))
	for i, a := range full {
		out[i] = a.String()
	}
	return out
}

// AddAddrs додає до книги адреси, отримані від користувача (OPS-5), і повертає
// вузли, яких вони стосуються.
func (t *Transport) AddAddrs(list []string) ([]net.NodeID, error) {
	infos, err := parseAddrs(list)
	if err != nil {
		return nil, err
	}
	var nodes []net.NodeID
	for _, info := range infos {
		if n, ok := nodeID(info.ID); ok {
			t.book.add(info.ID, info.Addrs...)
			nodes = append(nodes, n)
		}
	}
	return nodes, t.book.save()
}

// Origin повертає мережу, з якої прийшов вузол: адресу IPv4 або /64 для IPv6 (HOST-7b).
// Порожньо, якщо з'єднання вже немає.
func (t *Transport) Origin(n net.NodeID) string {
	id, err := peerID(n)
	if err != nil {
		return ""
	}
	for _, c := range t.host.Network().ConnsToPeer(id) {
		ip, err := manet.ToIP(c.RemoteMultiaddr())
		if err != nil {
			continue
		}
		addr, _ := netip.AddrFromSlice(ip)
		if addr = addr.Unmap(); addr.Is6() {
			prefix, _ := addr.Prefix(64)
			return prefix.String()
		}
		return addr.String()
	}
	return ""
}

// webrtcDirect відділяє адресу UDP від решти адреси для браузера.
const webrtcDirect = "/webrtc-direct/certhash/"

// AddInviteAddrs додає до книги адреси із запрошення (OPS-5a). Вони для браузера, тож
// поруч записує й адресу QUIC: порт спільний.
func (t *Transport) AddInviteAddrs(raw [][]byte) ([]net.NodeID, error) {
	var list []string
	for _, b := range raw {
		a, err := ma.NewMultiaddrBytes(b)
		if err != nil {
			return nil, fmt.Errorf("p2p: bad address in the invite: %w", err)
		}
		s := a.String()
		udp, _, browser := strings.Cut(s, webrtcDirect)
		if _, id, ok := strings.Cut(s, "/p2p/"); ok && browser {
			list = append(list, udp+"/quic-v1/p2p/"+id)
		}
		list = append(list, s)
	}
	return t.AddAddrs(list)
}

// InviteAddrs обирає для запрошення адреси хостів, які зрозуміє браузер (OPS-5a).
func (t *Transport) InviteAddrs(hosts []net.NodeID) (out [][]byte) {
	for _, n := range hosts {
		all := t.AddrsOf(n)
		own := slices.DeleteFunc(slices.Clone(all), func(a string) bool { return !strings.Contains(a, webrtcDirect) })
		if len(own) == 0 {
			own = all // хост не приймає браузерів, але термінал із ним з'єднається
		}
		for _, s := range link.Pick(own, func(s string) string { return s }, max(1, link.MaxInviteAddrs/len(hosts))) {
			if a, err := ma.NewMultiaddr(s); err == nil && len(out) < link.MaxInviteAddrs {
				out = append(out, a.Bytes())
			}
		}
	}
	return out
}

// Connected каже, чи є зараз з'єднання з вузлом.
func (t *Transport) Connected(n net.NodeID) bool {
	id, err := peerID(n)
	return err == nil && t.host.Network().Connectedness(id) == network.Connected
}

// maxFrame це найбільше повідомлення (NET-2a).
const maxFrame = 2 << 20

const (
	// connsPerAddress це скільки з'єднань приймаємо з однієї адреси. Типово в libp2p
	// їх 8, а за спільним NAT людей може бути більше (NET-6).
	connsPerAddress = 64
	maxFinding      = 32

	outboxBytes  = 8 << 20
	idleStream   = 2 * time.Minute
	writeTimeout = time.Minute
)

// route це напрямок одного протоколу до одного вузла.
type route struct {
	to peer.ID
	p  net.Protocol
}

// outbox це черга одного напрямку. Її обслуговує одна горутина, доки є робота.
type outbox struct {
	queue [][]byte
	bytes int
	wake  chan struct{} // місткість 1
}

// Send реалізує net.Transport. Не чекає на мережу: повідомлення, які не вміщуються
// в чергу, губляться.
func (t *Transport) Send(to net.NodeID, p net.Protocol, raw []byte) {
	id, err := peerID(to)
	if err != nil || id == t.host.ID() || len(raw) > maxFrame {
		return
	}
	r := route{id, p}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.ctx.Err() != nil {
		return
	}
	o := t.out[r]
	if o == nil {
		o = &outbox{wake: make(chan struct{}, 1)}
		t.out[r] = o
		t.goDo(func() { t.deliver(r, o) })
	}
	if o.bytes+len(raw) > outboxBytes {
		return
	}
	o.queue = append(o.queue, raw)
	o.bytes += len(raw)
	select {
	case o.wake <- struct{}{}:
	default:
	}
}

// next забирає повідомлення з черги.
func (t *Transport) next(o *outbox) ([]byte, bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if len(o.queue) == 0 {
		return nil, false
	}
	raw := o.queue[0]
	o.queue[0] = nil
	o.queue = o.queue[1:]
	o.bytes -= len(raw)
	return raw, true
}

// deliver надсилає чергу одного напрямку.
func (t *Transport) deliver(r route, o *outbox) {
	var s network.Stream
	defer func() {
		if s != nil {
			s.Close()
		}
	}()
	idle := time.NewTimer(idleStream)
	defer idle.Stop()
	for {
		raw, ok := t.next(o)
		if !ok {
			idle.Reset(idleStream)
			select {
			case <-o.wake:
				continue
			case <-t.ctx.Done():
				return
			case <-idle.C:
			}
			t.mu.Lock()
			done := len(o.queue) == 0
			if done {
				delete(t.out, r)
				if !slices.ContainsFunc(net.Protocols, func(p net.Protocol) bool { return t.out[route{r.to, p}] != nil }) {
					delete(t.peers, r.to)
				}
			}
			t.mu.Unlock()
			if done {
				return
			}
			continue
		}
		// Старий потік міг померти разом із процесом на тому боці, тому друга
		// спроба йде новим.
		for range 2 {
			if s != nil && s.Conn().IsClosed() {
				s = nil
			}
			if s == nil {
				if s = t.openStream(r); s == nil {
					break // вузол недосяжний, повідомлення втрачено
				}
			}
			s.SetWriteDeadline(time.Now().Add(writeTimeout))
			if err := writeFrame(s, raw); err == nil {
				break
			}
			s.Reset()
			s = nil
		}
		if t.ctx.Err() != nil {
			return
		}
	}
}

// staleAfter відрізняє повторне з'єднання від кількох спроб, зроблених одночасно.
const staleAfter = 3 * time.Second

// replaceStale закриває попередні з'єднання вузла, який щойно прийшов знову. Вузол
// робить це, лише коли старе для нього вже не діє, наприклад телефон перейшов з Wi-Fi на
// мобільну мережу. Без цього відповіді ще довго йшли б у нікуди.
func (t *Transport) replaceStale(_ network.Network, fresh network.Conn) {
	if fresh.Stat().Direction != network.DirInbound {
		return
	}
	for _, c := range t.host.Network().ConnsToPeer(fresh.RemotePeer()) {
		if c.Stat().Direction == network.DirInbound && fresh.Stat().Opened.Sub(c.Stat().Opened) > staleAfter {
			go c.Close()
		}
	}
}

func (t *Transport) openStream(r route) network.Stream {
	if !t.connect(r.to) {
		return nil
	}
	t.keepListen(r.to)
	ctx, cancel := context.WithTimeout(t.ctx, dialTimeout)
	defer cancel()
	s, err := t.host.NewStream(network.WithNoDial(ctx, "already connected"), r.to, protocol.ID(r.p))
	if err != nil {
		return nil
	}
	s.CloseRead() // відповіді йдуть власним потоком того боку
	return s
}

// receive читає один вхідний потік.
func (t *Transport) receive(p net.Protocol, s network.Stream) {
	defer s.Close()
	from, ok := nodeID(s.Conn().RemotePeer())
	if !ok {
		s.Reset()
		return
	}
	s.CloseWrite()
	r := newFrameReader(s)
	for t.ctx.Err() == nil {
		raw, err := r.next(maxFrame)
		if err == nil && net.ProtocolOf(raw) != p {
			err = net.ErrMessage
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				s.Reset()
			}
			return
		}
		t.handler(from, raw)
	}
}

// Provide оголошує в DHT, що вузол тримає простір (NET-3). Запис живе близько двох
// діб.
func (t *Transport) Provide(ctx context.Context, space core.ID) error {
	return t.dht.Provide(ctx, spaceKey(space), true)
}

// FindHosts шукає в DHT вузли, які кажуть, що тримають простір. Це лише підказка:
// оголосити себе може хто завгодно (NET-3).
func (t *Transport) FindHosts(ctx context.Context, space core.ID) []net.NodeID {
	var nodes []net.NodeID
	for info := range t.dht.FindProvidersAsync(ctx, spaceKey(space), 20) {
		if n, ok := nodeID(info.ID); ok && info.ID != t.host.ID() {
			t.remember(info)
			nodes = append(nodes, n)
		}
	}
	return nodes
}
