package replica

import (
	"crypto/ed25519"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/net"
	"github.com/KolyaSotnichenko/holdfast/internal/sync"
	"github.com/KolyaSotnichenko/holdfast/internal/vault"
)

// maxKnown обмежує кількість хостів-підказок на простір.
const maxKnown = 64

// ErrUnknownSpace: клієнт ще не має genesis цього простору.
var ErrUnknownSpace = errors.New("replica: unknown space")

// Client це легкий клієнт: підписує операції, тримає локальний кеш і чергу
// (розділ 11 SPEC). Нікому не зберігає даних.
type Client struct {
	author ed25519.PrivateKey // ключ користувача, не вузла (ID-1)
	self   net.NodeID
	cfg    Config
	env    sync.Env
	obs    Observer
	// OnOffer отримує відповідь на AskSpace. nil замість згоди означає відмову.
	OnOffer func(host net.NodeID, g *core.Grant)

	com     *sync.Committer
	view    *view
	auditor *auditor
	spaces  map[core.ID]*opened
	limit   int // скільки байтів може тримати помічник; 0 означає без межі
	stopped bool
}

// opened це простір, відкритий у клієнті.
type opened struct {
	*sync.Space
	known     []net.NodeID // хости-підказки (LC-3b)
	queue     []*write     // за порядком створення
	acks      map[core.ID]map[net.NodeID]bool
	retries   map[net.NodeID]*retry
	refused   net.Code // остання відмова
	announced time.Time
	rounds    rounds
	audited   time.Time

	guest  ed25519.PrivateKey       // ключ запрошення, за яким відкрили простір
	proved map[net.NodeID]time.Time // коли доводили доступ хосту, який відмовив
	vault  *vault.Vault             // лише для приватного простору, див. keys
	proofs []*net.Access            // готові доведення помічника (LC-9b)
	over   bool                     // копія не вмістилася в limit і більше не росте
}

// write це власна операція, яку ще треба надсилати (REP-6, REP-6a).
type write struct {
	op    *core.Op
	extra []net.NodeID // активні хости до зміни пулу: вони мають дізнатися про неї
	local bool         // пройшла fsync на пристрої
	saved bool         // є W квитанцій
	sent  map[net.NodeID]bool
}

// retry це розклад повторів для одного хоста. Повторюємо завжди все, на що немає
// квитанцій, одним пакетом: інакше операції могли б вічно розминатися, наприклад
// genesis і hosts, які новому хосту потрібні разом (REP-6b).
type retry struct {
	tries int // поспіль без жодної квитанції
	at    time.Time
}

// NewClient відновлює клієнта з диска. node це ключ вузла, author ключ
// користувача. Почати роботу має Start.
func NewClient(node, author ed25519.PrivateKey, cfg Config, env sync.Env, obs Observer) (*Client, error) {
	return newClient(node, author, 0, cfg, env, obs)
}

func newClient(node, author ed25519.PrivateKey, limit int, cfg Config, env sync.Env, obs Observer) (*Client, error) {
	c := &Client{author: author, self: core.PublicKeyOf(node), cfg: cfg, env: env, obs: obs,
		spaces: map[core.ID]*opened{}, limit: limit}
	c.com = sync.NewCommitter(env.Store, func(err error) {
		c.stopped = true
		obs(Event{Kind: EventDiskFailed, Err: err})
	})
	c.view = newView(c.self, &c.cfg, env.Clock.Now)
	c.auditor = &auditor{cfg: &c.cfg, env: env, view: c.view, obs: obs}
	records, done, err := env.Store.Load()
	if err != nil {
		return nil, err
	}
	finished := map[core.ID]bool{}
	for _, id := range done {
		finished[id] = true
	}
	for _, r := range records {
		sp := c.space(r.Space)
		var before []net.NodeID
		if sp.Graph() != nil {
			before = hostsOf(sp.Graph().Pool())
		}
		if err := sp.Restore(r.Raw); err != nil {
			return nil, err
		}
		if op := sp.Graph().Get(r.ID); c.mine(op) && !finished[r.ID] {
			w := newWrite(op)
			w.local = true
			if op.Kind() == core.KindHosts {
				w.extra = before // хто з них був активним, після перезапуску вже не відомо
			}
			sp.queue = append(sp.queue, w)
		}
	}
	return c, nil
}

func newWrite(op *core.Op) *write {
	return &write{op: op, sent: map[net.NodeID]bool{}}
}

func (c *Client) space(id core.ID) *opened {
	sp := c.spaces[id]
	if sp == nil {
		sp = &opened{Space: sync.NewSpace(id, c.cfg.Sync, c.env, c.com, (*clientHandler)(c)),
			acks: map[core.ID]map[net.NodeID]bool{}, retries: map[net.NodeID]*retry{},
			proved: map[net.NodeID]time.Time{}, audited: c.env.Clock.Now()}
		c.spaces[id] = sp
	}
	return sp
}

// Start запускає періодичну роботу.
func (c *Client) Start() {
	c.heartbeat()
	c.retry()
}

// Create створює простір, власником якого є користувач.
func (c *Client) Create(m core.Manifest) (*core.Op, error) {
	m.Owner = core.PublicKeyOf(c.author)
	op, err := core.Sign(c.author, core.Body{Kind: core.KindGenesis, Payload: m.Encode()})
	if err != nil {
		return nil, err
	}
	return op, c.enqueue(c.space(op.ID()), op)
}

// Spaces повертає простори, відкриті в клієнті.
func (c *Client) Spaces() []core.ID { return c.ids() }

// Open приєднує простір, який уже хтось створив, або додає підказки до вже
// відкритого. hosts каже, де шукати. Довіряти їм не потрібно (LC-3b).
func (c *Client) Open(id core.ID, hosts []net.NodeID) {
	sp := c.space(id)
	sp.known = uniqueExcept(append(slices.Clone(hosts), sp.known...), c.self)
	if len(sp.known) > maxKnown {
		sp.known = uniqueExcept(slices.Clone(hosts[:min(len(hosts), maxKnown)]), c.self)
	}
	for _, n := range hosts {
		c.announce(sp, n, false)
	}
}

// SetHosts публікує пул простору (HOST-3).
func (c *Client) SetHosts(id core.ID, grants []*core.Grant) (*core.Op, error) {
	return c.Append(id, core.KindHosts, core.EncodeHosts(grants))
}

// Append створює операцію поверх усього, що клієнт бачить. Коли її збережено,
// надійде EventSaved. У приватному просторі вміст data шифрує сам, а після зміни прав
// одразу роздає ключі.
func (c *Client) Append(id core.ID, kind core.Kind, payload []byte) (*core.Op, error) {
	if c.author == nil {
		return nil, ErrNoAuthor
	}
	sp := c.spaces[id]
	if sp == nil || sp.Graph() == nil {
		return nil, ErrUnknownSpace
	}
	if v := c.keys(sp); v != nil && kind == core.KindData {
		var err error
		if payload, err = v.Seal(payload); err != nil {
			return nil, err
		}
	}
	op, err := c.appendBy(c.author, sp, kind, payload)
	if err != nil || kind != core.KindACL {
		return op, err
	}
	return op, c.shareKeys(sp)
}

func (c *Client) appendBy(author ed25519.PrivateKey, sp *opened, kind core.Kind, payload []byte) (*core.Op, error) {
	heads := sp.Heads()
	op, err := core.Sign(author, core.Body{Space: sp.ID(), Parents: heads[:min(len(heads), core.MaxParents)],
		Kind: kind, Payload: payload})
	if err != nil {
		return nil, err
	}
	return op, c.enqueue(sp, op)
}

func (c *Client) enqueue(sp *opened, op *core.Op) error {
	w := newWrite(op)
	if op.Kind() == core.KindHosts {
		w.extra = c.view.active(sp.Graph())
	}
	sp.queue = append(sp.queue, w)
	if err := sp.Append(c.self, op); err != nil {
		sp.queue = sp.queue[:len(sp.queue)-1]
		return err
	}
	if op.Kind() == core.KindHosts {
		c.watchPools()
	}
	return nil
}

// Space повертає локальну копію простору або nil. Лише для читання.
func (c *Client) Space(id core.ID) *sync.Space {
	if sp := c.spaces[id]; sp != nil {
		return sp.Space
	}
	return nil
}

// Queued повертає кількість операцій, які ще надсилаються, і скільки з них ще не
// мають W квитанцій.
func (c *Client) Queued(id core.ID) (total, unsaved int) {
	sp := c.spaces[id]
	if sp == nil {
		return 0, 0
	}
	for _, w := range sp.queue {
		if !w.saved {
			unsaved++
		}
	}
	return len(sp.queue), unsaved
}

// Unsaved повертає власні операції, які ще не мають W квитанцій.
func (c *Client) Unsaved(id core.ID) (ids []core.ID) {
	if sp := c.spaces[id]; sp != nil {
		for _, w := range sp.queue {
			if !w.saved {
				ids = append(ids, w.op.ID())
			}
		}
	}
	return ids
}

// Resume кажуть, коли пристрій прокинувся або мережа з'явилася знову. Мовчання хостів
// за цей час нічого не означає, тому всіх вважаємо живими, як після запуску (REP-2a),
// і одразу все повторюємо.
func (c *Client) Resume() {
	if c.stopped {
		return
	}
	for n := range c.view.seen {
		c.view.seen[n] = c.env.Clock.Now()
	}
	for _, sp := range c.spaces {
		clear(sp.retries)
		sp.announced = time.Time{}
	}
	c.beat()
	c.resend()
}

// Reconnected кажуть, коли з'єднання з хостом відновилося: усе, що загубилося дорогою до
// нього, повторюємо одразу, а не за розкладом. Про інші хости це нічого не каже.
func (c *Client) Reconnected(host net.NodeID) {
	if c.stopped {
		return
	}
	for _, sp := range c.spaces {
		delete(sp.retries, host)
	}
	c.env.Send(host, &net.Ping{})
	c.resend()
}

// Receipts повертає, скільки хостів чинного пулу підтвердили операцію.
func (c *Client) Receipts(space, op core.ID) (n int) {
	if sp := c.spaces[space]; sp != nil && sp.Graph() != nil {
		for _, h := range hostsOf(sp.Graph().Pool()) {
			if sp.acks[op][h] {
				n++
			}
		}
	}
	return n
}

// Status повертає стан простору й останню відмову хоста.
func (c *Client) Status(id core.ID) (SpaceStatus, net.Code) {
	sp := c.spaces[id]
	if sp == nil || sp.Graph() == nil {
		var refused net.Code
		if sp != nil {
			refused = sp.refused
		}
		return SpaceStatus{Degraded: true}, refused
	}
	return c.view.spaceStatus(sp.Graph()), sp.refused
}

// Reachable каже, чи відповідає хоч один активний хост простору.
func (c *Client) Reachable(id core.ID) bool {
	sp := c.spaces[id]
	return sp != nil && sp.Graph() != nil && c.reachable(sp)
}

func (c *Client) reachable(sp *opened) bool {
	return slices.ContainsFunc(c.view.active(sp.Graph()), func(n net.NodeID) bool { return c.view.status(n) == Alive })
}

// Lost каже, що в чинному пулі простір узяти ніде: активні хости мовчать або не віддають його
// нам. Тоді хости шукають деінде (LC-3b).
func (c *Client) Lost(id core.ID) bool {
	sp := c.spaces[id]
	return sp == nil || sp.Graph() == nil || c.lost(sp)
}

func (c *Client) lost(sp *opened) bool { return !c.reachable(sp) || sp.refused == net.CodeNoAccess }

// Unreliable каже, чи провалив хост останній аудит.
func (c *Client) Unreliable(space core.ID, host net.NodeID) bool {
	return c.view.unreliable[hostSpace{host, space}]
}

// Audit перевіряє хост на вибірці операцій, на які він дав квитанції (REP-8).
func (c *Client) Audit(space core.ID, host net.NodeID) {
	sp := c.spaces[space]
	if sp == nil || sp.Graph() == nil {
		return
	}
	var ids []core.ID
	for _, id := range sp.Graph().Since(0) {
		if sp.acks[id][host] {
			ids = append(ids, id)
		}
	}
	c.auditor.start(host, space, ids)
}

// Handle обробляє одне повідомлення.
func (c *Client) Handle(from net.NodeID, raw []byte) {
	m, err := net.Decode(raw)
	if err != nil || c.stopped {
		return
	}
	c.view.heard(from)
	switch m := m.(type) {
	case *net.Pong:
		c.view.learn(from, m.State)
	case *net.Heads:
		if sp := c.spaces[m.Space]; sp != nil {
			key := hostSpace{from, m.Space}
			lacked := !c.view.complete[key]
			if sp.refused == net.CodeNoAccess {
				sp.refused = ""
			}
			sp.HandleHeads(from, m, c.serves(sp, from))
			c.view.claimed(from, sp.Space, m.Heads, sp.rounds)
			if lacked && c.view.complete[key] && sp.retries[from] != nil {
				// REP-3c: запис міг обігнати останню сторінку й отримати відмову.
				sp.retries[from].at = time.Time{}
				c.push(sp)
			}
		}
	case *net.Pull:
		if sp := c.spaces[m.Space]; sp != nil && c.serves(sp, from) {
			if sp.HandlePull(from, m) && sp.retries[from] != nil {
				sp.retries[from].at = time.Time{} // REP-3c: тепер хост зможе дати квитанції
				c.push(sp)
			}
		}
	case *net.Ops:
		if sp := c.spaces[m.Space]; sp != nil {
			before := c.role(sp)
			sp.HandleOps(from, m)
			c.watchPools()
			if isPrivate(sp.Space) && c.role(sp) != before {
				// Досі простір віддавали за запрошенням, яке можуть вимкнути.
				for _, h := range c.view.active(sp.Graph()) {
					c.announce(sp, h, false)
				}
			}
		}
	case *net.Receipt:
		c.handleReceipt(from, m)
	case *net.Refuse:
		if sp := c.spaces[m.Space]; sp != nil {
			sp.refused = m.Code
			if m.Code == net.CodeNoAccess {
				c.denied(from, sp)
			}
			if m.Code == net.CodeNotHeld && sp.Graph() != nil {
				delete(c.view.complete, hostSpace{from, sp.ID()})
				if slices.Contains(c.view.active(sp.Graph()), from) {
					c.announce(sp, from, true) // REP-3c
				}
			}
		}
	case *net.Offer:
		c.handleOffer(from, m.Grant)
	case *net.OfferVia:
		if len(m.Grant) > 0 {
			c.handleOffer(m.Host, m.Grant)
		}
	case *net.Proof:
		if sp := c.spaces[m.Space]; sp != nil && sp.Graph() != nil {
			c.auditor.proof(from, sp.Graph(), m)
		}
	}
}

func (c *Client) handleReceipt(from net.NodeID, m *net.Receipt) {
	r, err := core.DecodeReceipt(m.Raw)
	if err != nil {
		return // LC-2
	}
	sp := c.spaces[r.Space]
	if sp == nil || sp.Graph() == nil || !sp.Graph().Has(r.Op) {
		return
	}
	if sp.acks[r.Op] == nil {
		sp.acks[r.Op] = map[net.NodeID]bool{}
	}
	sp.acks[r.Op][r.Host()] = true
	if t := sp.retries[r.Host()]; t != nil {
		t.tries = 0
	}
	c.settle(sp)
	// SYNC-4a: інакше хост нового простору не знав би, що ми підписані, до наступної звірки.
	drained := !slices.ContainsFunc(sp.queue, func(w *write) bool { return !sp.acks[w.op.ID()][r.Host()] })
	if drained && !c.view.complete[hostSpace{r.Host(), sp.ID()}] && slices.Contains(c.view.active(sp.Graph()), r.Host()) {
		c.announce(sp, r.Host(), false)
	}
}

// settle рахує квитанції хостів чинного пулу: після W операцію збережено, після R
// (або всіх придатних хостів) її більше не треба надсилати (REP-6a).
func (c *Client) settle(sp *opened) {
	g := sp.Graph()
	pool, m := hostsOf(g.Pool()), g.Manifest()
	enough := min(int(m.R), len(c.view.eligible(g)))
	sp.queue = slices.DeleteFunc(sp.queue, func(w *write) bool {
		acks := sp.acks[w.op.ID()]
		n := 0
		for _, h := range pool {
			if acks[h] {
				n++
			}
		}
		if n >= int(m.W) && !w.saved {
			w.saved = true
			c.obs(Event{Kind: EventSaved, Space: sp.ID(), Op: w.op.ID()})
		}
		told := len(w.extra) == 0 || slices.ContainsFunc(w.extra, func(h net.NodeID) bool { return acks[h] })
		if !w.saved || n < enough || !told {
			return false
		}
		c.com.Done(w.op.ID())
		return true
	})
}

// push надсилає операції з черги тим хостам, від яких ще немає квитанцій.
func (c *Client) push(sp *opened) {
	g := sp.Graph()
	if g == nil || len(sp.queue) == 0 || len(g.Pool()) == 0 {
		return
	}
	// Новий простір починаємо надсилати, коли на диску вже є і пул: без нього хост
	// відмовить.
	if sp.queue[0].op.Kind() == core.KindGenesis && slices.ContainsFunc(sp.queue, func(w *write) bool {
		return !w.local && w.op.Kind() == core.KindHosts
	}) {
		return
	}
	now := c.env.Clock.Now()
	targets := c.view.active(g)
	for _, w := range sp.queue {
		targets = append(targets, w.extra...)
	}
	active := c.view.active(g)
	for _, h := range uniqueExcept(targets, c.self) {
		t := sp.retries[h]
		if t == nil {
			t = &retry{}
			sp.retries[h] = t
		}
		due, repeated := !now.Before(t.at), false
		msg, size := &net.Ops{Space: sp.ID(), Receipts: true}, 0
		send := func() {
			if len(msg.Ops) > 0 {
				c.env.Send(h, msg)
				msg, size = &net.Ops{Space: sp.ID(), Receipts: true}, 0
			}
		}
		for _, w := range sp.queue {
			if !w.local || sp.acks[w.op.ID()][h] || w.sent[h] && !due ||
				!slices.Contains(active, h) && !slices.Contains(w.extra, h) {
				continue
			}
			repeated = repeated || w.sent[h]
			w.sent[h] = true
			raw := w.op.Encode()
			if size+len(raw) > c.cfg.Sync.PageBytes {
				send()
			}
			msg.Ops, size = append(msg.Ops, raw), size+len(raw)
		}
		if due && (repeated || len(msg.Ops) > 0) {
			t.at = now.Add(min(c.cfg.RetryMin<<min(t.tries, 10), c.cfg.RetryMax))
			t.tries++
		}
		send()
	}
}

func (c *Client) ids() []core.ID { return slices.SortedFunc(maps.Keys(c.spaces), core.ID.Compare) }

// retry повторює надсилання (REP-6).
func (c *Client) retry() {
	if c.stopped {
		return
	}
	c.resend()
	c.env.Clock.After(c.cfg.RetryMin, c.retry)
}

func (c *Client) resend() {
	for _, id := range c.ids() {
		if sp := c.spaces[id]; sp.Graph() != nil {
			c.settle(sp) // пул міг змінитися
			c.push(sp)
		}
	}
}

func (c *Client) peers() []net.NodeID {
	var nodes []net.NodeID
	for _, sp := range c.spaces {
		if sp.Graph() != nil {
			nodes = append(nodes, hostsOf(sp.Graph().Pool())...)
		}
	}
	return uniqueExcept(nodes, c.self)
}

func (c *Client) watchPools() { c.view.watch(c.peers()) }

func (c *Client) heartbeat() {
	if c.stopped {
		return
	}
	c.beat()
	c.env.Clock.After(c.cfg.Heartbeat, c.heartbeat)
}

// beat перевіряє, які хости живі, звіряє голови й веде аудити.
func (c *Client) beat() {
	c.watchPools()
	for _, n := range c.peers() {
		c.env.Send(n, &net.Ping{})
	}
	c.auditor.tick()
	now := c.env.Clock.Now()
	for _, id := range c.ids() {
		sp := c.spaces[id]
		if !sp.Syncing() {
			// Помилка тут означає, що права змінилися: спробуємо наступного разу.
			_ = c.shareKeys(sp)
		}
		hosts := sp.known
		var active []net.NodeID
		lacking := false // якийсь активний хост мовчить
		if sp.Graph() != nil {
			active = c.view.active(sp.Graph())
			hosts = slices.Clone(active)
			// Копію зниклого хоста вже міг забрати запасний, а ми ще чекаємо T_down.
			if lacking = slices.ContainsFunc(active, func(n net.NodeID) bool { return c.view.status(n) != Alive }); lacking {
				hosts = uniqueExcept(append(hosts, c.view.eligible(sp.Graph())...), c.self)
			}
			if c.lost(sp) {
				hosts = uniqueExcept(append(hosts, sp.known...), c.self)
			}
		}
		regular := now.Sub(sp.announced) >= c.cfg.HeadsEvery || sp.Graph() == nil
		if regular {
			sp.announced = now
			sp.rounds.next(sp.Len())
		}
		for _, n := range active {
			// Те, чого бракувало нам, уже могло надійти.
			if heads, ok := sp.Heard(n); ok {
				c.view.recheck(n, sp.Space, heads, sp.rounds)
			}
		}
		for _, n := range hosts {
			invite := slices.Contains(active, n)
			// Хост без повної копії питаємо частіше, щоб вона з'явилася швидше.
			if regular || (invite || lacking) && !c.view.complete[hostSpace{n, id}] {
				c.announce(sp, n, invite) // REP-3c, SYNC-4
			}
		}
		if sp.Graph() != nil && now.Sub(sp.audited) >= c.cfg.AuditEvery {
			sp.audited = now
			for _, n := range hostsOf(sp.Graph().Pool()) {
				c.Audit(id, n)
			}
		}
	}
}

// clientHandler реалізує sync.Handler.
type clientHandler Client

func (*clientHandler) Admit(*sync.Space, *core.Op) net.Code { return "" }

// Room обмежує лише помічника (GUI-13): свої записи людини клієнт приймає завжди.
func (ch *clientHandler) Room(s *sync.Space, _ net.NodeID, _ *core.Op, size int) net.Code {
	c := (*Client)(ch)
	if c.limit == 0 {
		return ""
	}
	sp := c.spaces[s.ID()]
	if sp.over = sp.over || c.Bytes()+size > c.limit; sp.over {
		return net.CodeQuota
	}
	return ""
}

func (ch *clientHandler) Accepted(s *sync.Space, op *core.Op, from net.NodeID) {
	ch.obs(Event{Kind: EventAccepted, Space: s.ID(), Op: op.ID(), Node: from})
}

func (ch *clientHandler) Rejected(s *sync.Space, id core.ID, from net.NodeID, err error) {
	if !errors.Is(err, sync.ErrEvicted) {
		ch.obs(Event{Kind: EventRejected, Space: s.ID(), Op: id, Node: from, Err: err})
	}
}

// Durable дозволяє надсилати власну операцію. Раніше не можна: після аварії клієнт
// міг би створити іншу операцію поверх старого стану, не знаючи про цю.
func (ch *clientHandler) Durable(s *sync.Space, id core.ID) {
	c := (*Client)(ch)
	sp := c.spaces[s.ID()]
	for _, w := range sp.queue {
		if w.op.ID() == id {
			w.local = true
			c.push(sp)
			return
		}
	}
}
