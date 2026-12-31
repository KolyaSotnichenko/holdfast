package node

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/link"
	"github.com/KolyaSotnichenko/holdfast/internal/replica"
	"github.com/KolyaSotnichenko/holdfast/internal/store"
)

// ErrNoConsents: зник файл зі згодами, хоча база є. Запускатися не можна: без згод
// хост видалив би всі дані (HOST-4a).
var ErrNoConsents = errors.New("node: consents file is missing, but the database exists")

// ErrUnknownGrant: такої чинної згоди немає.
var ErrUnknownGrant = errors.New("node: unknown grant")

const (
	provideEvery = 12 * time.Hour // записи DHT живуть дві доби
	provideCheck = 15 * time.Second
)

// Host це запущений хост.
type Host struct {
	base
	key      ed25519.PrivateKey
	consents *replica.Consents
	host     *replica.Host // належить циклу подій
	clocks   *clockWatch
	control  *control
	stop     chan struct{} // закрито, коли зупинку попросили через сокет
}

// OpenHost запускає хост. Якщо теки немає, створює її разом із ключем.
func OpenHost(opts Options) (*Host, error) { return openHost(opts, systemClocks) }

func openHost(opts Options, clocks func() (time.Duration, time.Time)) (_ *Host, err error) {
	fresh, err := prepareDir(opts.Dir)
	if err != nil {
		return nil, err
	}
	h := &Host{base: base{opts: opts}, clocks: newClockWatch(clocks), stop: make(chan struct{})}
	if h.key = opts.Key; h.key == nil {
		h.key, err = loadKey(filepath.Join(opts.Dir, fileNodeKey), fresh)
	}
	if err != nil {
		return nil, err
	}
	path := filepath.Join(opts.Dir, fileConsents)
	if h.consents, err = loadConsents(path, fresh); err != nil {
		return nil, err
	}
	h.consents.OnChange = func() {
		if err := store.WriteFile(path, h.consents.Encode()); err != nil {
			h.fail(err)
		}
	}
	defer func() {
		if err != nil {
			h.Close()
		}
	}()
	if err = h.open(h.key); err != nil {
		return nil, err
	}
	if err = h.boot(); err != nil {
		return nil, err
	}
	h.loop.before = h.watchClock
	if !opts.Embedded {
		if h.control, err = serveControl(h); err != nil {
			return nil, err
		}
	}
	h.start()
	go h.provide()
	return h, nil
}

func loadConsents(path string, fresh bool) (*replica.Consents, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		if !fresh {
			return nil, fmt.Errorf("%w: %s", ErrNoConsents, path)
		}
		c := replica.NewConsents()
		return c, store.WriteFile(path, c.Encode())
	}
	if err != nil {
		return nil, err
	}
	return replica.DecodeConsents(raw)
}

// boot створює логіку хоста з того, що є на диску.
func (h *Host) boot() (err error) {
	h.host, err = replica.NewHost(h.key, h.opts.Replica, h.newEnv(), h.consents, h.observe)
	h.proc = h.host
	if err == nil {
		h.host.Origin = h.net.Origin
	}
	return err
}

// watchClock після розходження годинників запускає логіку знову: так хост забуває
// чужі обіцянки, строк яких міг минути (REP-5b).
func (h *Host) watchClock() {
	if h.err != nil || !h.clocks.jumped() {
		return
	}
	h.opts.Logf("clocks diverged, restarting the logic")
	h.life++ // записи, які ще в дорозі, нехай завершаться без наслідків
	flushed := make(chan struct{})
	h.store.Flush(flushed)
	<-flushed
	if err := h.boot(); err != nil {
		h.fail(err)
		return
	}
	h.host.Start()
}

func (h *Host) observe(e replica.Event) {
	switch e.Kind {
	case replica.EventDiskFailed:
		h.fail(e.Err)
	case replica.EventRejected:
		h.opts.Logf("rejected operation %s from %s: %v", e.Op, e.Node, e.Err)
	case replica.EventDrop:
		h.opts.Logf("space %s: extra copy removed, %d hosts confirmed theirs", e.Space, len(e.Hosts))
	case replica.EventLeft:
		h.opts.Logf("space %s: removed, there is no consent anymore", e.Space)
	case replica.EventUnreliable:
		h.opts.Logf("space %s: host %s failed the audit", e.Space, e.Node)
	case replica.EventReliable:
		h.opts.Logf("space %s: host %s passes the audit again", e.Space, e.Node)
	}
}

// Close зупиняє хост.
func (h *Host) Close() error {
	if h.control != nil {
		h.control.close()
	}
	return h.base.Close()
}

// StopRequested закривається, коли зупинку попросили командою.
func (h *Host) StopRequested() <-chan struct{} { return h.stop }

// ID повертає NodeID хоста.
func (h *Host) ID() core.PublicKey { return core.PublicKeyOf(h.key) }

// call виконує зміну налаштувань. Якщо їх не вдалося зберегти, повертає помилку.
func (h *Host) call(f func() error) error {
	err := ErrClosed
	h.loop.do(func() {
		if err = h.err; err == nil {
			err = errors.Join(f(), h.err)
		}
	})
	return err
}

// Allow підписує згоду, зберігає її й повертає код для власника простору (HOST-2,
// OPS-5).
func (h *Host) Allow(terms core.GrantTerms) (string, error) {
	rand.Read(terms.Nonce[:])
	g, err := core.SignGrant(h.key, terms)
	if err != nil {
		return "", err
	}
	if err := h.call(func() error { h.consents.Give(g); return nil }); err != nil {
		return "", err
	}
	return link.EncodeGrant(g, h.Addrs()), nil
}

// Code повертає код уже даної згоди: адреси хоста могли змінитися.
func (h *Host) Code(id core.ID) (code string, err error) {
	addrs := h.Addrs()
	err = h.call(func() error {
		for _, g := range h.consents.Grants() {
			if g.ID() == id && !h.consents.Withdrawn(g) {
				code = link.EncodeGrant(g, addrs)
				return nil
			}
		}
		return ErrUnknownGrant
	})
	return code, err
}

// SetOffer дозволяє хосту самому давати місце в межах o. Нульовий o вимикає (HOST-7).
func (h *Host) SetOffer(o replica.Offer) error {
	if (o.Quota == 0) != (o.Total == 0) || o.Quota > o.Total {
		return errors.New("node: need 0 < quota <= total")
	}
	return h.call(func() error { h.host.SetOffer(o); return nil })
}

// Leave скасовує згоду (HOST-4).
func (h *Host) Leave(id core.ID) error {
	return h.call(func() error {
		for _, g := range h.consents.Grants() {
			if g.ID() == id && !h.consents.Withdrawn(g) {
				h.host.Leave(g)
				return nil
			}
		}
		return ErrUnknownGrant
	})
}

// Block забороняє простір або власника з таким ключем і видаляє їхні дані (HOST-5).
func (h *Host) Block(key [32]byte, owner bool) error {
	return h.call(func() error {
		if owner {
			h.host.BlockOwner(key)
		} else {
			h.host.BlockSpace(key)
		}
		return nil
	})
}

// Unblock знімає заборону.
func (h *Host) Unblock(key [32]byte) error {
	return h.call(func() error { h.host.Unblock(key); return nil })
}

// HostStatus це стан хоста для команди status.
type HostStatus struct {
	Node   string        `json:"node"`
	Addrs  []string      `json:"addrs"`
	Grants []GrantStatus `json:"grants"`
	Spaces []SpaceStatus `json:"spaces"`
	Offer  *OfferStatus  `json:"offer,omitempty"` // є, коли хост дає місце сам
}

// OfferStatus описує роздачу місця (HOST-7).
type OfferStatus struct {
	Quota    uint64 `json:"quota"`
	Total    uint64 `json:"total"`
	Promised uint64 `json:"promised"` // байтів у чинних згодах, які хост роздав сам
	People   int    `json:"people"`
}

// GrantStatus описує одну згоду.
type GrantStatus struct {
	ID        string `json:"id"`
	Space     string `json:"space,omitempty"`
	Owner     string `json:"owner,omitempty"`
	Quota     uint64 `json:"quota"`
	Expires   uint64 `json:"expires,omitempty"` // секунди Unix
	Withdrawn bool   `json:"withdrawn,omitempty"`
	Offered   bool   `json:"offered,omitempty"` // хост дав її сам (HOST-7)
}

// SpaceStatus описує простір, який хост зберігає.
type SpaceStatus struct {
	Space    string   `json:"space"`
	Owner    string   `json:"owner"`
	Ops      int      `json:"ops"`
	Bytes    int      `json:"bytes"`
	Active   []string `json:"active"`
	Degraded bool     `json:"degraded"`
	Copies   int      `json:"copies"` // повних копій, відомих цьому хосту (REP-9a)
	Want     int      `json:"want"`
}

// Status повертає стан хоста.
func (h *Host) Status() (HostStatus, error) {
	s := HostStatus{Node: h.ID().String(), Addrs: h.Addrs()}
	err := h.call(func() error {
		if o, promised, people := h.consents.Offer(time.Now()); o != (replica.Offer{}) {
			s.Offer = &OfferStatus{o.Quota, o.Total, promised, people}
		}
		for _, g := range h.consents.Grants() {
			gs := GrantStatus{ID: g.ID().String(), Quota: g.Quota, Expires: g.Expires, Withdrawn: h.consents.Withdrawn(g),
				Offered: h.consents.Offered(g)}
			if g.Space != (core.ID{}) {
				gs.Space = g.Space.String()
			} else {
				gs.Owner = g.Owner.String()
			}
			s.Grants = append(s.Grants, gs)
		}
		for _, id := range h.host.Spaces() {
			sp := h.host.Space(id)
			st, ok := h.host.Status(id)
			if !ok {
				continue // genesis ще не прийшов
			}
			ss := SpaceStatus{Space: id.String(), Owner: sp.Graph().Manifest().Owner.String(), Ops: sp.Len(),
				Bytes: sp.Bytes(), Degraded: st.Degraded, Copies: st.Copies, Want: st.Want}
			for _, n := range st.Active {
				ss.Active = append(ss.Active, n.String())
			}
			s.Spaces = append(s.Spaces, ss)
		}
		return nil
	})
	return s, err
}

// provide оголошує в DHT простори, які хост тримає (NET-3).
func (h *Host) provide() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() {
		select {
		case <-h.loop.quit:
			cancel()
		case <-ctx.Done():
		}
	}()
	last := map[core.ID]time.Time{}
	for {
		var spaces []core.ID
		h.loop.do(func() { spaces = h.host.Spaces() })
		for id := range last {
			if _, ok := slices.BinarySearchFunc(spaces, id, func(a, b core.ID) int { return bytes.Compare(a[:], b[:]) }); !ok {
				delete(last, id)
			}
		}
		for _, id := range spaces {
			if time.Since(last[id]) < provideEvery {
				continue
			}
			attempt, done := context.WithTimeout(ctx, time.Minute)
			if h.net.Provide(attempt, id) == nil {
				last[id] = time.Now()
			}
			done()
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(provideCheck):
		}
	}
}
