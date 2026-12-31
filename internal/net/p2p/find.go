package p2p

import (
	"context"
	"crypto/sha256"
	"io"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/ipfs/go-cid"
	"github.com/libp2p/go-libp2p/core/event"
	"github.com/libp2p/go-libp2p/core/network"
	"github.com/libp2p/go-libp2p/core/peer"
	"github.com/libp2p/go-libp2p/core/peerstore"
	"github.com/libp2p/go-libp2p/core/protocol"
	"github.com/libp2p/go-libp2p/p2p/net/swarm"
	ma "github.com/multiformats/go-multiaddr"
	manet "github.com/multiformats/go-multiaddr/net"
	mh "github.com/multiformats/go-multihash"

	"github.com/KolyaSotnichenko/holdfast/internal/cbor"
	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/net"
)

const (
	protoPeers = protocol.ID("/holdfast/peers/1")
	maxAsk     = 16 // вузлів в одному запиті (NET-5)
	maxAnswer  = 64 << 10

	dialTimeout = 10 * time.Second
	askTimeout  = 3 * time.Second
	askPeers    = 16 // стількох сусідів питаємо про адресу
	backoffMin  = time.Second
	backoffMax  = 30 * time.Second
)

// spaceKey це ключ простору в DHT (NET-3a).
func spaceKey(space core.ID) cid.Cid {
	sum := sha256.Sum256(append([]byte("holdfast/dht-space/v1\x00"), space[:]...))
	hash, err := mh.Encode(sum[:], mh.SHA2_256)
	if err != nil {
		panic(err) // неможливо: довжина й тип сталі
	}
	return cid.NewCidV1(cid.Raw, hash)
}

// remote це вузол, до якого ми надсилаємо.
type remote struct {
	dial    sync.Mutex // одночасно з вузлом з'єднується одна горутина
	retryAt time.Time
	backoff time.Duration
}

// connect з'єднується з вузлом, якщо треба, і знаходить для цього його адресу
// (NET-5). Після невдачі якийсь час не пробує.
func (t *Transport) connect(id peer.ID) bool {
	connected := func() bool { return t.host.Network().Connectedness(id) == network.Connected }
	if connected() {
		return true
	}
	t.mu.Lock()
	r := t.peers[id]
	if r == nil {
		r = &remote{}
		t.peers[id] = r
	}
	t.mu.Unlock()
	r.dial.Lock()
	defer r.dial.Unlock()
	if connected() {
		return true
	}
	if time.Now().Before(r.retryAt) {
		return false
	}
	for i, find := range []func(peer.ID) []ma.Multiaddr{
		t.book.get,
		t.askNeighbours,
		t.askDHT,
	} {
		if i == 1 { // далі дорого, тому одночасних пошуків небагато
			select {
			case t.finding <- struct{}{}:
				defer func() { <-t.finding }()
			default:
				return false
			}
		}
		addrs := find(id)
		if t.ctx.Err() != nil {
			return false
		}
		if len(addrs) > 0 && t.dial(id, addrs) || connected() {
			r.backoff = 0
			return true
		}
	}
	r.backoff = min(max(2*r.backoff, backoffMin), backoffMax)
	r.retryAt = time.Now().Add(r.backoff)
	return false
}

func (t *Transport) dial(id peer.ID, addrs []ma.Multiaddr) bool {
	// Паузу між спробами ведемо самі: у libp2p вона росте до п'яти хвилин.
	if s, ok := t.host.Network().(*swarm.Swarm); ok {
		s.Backoff().Clear(id)
	}
	ctx, cancel := context.WithTimeout(t.ctx, dialTimeout)
	defer cancel()
	if err := t.host.Connect(ctx, peer.AddrInfo{ID: id, Addrs: addrs}); err != nil {
		return false
	}
	for _, c := range t.host.Network().ConnsToPeer(id) {
		if c.Stat().Direction == network.DirOutbound {
			t.book.add(id, c.RemoteMultiaddr())
		}
	}
	t.saveBook()
	return true
}

func (t *Transport) saveBook() {
	if err := t.book.save(); err != nil {
		t.logf("address book: %v", err)
	}
}

// remember додає адреси-підказки, не записуючи їх до книги.
func (t *Transport) remember(info peer.AddrInfo) {
	t.host.Peerstore().AddAddrs(info.ID, info.Addrs, peerstore.TempAddrTTL)
}

// askNeighbours питає про адресу вузли, з якими ми вже з'єднані.
func (t *Transport) askNeighbours(id peer.ID) []ma.Multiaddr {
	ctx, cancel := context.WithTimeout(t.ctx, askTimeout)
	defer cancel()
	peers := t.host.Network().Peers()
	peers = peers[:min(len(peers), askPeers)]
	answers := make(chan []ma.Multiaddr, len(peers))
	for _, p := range peers {
		t.goDo(func() { answers <- t.ask(ctx, p, id) })
	}
	var found []ma.Multiaddr
	for range peers {
		found = append(found, <-answers...)
	}
	return ma.Unique(found)
}

// Acquainted питає вузли nodes, чи кожен із них знає адреси всіх вузлів pool, крім себе
// (NET-5a). З ким зараз немає зв'язку, той не рахується.
func (t *Transport) Acquainted(nodes, pool []net.NodeID) bool {
	ctx, cancel := context.WithTimeout(t.ctx, askTimeout)
	defer cancel()
	for _, n := range nodes {
		neighbour, err := peerID(n)
		if err != nil || !t.Connected(n) {
			return false
		}
		for _, other := range pool {
			if id, err := peerID(other); other != n && (err != nil || len(t.ask(ctx, neighbour, id)) == 0) {
				return false
			}
		}
	}
	return len(nodes) > 0
}

func (t *Transport) ask(ctx context.Context, neighbour, id peer.ID) []ma.Multiaddr {
	node, ok := nodeID(id)
	if !ok {
		return nil
	}
	s, err := t.host.NewStream(network.WithNoDial(ctx, "neighbours only"), neighbour, protoPeers)
	if err != nil {
		return nil
	}
	defer s.Reset()
	deadline, _ := ctx.Deadline()
	s.SetDeadline(deadline)
	if writeFrame(s, cbor.AppendBytes(cbor.AppendHead(nil, cbor.MajorArray, 1), node[:])) != nil {
		return nil
	}
	raw, err := newFrameReader(s).next(maxAnswer)
	if err != nil {
		return nil
	}
	var addrs []ma.Multiaddr
	r := cbor.NewReader(raw)
	if r.Head(cbor.MajorArray) != 1 {
		return nil
	}
	for n := min(r.Head(cbor.MajorArray), bookAddrs); n > 0 && r.Err() == nil; n-- {
		if a, err := ma.NewMultiaddrBytes(slices.Clone(r.Bytes())); err == nil {
			addrs = append(addrs, a)
		}
	}
	return addrs
}

// answerPeers відповідає на запит адрес із книги. Клієнтів у ній немає, бо вони не
// мають адрес, за якими слухають.
func (t *Transport) answerPeers(s network.Stream) {
	defer s.Close()
	s.SetDeadline(time.Now().Add(askTimeout))
	raw, err := newFrameReader(s).next(maxAnswer)
	if err != nil {
		s.Reset()
		return
	}
	r := cbor.NewReader(raw)
	n := r.Head(cbor.MajorArray)
	if n > maxAsk {
		s.Reset()
		return
	}
	local := manet.IsIPLoopback(s.Conn().RemoteMultiaddr())
	out := cbor.AppendHead(nil, cbor.MajorArray, n)
	for range n {
		var node net.NodeID
		r.Fixed(node[:])
		var addrs []ma.Multiaddr
		if id, err := peerID(node); err == nil {
			addrs = slices.DeleteFunc(t.book.get(id), func(a ma.Multiaddr) bool { return !local && manet.IsIPLoopback(a) })
		}
		out = cbor.AppendHead(out, cbor.MajorArray, uint64(len(addrs)))
		for _, a := range addrs {
			out = cbor.AppendBytes(out, a.Bytes())
		}
	}
	if r.Done() != nil {
		s.Reset()
		return
	}
	if err := writeFrame(s, out); err != nil && err != io.EOF {
		s.Reset()
	}
}

func (t *Transport) askDHT(id peer.ID) []ma.Multiaddr {
	if t.dht.RoutingTable().Size() == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(t.ctx, dialTimeout)
	defer cancel()
	info, err := t.dht.FindPeer(ctx, id)
	if err != nil {
		return nil
	}
	return info.Addrs
}

// keepListen записує до книги адреси, які назвав про себе вузол, якщо ми йому щось
// надсилаємо. Незнайомцям місця в книзі не даємо.
func (t *Transport) keepListen(id peer.ID) {
	t.mu.Lock()
	addrs := t.listen[id]
	known := t.peers[id] != nil || slices.ContainsFunc(net.Protocols, func(p net.Protocol) bool { return t.out[route{id, p}] != nil })
	t.mu.Unlock()
	if known && len(addrs) > 0 {
		t.book.add(id, addrs...)
		t.saveBook()
	}
}

// watchIdentified запам'ятовує, за якими адресами слухають з'єднані вузли.
func (t *Transport) watchIdentified(sub event.Subscription) {
	defer sub.Close()
	for {
		select {
		case <-t.ctx.Done():
			return
		case e, ok := <-sub.Out():
			if !ok {
				return
			}
			ev := e.(event.EvtPeerIdentificationCompleted)
			addrs := pick(ev.ListenAddrs)
			t.mu.Lock()
			maps.DeleteFunc(t.listen, func(id peer.ID, _ []ma.Multiaddr) bool {
				return t.host.Network().Connectedness(id) != network.Connected
			})
			if len(addrs) > 0 {
				t.listen[ev.Peer] = addrs
			}
			t.mu.Unlock()
			t.keepListen(ev.Peer)
		}
	}
}

// joinDHT тримає вузол у DHT: доки таблиця порожня, знову пробує опорні вузли.
func (t *Transport) joinDHT() {
	t.dht.Bootstrap(t.ctx)
	wait := time.Second
	for {
		if t.dht.RoutingTable().Size() == 0 {
			for _, info := range t.boot {
				if info.ID != t.host.ID() {
					t.dial(info.ID, info.Addrs)
				}
			}
		}
		select {
		case <-t.ctx.Done():
			return
		case <-time.After(wait):
			wait = min(2*wait, time.Minute)
		}
	}
}
