package replica

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"maps"
	"slices"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/net"
	"github.com/KolyaSotnichenko/holdfast/internal/sync"
)

// Host зберігає простори, на які погодився його оператор.
type Host struct {
	key      ed25519.PrivateKey
	self     net.NodeID
	cfg      Config
	env      sync.Env
	consents *Consents
	obs      Observer

	com     *sync.Committer
	view    *view
	auditor *auditor
	spaces  map[core.ID]*held
	score   map[net.NodeID]int     // мінус один за кожну невалідну операцію (SYNC-2)
	stopped bool                   // після помилки диска
	recent  map[string][]time.Time // коли давали згоди новим ключам з цієї адреси (HOST-7b)
	relayed []relayed              // передані прохання без відповіді (HOST-7f)

	// Origin каже, з якої мережевої адреси прийшов вузол. Порожньо, якщо невідомо: тоді
	// обмеження на адресу не діє.
	Origin func(net.NodeID) string
}

// held це простір, який хост зберігає.
type held struct {
	*sync.Space
	waiters   map[core.ID]map[net.NodeID]bool // хто чекає на квитанцію
	subs      map[net.NodeID]time.Time        // коли востаннє надсилав голови
	readers   map[net.NodeID][]core.PublicKey // хто довів доступ до приватного простору
	active    []net.NodeID                    // останній відомий активний набір
	announced time.Time
	rounds    rounds
	audited   time.Time

	surplusSince time.Time // нуль, якщо хост не зайвий
	promised     time.Time // до цього часу видаляти не можна
	check        *holdCheck
}

// NewHost відновлює хост із диска. Почати роботу має Start.
func NewHost(key ed25519.PrivateKey, cfg Config, env sync.Env, consents *Consents, obs Observer) (*Host, error) {
	h := &Host{key: key, self: core.PublicKeyOf(key), cfg: cfg, env: env, consents: consents, obs: obs,
		spaces: map[core.ID]*held{}, score: map[net.NodeID]int{}, recent: map[string][]time.Time{}}
	h.com = sync.NewCommitter(env.Store, func(err error) {
		h.stopped = true
		obs(Event{Kind: EventDiskFailed, Err: err})
	})
	h.view = newView(h.self, &h.cfg, env.Clock.Now)
	h.auditor = &auditor{cfg: &h.cfg, env: env, view: h.view, obs: obs}
	records, _, err := env.Store.Load()
	if err != nil {
		return nil, err
	}
	for _, r := range records {
		sp := h.spaces[r.Space]
		if sp == nil {
			sp = h.newHeld(r.Space)
			// Можливо, перед аварією ми комусь пообіцяли не видаляти (REP-5a).
			sp.promised = env.Clock.Now().Add(cfg.Hold)
			h.spaces[r.Space] = sp
		}
		if err := sp.Restore(r.Raw); err != nil {
			return nil, err
		}
	}
	return h, nil
}

func (h *Host) newHeld(id core.ID) *held {
	return &held{Space: sync.NewSpace(id, h.cfg.Sync, h.env, h.com, (*hostHandler)(h)),
		waiters: map[core.ID]map[net.NodeID]bool{}, subs: map[net.NodeID]time.Time{},
		readers: map[net.NodeID][]core.PublicKey{}, audited: h.env.Clock.Now()}
}

// Start запускає heartbeat.
func (h *Host) Start() {
	h.view.learn(h.self, h.state())
	h.tick()
}

// Space повертає копію простору або nil. Лише для читання.
func (h *Host) Space(id core.ID) *sync.Space {
	if sp := h.spaces[id]; sp != nil {
		return sp.Space
	}
	return nil
}

// Spaces повертає простори, які хост зберігає.
func (h *Host) Spaces() []core.ID { return h.ids() }

// Status повертає стан простору з погляду цього хоста.
func (h *Host) Status(id core.ID) (SpaceStatus, bool) {
	sp := h.spaces[id]
	if sp == nil || sp.Graph() == nil {
		return SpaceStatus{}, false
	}
	st := h.view.spaceStatus(sp.Graph())
	if !sp.Syncing() && slices.Contains(h.view.eligible(sp.Graph()), h.self) {
		st.Copies++
	}
	return st, true
}

// Score повертає оцінку вузла: 0 або менше, якщо він надсилав невалідні операції.
func (h *Host) Score(node net.NodeID) int { return h.score[node] }

func (h *Host) ids() []core.ID { return slices.SortedFunc(maps.Keys(h.spaces), core.ID.Compare) }

func (h *Host) state() net.HostState {
	return net.HostState{Leaves: h.consents.leaveList(), Full: h.consents.fullList()}
}

// Leave скасовує згоду (HOST-4). Дані хост віддає ще LeaveGrace.
func (h *Host) Leave(grant *core.Grant) {
	h.consents.withdraw(h.key, grant, h.env.Clock.Now())
	h.consentsChanged()
}

// BlockSpace забороняє простір і одразу видаляє його (HOST-5).
func (h *Host) BlockSpace(id core.ID) {
	h.consents.setBlocked(id, true)
	h.leaveBlocked()
}

// BlockOwner забороняє всі простори власника (HOST-5).
func (h *Host) BlockOwner(owner core.PublicKey) {
	h.consents.setBanned(owner, true)
	h.leaveBlocked()
}

// Unblock знімає заборону з простору або власника. Скасовані згоди не повертаються:
// потрібна нова.
func (h *Host) Unblock(key [32]byte) {
	h.consents.setBlocked(key, false)
	h.consents.setBanned(key, false)
}

func (h *Host) leaveBlocked() {
	for _, id := range h.ids() {
		g := h.spaces[id].Graph()
		if g == nil || !h.consents.isBlocked(id, g.Manifest().Owner) {
			continue
		}
		owner := g.Manifest().Owner
		for _, grant := range h.consents.grants {
			switch {
			case !grant.Covers(id, owner):
			case grant.Space == id || h.consents.banned[owner]:
				h.consents.withdraw(h.key, grant, h.env.Clock.Now())
			default:
				// Згода для власника діє й на інші його простори, тож її не
				// скасовуємо, а кажемо, що цей простір більше не вміщуємо.
				h.consents.markFull(grant, id)
			}
		}
	}
	h.consentsChanged()
}

func (h *Host) consentsChanged() {
	h.view.learn(h.self, h.state())
	h.pingAll()
	for _, id := range h.ids() {
		h.review(h.spaces[id])
	}
}

// Handle обробляє одне повідомлення.
func (h *Host) Handle(from net.NodeID, raw []byte) {
	m, err := net.Decode(raw)
	if err != nil || h.stopped {
		return
	}
	h.view.heard(from)
	switch m := m.(type) {
	case *net.Ping:
		h.view.learn(from, m.State)
		h.env.Send(from, &net.Pong{State: h.state()})
	case *net.Pong:
		h.view.learn(from, m.State)
	case *net.Heads:
		h.handleHeads(from, m)
	case *net.Pull:
		if sp := h.spaces[m.Space]; sp != nil && !h.mayRead(sp, from) {
			h.refuseAccess(m.Space, from)
		} else if sp != nil {
			sp.HandlePull(from, m)
		} else {
			h.env.Send(from, &net.Ops{Space: m.Space, Seq: m.Seq})
		}
	case *net.Ops:
		h.handleOps(from, m)
	case *net.Challenge:
		h.handleChallenge(from, m)
	case *net.Access:
		h.handleAccess(from, m)
	case *net.Ask:
		h.handleAsk(from, m)
	case *net.AskVia:
		h.handleAskVia(from, m)
	case *net.OfferVia:
		h.handleOfferVia(from, m)
	case *net.Proof:
		h.handleProof(from, m)
	}
}

// Межі пам'яті, яку можуть зайняти незнайомці (NET-6).
const (
	maxUnfounded = 64   // просторів, для яких ще немає genesis
	maxSubs      = 1024 // підписаних вузлів на простір
	maxScores    = 4096
)

func (h *Host) unfounded() (n int) {
	for _, sp := range h.spaces {
		if sp.Graph() == nil {
			n++
		}
	}
	return n
}

func (h *Host) handleHeads(from net.NodeID, m *net.Heads) {
	sp := h.spaces[m.Space]
	if sp == nil {
		switch {
		case !m.Invite || len(m.Heads) == 0:
			if !m.Reply {
				h.env.Send(from, &net.Heads{Space: m.Space, Reply: true})
			}
			return
		case !h.consents.mayAccept(m.Space, h.env.Clock.Now()):
			h.env.Send(from, &net.Refuse{Space: m.Space, Code: net.CodeNoConsent})
			return
		}
		if h.unfounded() >= maxUnfounded {
			return // NET-6: запрошення повторять
		}
		// Доки не прийшов genesis і Admit не дав згоди, на диск нічого не пишемо.
		sp = h.newHeld(m.Space)
		h.spaces[m.Space] = sp
	}
	if _, known := sp.subs[from]; known || len(sp.subs) < maxSubs {
		sp.subs[from] = h.env.Clock.Now()
	}
	may := h.mayRead(sp, from)
	if !may && !m.Reply {
		h.refuseAccess(m.Space, from)
	}
	// Те, чого бракує нам, беремо в будь-кого: можливо, запису про його права ми ще не бачили.
	sp.HandleHeads(from, m, may)
	h.view.claimed(from, sp.Space, m.Heads, sp.rounds)
}

func (h *Host) handleOps(from net.NodeID, m *net.Ops) {
	sp := h.spaces[m.Space]
	if sp == nil {
		if m.Seq != 0 {
			return // запізніла сторінка простору, якого вже немає
		}
		if code := h.found(m); code != "" {
			h.env.Send(from, &net.Refuse{Space: m.Space, Code: code})
			return
		}
		sp = h.newHeld(m.Space)
		h.spaces[m.Space] = sp
	}
	var pool []*core.Grant
	if g := sp.Graph(); g != nil {
		pool = g.Pool()
	}
	for _, o := range sp.HandleOps(from, m) {
		switch {
		case o.Code == net.CodeNoConsent && sp.Graph() == nil:
			sp.Drop()
			delete(h.spaces, m.Space)
			h.env.Send(from, &net.Refuse{Space: m.Space, Code: o.Code})
			return
		case !m.Receipts:
		case o.Code != "":
			h.env.Send(from, &net.Refuse{Space: m.Space, Op: o.ID, Code: o.Code})
		case sp.Durable(o.ID):
			h.receipt(sp.ID(), o.ID, from)
		default:
			if sp.waiters[o.ID] == nil {
				sp.waiters[o.ID] = map[net.NodeID]bool{}
			}
			sp.waiters[o.ID][from] = true
		}
	}
	if g := sp.Graph(); g != nil && !samePool(pool, g.Pool()) {
		h.pingAll() // знайомимося одразу, доки той, хто створив пул, на зв'язку (NET-5a)
		h.review(sp)
	}
}

func samePool(a, b []*core.Grant) bool {
	return slices.EqualFunc(a, b, func(x, y *core.Grant) bool { return x == y })
}

// found вирішує, чи починати зберігати простір, який клієнт щойно створив: перша
// операція має бути genesis, а цей хост має бути активним за операцією hosts із
// того самого пакета (REP-6b).
func (h *Host) found(m *net.Ops) net.Code {
	if len(m.Ops) == 0 || core.IDOf(m.Ops[0]) != m.Space {
		return net.CodeNotHeld
	}
	genesis, err := core.Decode(m.Ops[0])
	if err != nil {
		return net.CodeInvalid
	}
	g, err := core.NewGraph(genesis, core.Limits{}, h.env.Rules)
	if err != nil {
		return net.CodeInvalid
	}
	if !h.consents.Allows(m.Space, g.Manifest().Owner, h.env.Clock.Now()) {
		return net.CodeNoConsent
	}
	for _, raw := range m.Ops[1:] {
		if op, err := core.Decode(raw); err == nil {
			g.Add(op)
		}
	}
	if !slices.Contains(h.view.active(g), h.self) {
		return net.CodeNotHeld
	}
	return ""
}

func (h *Host) receipt(space, op core.ID, to net.NodeID) {
	h.obs(Event{Kind: EventReceipt, Space: space, Op: op, Node: to})
	h.env.Send(to, &net.Receipt{Raw: core.SignReceipt(h.key, space, op).Encode()})
}

func (h *Host) handleChallenge(from net.NodeID, m *net.Challenge) {
	proof := &net.Proof{Space: m.Space, Nonce: m.Nonce, Digests: make([]core.ID, len(m.IDs))}
	for i, id := range m.IDs {
		// Лише з диска: у пам'яті є й те, що ще не пройшло fsync.
		if raw, ok := h.env.Store.Get(m.Space, id); ok {
			proof.Digests[i] = digest(m.Nonce, raw)
		}
	}
	if sp := h.spaces[m.Space]; m.Hold && sp != nil && sp.Graph() != nil {
		now := h.env.Clock.Now()
		if h.consents.Allows(sp.ID(), sp.Graph().Manifest().Owner, now) {
			sp.promised, proof.Promise = now.Add(h.cfg.Hold), true
		}
	}
	h.env.Send(from, proof)
}

func (h *Host) handleProof(from net.NodeID, m *net.Proof) {
	sp := h.spaces[m.Space]
	if sp == nil || sp.Graph() == nil {
		return
	}
	if sp.check != nil && sp.check.proof(h, sp, from, m) {
		h.finishCheck(sp)
		return
	}
	h.auditor.proof(from, sp.Graph(), m)
}

// tick це heartbeat і вся періодична робота.
func (h *Host) tick() {
	if h.stopped {
		return
	}
	h.pingAll()
	h.auditor.tick()
	for _, id := range h.ids() {
		h.review(h.spaces[id])
	}
	h.env.Clock.After(h.cfg.Heartbeat, h.tick)
}

// peers повертає хости пулів усіх просторів, які ми тримаємо, крім себе.
func (h *Host) peers() []net.NodeID {
	var nodes []net.NodeID
	for _, sp := range h.spaces {
		if sp.Graph() != nil {
			nodes = append(nodes, hostsOf(sp.Graph().Pool())...)
		}
	}
	return uniqueExcept(nodes, h.self)
}

func uniqueExcept(nodes []net.NodeID, skip net.NodeID) []net.NodeID {
	slices.SortFunc(nodes, compareNodes)
	return slices.DeleteFunc(slices.Compact(nodes), func(n net.NodeID) bool { return n == skip })
}

func compareNodes(a, b net.NodeID) int { return bytes.Compare(a[:], b[:]) }

func (h *Host) watchPools() { h.view.watch(h.peers()) }

func (h *Host) pingAll() {
	peers := h.peers()
	h.view.watch(peers)
	for _, n := range peers {
		h.env.Send(n, &net.Ping{State: h.state()})
	}
}

// review вирішує, що робити з простором: кого запросити, чи пора його видалити,
// кого перевірити.
func (h *Host) review(sp *held) {
	g := sp.Graph()
	if g == nil {
		if !sp.Pulling() {
			sp.Drop()
			delete(h.spaces, sp.ID()) // запрошення ні до чого не привело
		}
		return
	}
	now := h.env.Clock.Now()
	owner := g.Manifest().Owner
	consent := h.consents.Allows(sp.ID(), owner, now)
	if !consent {
		if h.consents.isBlocked(sp.ID(), owner) || now.Sub(h.consents.endedAt(sp.ID(), owner)) >= h.cfg.LeaveGrace {
			h.drop(sp, Event{Kind: EventLeft, Space: sp.ID()})
			return
		}
	}
	for n, at := range sp.subs {
		if now.Sub(at) >= h.cfg.Subscribed {
			delete(sp.subs, n)
		}
	}
	active := h.view.active(g)
	if !slices.Equal(active, sp.active) || now.Sub(sp.announced) >= h.cfg.HeadsEvery {
		sp.active, sp.announced = active, now
		sp.rounds.next(sp.Len())
		for _, n := range active {
			if n != h.self {
				sp.Announce(n, true, false) // REP-3a, SYNC-4
			}
		}
	}
	h.reviewSurplus(sp, consent && !sp.Syncing() && len(active) > 0 && !slices.Contains(active, h.self))
	if h.spaces[sp.ID()] == sp && now.Sub(sp.audited) >= h.cfg.AuditEvery {
		sp.audited = now
		h.audit(sp, active)
	}
}

// audit перевіряє активних хостів і ненадійних хостів пулу, які могли виправитися.
func (h *Host) audit(sp *held, active []net.NodeID) {
	for _, n := range hostsOf(sp.Graph().Pool()) {
		if n != h.self && (slices.Contains(active, n) || h.view.unreliable[hostSpace{n, sp.ID()}]) {
			h.auditor.start(n, sp.ID(), sp.Claimed(n))
		}
	}
}

func (h *Host) drop(sp *held, e Event) {
	h.obs(e)
	sp.Drop()
	h.com.Drop(sp.ID())
	delete(h.spaces, sp.ID())
}

// hostHandler реалізує sync.Handler. Окремий тип, щоб ці методи не потрапили до
// API хоста.
type hostHandler Host

func (hh *hostHandler) Admit(s *sync.Space, genesis *core.Op) net.Code {
	h := (*Host)(hh)
	// Genesis підписав сам власник (OP-3a).
	if !h.consents.Allows(s.ID(), genesis.Author(), h.env.Clock.Now()) {
		return net.CodeNoConsent
	}
	return ""
}

// Room перевіряє згоду й квоти (HOST-6, HOST-6a, HOST-6c).
func (hh *hostHandler) Room(s *sync.Space, from net.NodeID, op *core.Op, size int) net.Code {
	h := (*Host)(hh)
	if s.Graph() == nil {
		return "" // genesis щойно пройшов Admit, а його розмір обмежено форматом
	}
	m := s.Graph().Manifest()
	grant := h.consents.active(s.ID(), m.Owner, h.env.Clock.Now())
	if grant == nil {
		return net.CodeNoConsent
	}
	if over := m.MaxBytes != 0 && uint64(s.Bytes()+size) > m.MaxBytes ||
		op.Kind() == core.KindJoin && s.Graph().Joins(op.Author()) >= MaxJoins; over &&
		!slices.Contains(hostsOf(s.Graph().Pool()), from) {
		return net.CodeQuota
	}
	used := s.Bytes()
	if grant.Space == (core.ID{}) {
		used = 0
		for _, sp := range h.spaces { // квота спільна для всіх просторів власника
			if sp.Graph() != nil && sp.Graph().Manifest().Owner == m.Owner {
				used += sp.Bytes()
			}
		}
	}
	if uint64(used+size) > grant.Quota {
		h.consents.markFull(grant, s.ID())
		h.view.learn(h.self, h.state())
		return net.CodeQuota
	}
	return ""
}

func (hh *hostHandler) Accepted(s *sync.Space, op *core.Op, from net.NodeID) {
	h := (*Host)(hh)
	h.obs(Event{Kind: EventAccepted, Space: s.ID(), Op: op.ID(), Node: from})
	sp := h.spaces[s.ID()]
	g := s.Graph()
	pool := hostsOf(g.Pool())
	// Хост пулу вже переслав операцію іншим хостам сам (SYNC-3).
	var to []net.NodeID
	if !slices.Contains(pool, from) {
		to = h.view.active(g)
	}
	for n := range sp.subs {
		// Про втрату доступу людина має дізнатися: це останнє, що ми їй надсилаємо.
		about, ok := op.Subject()
		if !slices.Contains(pool, n) && (h.mayRead(sp, n) || ok && slices.Contains(sp.readers[n], about)) {
			to = append(to, n)
		}
	}
	msg := &net.Ops{Space: s.ID(), Ops: [][]byte{op.Encode()}}
	for _, n := range uniqueExcept(to, h.self) {
		if n != from {
			h.env.Send(n, msg)
		}
	}
}

func (hh *hostHandler) Rejected(s *sync.Space, id core.ID, from net.NodeID, err error) {
	h := (*Host)(hh)
	if sp := h.spaces[s.ID()]; sp != nil {
		delete(sp.waiters, id)
	}
	if !errors.Is(err, sync.ErrEvicted) {
		if _, known := h.score[from]; known || len(h.score) < maxScores {
			h.score[from]--
		}
		h.obs(Event{Kind: EventRejected, Space: s.ID(), Op: id, Node: from, Err: err})
	}
}

func (hh *hostHandler) Durable(s *sync.Space, id core.ID) {
	h := (*Host)(hh)
	sp := h.spaces[s.ID()]
	for _, n := range slices.SortedFunc(maps.Keys(sp.waiters[id]), compareNodes) {
		h.receipt(s.ID(), id, n)
	}
	delete(sp.waiters, id)
}
