package node

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/link"
	"github.com/KolyaSotnichenko/holdfast/internal/net"
	"github.com/KolyaSotnichenko/holdfast/internal/replica"
	"github.com/KolyaSotnichenko/holdfast/internal/store"
)

// Plan це все, що помічник отримує від застосунку (LC-9b). Ключа людини тут немає.
type Plan struct {
	Seed   string      `json:"seed"`   // ключ вузла помічника
	Limit  int         `json:"limit"`  // байтів операцій (GUI-13)
	Spaces []PlanSpace `json:"spaces"` // від найпотрібнішого
}

// PlanSpace це простір, який людина відкрила.
type PlanSpace struct {
	Link   string  `json:"link"`
	Proofs []Proof `json:"proofs,omitempty"` // лише для приватного простору
}

// Proof це підпис людини, за яким хост віддає простір вузлові помічника (PRIV-5a).
type Proof struct {
	Key string `json:"key"`
	Sig string `json:"sig"`
}

// HelperStatus це те, що застосунок показує людині.
type HelperStatus struct {
	Spaces []HelperSpace `json:"spaces"`
	Bytes  int           `json:"bytes"`
}

// HelperSpace це стан однієї копії: wait (ще нічого немає), part (копія неповна або хости не
// відповідають), full (повна копія, і в хостів теж) або skip (не вмістилася).
type HelperSpace struct {
	ID    string `json:"id"`
	State string `json:"state"`
	Bytes int    `json:"bytes"`
}

const (
	fileSkipped = "skipped"

	helperTick = time.Second
	// Хости, які мовчать, чекати довго не варто: наступний запуск спробує знову.
	helperPatience = 2 * time.Minute
)

// HelperFiles це назви всіх файлів, які помічник створює у своїй теці.
func HelperFiles() []string { return []string{fileData, fileBook, fileSkipped} }

// Helper це запущений помічник (LC-9).
type Helper struct {
	base
	client  *replica.Client // належить циклу подій
	order   []core.ID
	skipped map[core.ID]bool
	plan    string // відбиток плану, для якого діє skipped
}

// skips це вміст файлу skipped: що не вмістилося за такого самого плану. Без нього кожен запуск
// знову завантажував би те, що потім доведеться викинути.
type skips struct {
	Plan   string   `json:"plan"`
	Spaces []string `json:"spaces"`
}

// OpenHelper запускає помічника в теці opts.Dir. Простори, яких у плані вже немає, видаляє.
func OpenHelper(opts Options, plan Plan) (_ *Helper, err error) {
	seed, err := hex.DecodeString(plan.Seed)
	if err != nil || len(seed) != ed25519.SeedSize || plan.Limit <= 0 {
		return nil, errors.New("node: bad plan")
	}
	opts.Listen, opts.Announce = nil, nil
	if _, err := prepareDir(opts.Dir); err != nil {
		return nil, err
	}
	h := &Helper{base: base{opts: opts}, skipped: map[core.ID]bool{}}
	if err := h.loadSkipped(plan); err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			h.Close()
		}
	}()
	key := ed25519.NewKeyFromSeed(seed)
	if err = h.open(key); err != nil {
		return nil, err
	}
	if h.client, err = replica.NewHelper(key, plan.Limit, opts.Replica, h.newEnv(), func(e replica.Event) {
		if e.Kind == replica.EventDiskFailed {
			h.fail(e.Err)
		}
	}); err != nil {
		return nil, err
	}
	h.proc = h.client
	type item struct {
		id     core.ID
		hosts  []net.NodeID
		proofs []*net.Access
	}
	var items []item
	for _, s := range plan.Spaces {
		id, hosts, err := h.meet(s.Link)
		if err != nil {
			h.opts.Logf("plan: %v", err) // одне зіпсоване посилання не заважає решті
			continue
		}
		if slices.Contains(h.order, id) {
			continue
		}
		it := item{id: id, hosts: hosts}
		for _, p := range s.Proofs {
			key, err := link.ParseKey(p.Key)
			sig, bad := hex.DecodeString(p.Sig)
			if err != nil || bad != nil || len(sig) != ed25519.SignatureSize {
				h.opts.Logf("plan: bad proof for %s", id)
				continue
			}
			it.proofs = append(it.proofs, &net.Access{Space: id, Key: key, Sig: [64]byte(sig)})
		}
		h.order = append(h.order, id)
		items = append(items, it)
	}
	h.start()
	if err = h.do(func() {
		for _, id := range h.client.Spaces() {
			if h.skipped[id] || !slices.Contains(h.order, id) {
				h.client.Forget(id)
			}
		}
		for _, it := range items {
			if !h.skipped[it.id] {
				h.client.Hold(it.id, it.hosts, it.proofs)
			}
		}
	}); err != nil {
		return nil, err
	}
	go discover(h.loop, h.net, h.do, func() *replica.Client { return h.client })
	return h, nil
}

// do виконує f у циклі подій.
func (h *Helper) do(f func()) error {
	err := ErrClosed
	h.loop.do(func() {
		if err = h.err; err == nil {
			f()
		}
	})
	return err
}

func (h *Helper) meet(text string) (id core.ID, hosts []net.NodeID, err error) {
	if link.IsInvite(text) {
		i, err := link.DecodeInvite(text)
		if err != nil {
			return id, nil, err
		}
		hosts, err = h.net.AddInviteAddrs(i.Addrs)
		return i.Space, hosts, err
	}
	id, addrs, err := link.DecodeSpace(text)
	if err != nil {
		return id, nil, err
	}
	hosts, err = h.net.AddAddrs(addrs)
	return id, hosts, err
}

func (h *Helper) loadSkipped(plan Plan) error {
	sum := sha256.New()
	fmt.Fprintln(sum, plan.Limit)
	for _, s := range plan.Spaces {
		// Адреси в посиланні змінюються, а простір той самий.
		if id, err := spaceOf(s.Link); err == nil {
			fmt.Fprintln(sum, id)
		}
	}
	h.plan = hex.EncodeToString(sum.Sum(nil))
	raw, err := os.ReadFile(filepath.Join(h.opts.Dir, fileSkipped))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var s skips
	if json.Unmarshal(raw, &s) != nil || s.Plan != h.plan {
		return nil // план інший, пробуємо все знову
	}
	for _, text := range s.Spaces {
		if id, err := link.ParseKey(text); err == nil {
			h.skipped[id] = true
		}
	}
	return nil
}

func spaceOf(text string) (core.ID, error) {
	if link.IsInvite(text) {
		i, err := link.DecodeInvite(text)
		return i.Space, err
	}
	id, _, err := link.DecodeSpace(text)
	return id, err
}

// Run працює, доки всі копії звірено, вийшов час limit або закрито stop. report отримує стан
// щоразу, як той змінився.
func (h *Helper) Run(limit time.Duration, stop <-chan struct{}, report func(HelperStatus)) error {
	patience := helperPatience * h.opts.Replica.Heartbeat / replica.DefaultConfig.Heartbeat
	started, last := time.Now(), ""
	tick := time.NewTicker(helperTick * h.opts.Replica.Heartbeat / replica.DefaultConfig.Heartbeat)
	defer tick.Stop()
	for {
		var s HelperStatus
		done := true
		var fitErr error
		if err := h.do(func() {
			fitErr = h.fit()
			s, done = h.look(time.Since(started) > patience)
		}); err != nil {
			return err
		}
		if fitErr != nil {
			return fitErr
		}
		if text := fmt.Sprint(s); text != last {
			last = text
			report(s)
		}
		if done || time.Since(started) > limit {
			return nil
		}
		select {
		case <-stop:
			return nil
		case <-h.Failed():
			return h.Err()
		case <-tick.C:
		}
	}
}

// fit звільняє місце: якщо простір не вміщується, викидає найменш потрібний із тих, що ще є.
func (h *Helper) fit() error {
	over := slices.IndexFunc(h.order, h.client.Over)
	if over < 0 {
		return nil
	}
	last := len(h.order) - 1
	for h.skipped[h.order[last]] || h.client.Space(h.order[last]).Len() == 0 && last > over {
		last--
	}
	h.skipped[h.order[last]] = true
	h.client.Forget(h.order[last])
	for _, id := range h.order {
		if h.client.Over(id) {
			h.client.Retry(id)
		}
	}
	s := skips{Plan: h.plan}
	for _, id := range h.order {
		if h.skipped[id] {
			s.Spaces = append(s.Spaces, id.String())
		}
	}
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	return store.WriteFile(filepath.Join(h.opts.Dir, fileSkipped), raw)
}

func (h *Helper) look(late bool) (s HelperStatus, done bool) {
	done = true
	for _, id := range h.order {
		sp := HelperSpace{ID: id.String(), State: "skip"}
		if !h.skipped[id] {
			sp.State = "wait"
			if c := h.client.Space(id); c != nil && c.Graph() != nil {
				sp.State, sp.Bytes = "part", c.Bytes()
			}
			if h.client.Settled(id) {
				sp.State = "full"
			} else if !late || !h.client.Lost(id) {
				done = false
			}
		}
		s.Bytes += sp.Bytes
		s.Spaces = append(s.Spaces, sp)
	}
	return s, done
}
