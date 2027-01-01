// Package sim це детермінований симулятор: багато вузлів в одному процесі,
// віртуальний час, мережа зі збоями й диски, які втрачають незаписане. Один seed
// дає той самий перебіг байт у байт (SIM-1).
package sim

import (
	"container/heap"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"hash"
	"io"
	"math/rand/v2"
	"slices"
	"strings"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/net"
	"github.com/KolyaSotnichenko/holdfast/internal/replica"
	"github.com/KolyaSotnichenko/holdfast/internal/rules"
	"github.com/KolyaSotnichenko/holdfast/internal/sync"
)

// epoch це початок віртуального часу. Значення довільне.
var epoch = time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)

// NetConfig описує мережу.
type NetConfig struct {
	Loss       float64 // імовірність втрати повідомлення
	Duplicate  float64
	MinLatency time.Duration
	MaxLatency time.Duration
	Spike      float64 // імовірність, що повідомлення затримається до SpikeMax
	SpikeMax   time.Duration
	Bandwidth  float64 // байтів за секунду на вихід кожного вузла, 0 без ліміту
}

// DiskConfig описує диски.
type DiskConfig struct{ MinSync, MaxSync time.Duration }

// Process це програма вузла: хост, клієнт або зловмисник.
type Process interface {
	Handle(from net.NodeID, raw []byte)
	Start()
}

// Node це комп'ютер у симуляції. Диск і налаштування переживають аварію процесу.
type Node struct {
	Name     string
	ID       net.NodeID
	Key      ed25519.PrivateKey
	Disk     *Disk
	Consents *replica.Consents // лише для хостів

	author ed25519.PrivateKey // лише для клієнтів
	custom func(env sync.Env) Process

	proc   Process
	up     bool
	life   int // номер запуску: події минулих запусків не виконуються
	freeAt time.Time

	limit int    // більше нуля в помічника
	holds []hold // його простори

	receipts map[ref]bool // квитанції, видані з цього диска
	wipedAt  time.Time
}

// Host повертає процес хоста або nil, якщо вузол вимкнено.
func (n *Node) Host() *replica.Host {
	h, _ := n.proc.(*replica.Host)
	if !n.up {
		return nil
	}
	return h
}

// Client повертає процес клієнта або nil, якщо вузол вимкнено.
func (n *Node) Client() *replica.Client {
	c, _ := n.proc.(*replica.Client)
	if !n.up {
		return nil
	}
	return c
}

// Up каже, чи працює вузол.
func (n *Node) Up() bool { return n.up }

// World це вся симуляція. Не для одночасного доступу з кількох горутин.
type World struct {
	Seed uint64
	Net  NetConfig
	Disk DiskConfig
	Conf replica.Config

	Traffic map[string]int // надіслані байти за типом повідомлення
	Check   *Checker
	Filter  func(from, to *Node, m net.Message) net.Message // якщо задано, підміняє повідомлення, nil губить

	rng    *rand.Rand
	now    time.Time
	queue  events
	serial uint64
	nodes  []*Node
	byID   map[net.NodeID]*Node
	cut    map[[2]net.NodeID]bool // перерізані напрямки
	trace  hash.Hash
	log    *strings.Builder
	rules  *rules.Engine // один на всіх: вузли працюють по черзі
}

// NewWorld створює порожній світ.
func NewWorld(seed uint64) *World {
	w := &World{
		Seed: seed,
		Net: NetConfig{MinLatency: 10 * time.Millisecond, MaxLatency: 120 * time.Millisecond,
			SpikeMax: 3 * time.Second, Bandwidth: 20e6 / 8},
		Disk:    DiskConfig{MinSync: 2 * time.Millisecond, MaxSync: 20 * time.Millisecond},
		Conf:    replica.DefaultConfig,
		Traffic: map[string]int{},
		rng:     rand.New(rand.NewPCG(seed, 0x486f6c6466617374)),
		now:     epoch,
		byID:    map[net.NodeID]*Node{},
		cut:     map[[2]net.NodeID]bool{},
		trace:   sha256.New(),
		rules:   rules.New(),
	}
	w.Check = newChecker(w)
	return w
}

// Now повертає віртуальний час від початку симуляції.
func (w *World) Now() time.Duration { return w.now.Sub(epoch) }

// Rand повертає генератор сценарію.
func (w *World) Rand() *rand.Rand { return w.rng }

// Nodes повертає всі вузли за порядком створення.
func (w *World) Nodes() []*Node { return w.nodes }

// Trace повертає хеш усього перебігу (SIM-1).
func (w *World) Trace() string { return fmt.Sprintf("%x", w.trace.Sum(nil)) }

// Record вмикає журнал подій для налагодження.
func (w *World) Record() { w.log = &strings.Builder{} }

// Log повертає журнал.
func (w *World) Log() string {
	if w.log == nil {
		return ""
	}
	return w.log.String()
}

func (w *World) note(format string, args ...any) {
	line := fmt.Sprintf("%12s ", w.Now()) + fmt.Sprintf(format, args...) + "\n"
	io.WriteString(w.trace, line)
	if w.log != nil {
		w.log.WriteString(line)
	}
}

// key створює сталу пару ключів.
func (w *World) key(name string) ed25519.PrivateKey {
	seed := sha256.Sum256(fmt.Appendf(nil, "sim/%d/%s", w.Seed, name))
	return ed25519.NewKeyFromSeed(seed[:])
}

func (w *World) addNode(n *Node) *Node {
	n.Key = w.key(n.Name)
	n.ID = core.PublicKeyOf(n.Key)
	n.Disk = newDisk()
	n.receipts = map[ref]bool{}
	w.nodes = append(w.nodes, n)
	w.byID[n.ID] = n
	w.Start(n)
	return n
}

// AddHost додає й запускає хост.
func (w *World) AddHost(name string) *Node {
	return w.addNode(&Node{Name: name, Consents: replica.NewConsents()})
}

// AddClient додає й запускає клієнта.
func (w *World) AddClient(name string) *Node {
	return w.addNode(&Node{Name: name, author: w.key("author/" + name)})
}

// AddHelper додає помічника людини user (LC-9), який тримає до limit байтів. Після кожного
// запуску він відкриває простори з holds.
func (w *World) AddHelper(name string, limit int) *Node {
	return w.addNode(&Node{Name: name, limit: limit})
}

// Hold дає помічникові простір разом із доведенням, яке підписала людина user.
func (w *World) Hold(n *Node, space core.ID, user *Node, hosts ...net.NodeID) {
	n.holds = append(n.holds, hold{space, hosts, &net.Access{Space: space, Key: user.Author(), Sig: core.SignAccess(user.author, space, n.ID)}})
	n.Client().Hold(space, hosts, []*net.Access{n.holds[len(n.holds)-1].proof})
}

type hold struct {
	space core.ID
	hosts []net.NodeID
	proof *net.Access
}

// AddCustom додає вузол зі своєю програмою, наприклад зловмисника.
func (w *World) AddCustom(name string, start func(n *Node, env sync.Env) Process) *Node {
	n := &Node{Name: name, Consents: replica.NewConsents()}
	n.custom = func(env sync.Env) Process { return start(n, env) }
	return w.addNode(n)
}

// Author повертає публічний ключ користувача клієнта.
func (n *Node) Author() core.PublicKey { return core.PublicKeyOf(n.author) }

// Consent підписує згоду хоста й додає її до його налаштувань.
func (w *World) Consent(n *Node, terms core.GrantTerms) *core.Grant {
	w.serial++
	binary.LittleEndian.PutUint64(terms.Nonce[:], w.serial)
	if terms.Quota == 0 {
		terms.Quota = 1 << 40
	}
	g, err := core.SignGrant(n.Key, terms)
	if err != nil {
		panic(err)
	}
	n.Consents.Give(g)
	w.Check.consents[n] = append(w.Check.consents[n], consent{grant: g})
	return g
}

// Leave змушує хост відмовитися від згоди.
func (w *World) Leave(n *Node, g *core.Grant) {
	w.note("%s leaves", n.Name)
	for i, c := range w.Check.consents[n] {
		if c.grant == g {
			w.Check.consents[n][i].ended = true
		}
	}
	n.Host().Leave(g)
}

// Block змушує хост заборонити простір.
func (w *World) Block(n *Node, space core.ID) {
	w.note("%s blocks %s", n.Name, space)
	if w.Check.bad[n] == nil {
		w.Check.bad[n] = map[core.ID]bool{}
	}
	w.Check.bad[n][space] = true
	n.Host().BlockSpace(space)
}

// env це все, що бачить один запуск процесу.
type env struct {
	w    *World
	n    *Node
	life int
}

func (e env) Now() time.Time { return e.w.now }

func (e env) After(d time.Duration, f func()) {
	e.w.schedule(d, func() {
		if e.alive() {
			f()
		}
	})
}

func (e env) alive() bool { return e.n.up && e.n.life == e.life }

func (e env) Send(to net.NodeID, _ net.Protocol, raw []byte) {
	if e.alive() {
		e.w.send(e.n, to, raw)
	}
}

// Start запускає вимкнений вузол.
func (w *World) Start(n *Node) {
	if n.up {
		return
	}
	n.up = true
	n.life++
	w.note("start %s", n.Name)
	e := env{w, n, n.life}
	seed := sha256.Sum256(fmt.Appendf(nil, "sim/%d/rand/%s/%d", w.Seed, n.Name, n.life))
	full := sync.Env{Net: e, Clock: e, Store: diskView{n.Disk, e}, Rand: rand.NewChaCha8(seed), Rules: w.rules}
	obs := func(ev replica.Event) { w.Check.observe(n, ev) }
	var err error
	switch {
	case n.custom != nil:
		n.proc = n.custom(full)
	case n.author != nil:
		var c *replica.Client
		c, err = replica.NewClient(n.Key, n.author, w.Conf, full, obs)
		n.proc = c
	case n.limit > 0:
		var c *replica.Client
		if c, err = replica.NewHelper(n.Key, n.limit, w.Conf, full, obs); err == nil {
			for _, h := range n.holds {
				c.Hold(h.space, h.hosts, []*net.Access{h.proof})
			}
		}
		n.proc = c
	default:
		var h *replica.Host
		h, err = replica.NewHost(n.Key, w.Conf, full, n.Consents, obs)
		n.proc = h
	}
	if err != nil {
		w.Check.fail("INV-2", "%s cannot start: %v", n.Name, err)
		n.up = false
		return
	}
	w.Check.restarted(n)
	// Різні вузли не б'ються в унісон.
	w.schedule(w.between(0, w.Conf.Heartbeat), func() {
		if e.alive() {
			n.proc.Start()
		}
	})
}

// Crash миттєво зупиняє процес. Незавершений fsync або вдався, або ні.
func (w *World) Crash(n *Node) {
	if !n.up {
		return
	}
	w.note("crash %s", n.Name)
	n.up = false
	n.Disk.crash(w, n)
}

// Wipe зупиняє вузол і знищує його дані. Ключ і налаштування лишаються: оператор
// відновив їх із копії.
func (w *World) Wipe(n *Node) {
	w.Crash(n)
	w.note("wipe %s", n.Name)
	n.wipedAt = w.now
	n.receipts = map[ref]bool{}
	n.Disk.wipe(w, n)
}

// Cut перерізає зв'язок від a до b.
func (w *World) Cut(a, b *Node) { w.cut[[2]net.NodeID{a.ID, b.ID}] = true }

// Partition ділить мережу: вузли з групи бачать лише одне одного.
func (w *World) Partition(group ...*Node) {
	w.note("partition %d", len(group))
	for _, a := range w.nodes {
		for _, b := range w.nodes {
			if slices.Contains(group, a) != slices.Contains(group, b) {
				w.Cut(a, b)
			}
		}
	}
}

// Heal відновлює всі зв'язки.
func (w *World) Heal() {
	w.note("heal")
	clear(w.cut)
}

func (w *World) between(lo, hi time.Duration) time.Duration {
	if hi <= lo {
		return lo
	}
	return lo + time.Duration(w.rng.Int64N(int64(hi-lo)))
}

func (w *World) send(from *Node, to net.NodeID, raw []byte) {
	m, err := net.Decode(raw)
	if err != nil {
		panic(fmt.Sprintf("sim: %s sent garbage: %v", from.Name, err))
	}
	w.Check.sent(from, m)
	w.Traffic[m.Name()] += len(raw)
	dst := w.byID[to]
	if dst == nil {
		return
	}
	start := w.now
	if w.Net.Bandwidth > 0 {
		if from.freeAt.After(start) {
			start = from.freeAt
		}
		start = start.Add(time.Duration(float64(len(raw)) / w.Net.Bandwidth * float64(time.Second)))
		from.freeAt = start
	}
	if w.Filter != nil {
		if m = w.Filter(from, dst, m); m == nil {
			return
		}
		raw = net.Encode(m)
	}
	copies := 1
	if w.rng.Float64() < w.Net.Duplicate {
		copies = 2
	}
	for range copies {
		if w.rng.Float64() < w.Net.Loss {
			continue
		}
		latency := w.between(w.Net.MinLatency, w.Net.MaxLatency)
		if w.rng.Float64() < w.Net.Spike {
			latency = w.between(latency, w.Net.SpikeMax)
		}
		w.schedule(start.Sub(w.now)+latency, func() {
			// Розділення перевіряємо під час доставки: повідомлення в дорозі теж
			// губляться.
			if !dst.up || w.cut[[2]net.NodeID{from.ID, to}] {
				return
			}
			w.note("%s > %s %s %x", from.Name, dst.Name, m.Name(), sha256.Sum256(raw))
			dst.proc.Handle(from.ID, slices.Clone(raw))
		})
	}
}

// event це майбутній крок. Одночасні кроки йдуть у порядку створення.
type event struct {
	at     time.Time
	serial uint64
	do     func()
}

type events []event

func (q events) Len() int { return len(q) }
func (q events) Less(i, j int) bool {
	if !q[i].at.Equal(q[j].at) {
		return q[i].at.Before(q[j].at)
	}
	return q[i].serial < q[j].serial
}
func (q events) Swap(i, j int) { q[i], q[j] = q[j], q[i] }
func (q *events) Push(x any)   { *q = append(*q, x.(event)) }
func (q *events) Pop() any {
	old := *q
	e := old[len(old)-1]
	old[len(old)-1] = event{}
	*q = old[:len(old)-1]
	return e
}

func (w *World) schedule(d time.Duration, f func()) {
	w.serial++
	heap.Push(&w.queue, event{w.now.Add(max(d, 0)), w.serial, f})
}

// At виконує крок сценарію через d.
func (w *World) At(d time.Duration, f func()) { w.schedule(d, f) }

// step виконує одну подію й перевіряє інваріанти (SIM-4).
func (w *World) step() {
	e := heap.Pop(&w.queue).(event)
	w.now = e.at
	e.do()
	w.Check.step()
}

// Run просуває час на d.
func (w *World) Run(d time.Duration) { w.RunUntil(d, func() bool { return false }) }

// RunUntil просуває час, доки done не поверне true або не мине limit. Повертає
// останнє значення done.
func (w *World) RunUntil(limit time.Duration, done func() bool) bool {
	end := w.now.Add(limit)
	for !w.Check.Failed() {
		if done() {
			return true
		}
		if len(w.queue) == 0 || w.queue[0].at.After(end) {
			w.now = end
			return done()
		}
		w.step()
	}
	return false
}
