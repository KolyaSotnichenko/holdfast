package sim

import (
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/net"
	"github.com/KolyaSotnichenko/holdfast/internal/replica"
	"github.com/KolyaSotnichenko/holdfast/internal/vault"
)

// Cluster це один простір із пулом хостів і клієнтом-власником.
type Cluster struct {
	*World
	Space core.ID
	Owner *Node
	Hosts []*Node
}

// Options описує кластер.
type Options struct {
	Hosts    int
	R, W     uint64
	MaxBytes uint64
	Private  bool
	// Terms змінює умови згоди i-го хоста.
	Terms func(i int, space core.ID, owner core.PublicKey) core.GrantTerms
}

// NewCluster створює хости, клієнта, простір і пул з усіх хостів.
func NewCluster(w *World, o Options) *Cluster {
	c := &Cluster{World: w, Owner: w.AddClient("owner")}
	for i := range o.Hosts {
		c.Hosts = append(c.Hosts, w.AddHost(fmt.Sprintf("host%d", i)))
	}
	genesis, err := c.Owner.Client().Create(core.Manifest{R: o.R, W: o.W, MaxBytes: o.MaxBytes, Private: o.Private, Nonce: [32]byte{1}})
	if err != nil {
		panic(err)
	}
	c.Space = genesis.ID()
	if o.Terms == nil {
		o.Terms = func(_ int, space core.ID, _ core.PublicKey) core.GrantTerms { return core.GrantTerms{Space: space} }
	}
	var grants []*core.Grant
	for i, h := range c.Hosts {
		grants = append(grants, w.Consent(h, o.Terms(i, c.Space, c.Owner.Author())))
	}
	if _, err := c.Owner.Client().SetHosts(c.Space, grants); err != nil {
		panic(err)
	}
	return c
}

// Write додає повідомлення від клієнта.
func (c *Cluster) Write(client *Node, payload []byte) core.ID {
	op, err := client.Client().Append(c.Space, core.KindData, payload)
	if err != nil {
		panic(err)
	}
	return op.ID()
}

// AllSaved каже, чи показав клієнт усі свої операції як збережені.
func (c *Cluster) AllSaved(client *Node) bool {
	_, unsaved := client.Client().Queued(c.Space)
	return unsaved == 0
}

// Ranked повертає хости за рангом.
func (c *Cluster) Ranked() []*Node {
	ids := make([]net.NodeID, len(c.Hosts))
	for i, h := range c.Hosts {
		ids[i] = h.ID
	}
	var out []*Node
	for _, id := range replica.Rank(c.Space, ids) {
		out = append(out, c.byID[id])
	}
	return out
}

// Holders повертає хости, на дисках яких є бодай щось із простору, за рангом.
func (c *Cluster) Holders() []*Node {
	return slices.DeleteFunc(c.Ranked(), func(n *Node) bool { return len(n.Disk.Ops(c.Space)) == 0 })
}

// randomNet обирає мережу для seed: від майже ідеальної до поганої.
func randomNet(w *World) {
	w.Net.Loss = w.rng.Float64() * 0.2
	w.Net.Duplicate = w.rng.Float64() * 0.1
	w.Net.Spike = w.rng.Float64() * 0.05
	w.Net.MaxLatency = w.between(20*time.Millisecond, 400*time.Millisecond)
}

// Messages це кількість повідомлень чату в приймальному тесті.
const Messages = 100

// AcceptanceResult це виміри одного приймального прогону.
type AcceptanceResult struct {
	Seed     uint64
	Repaired time.Duration // від втрати дисків до R повних копій
	Copies   []int         // кількість повних копій щохвилини, від втрати дисків
	Trace    string
	Err      error
}

// Acceptance це приймальний тест M1. П'ять хостів, R = 3, W = 2. Клієнт записує
// 100 повідомлень і чекає hosts(2) для всіх. Тієї ж миті, без паузи, два активні
// хости назавжди втрачають диски. Клієнт лишається на зв'язку.
func Acceptance(seed uint64) AcceptanceResult {
	w := NewWorld(seed)
	randomNet(w)
	c := NewCluster(w, Options{Hosts: 5, R: 3, W: 2})
	res := AcceptanceResult{Seed: seed}
	fail := func(format string, args ...any) AcceptanceResult {
		if res.Err = w.Check.Err(); res.Err == nil {
			res.Err = fmt.Errorf("seed %d, %s: "+format, append([]any{seed, w.Now()}, args...)...)
		}
		return res
	}

	var sent []core.ID
	for i := range Messages {
		w.At(time.Duration(i)*200*time.Millisecond, func() { sent = append(sent, c.Write(c.Owner, fmt.Appendf(nil, "message %d", i))) })
	}
	if !w.RunUntil(time.Hour, func() bool { return len(sent) == Messages && c.AllSaved(c.Owner) }) {
		return fail("not all messages were saved")
	}
	active := c.Ranked()[:3]
	w.rng.Shuffle(len(active), func(i, j int) { active[i], active[j] = active[j], active[i] })
	for _, h := range active[:2] {
		w.Wipe(h)
	}
	lostAt := w.Now()

	// Умова 2: через T_down плюс час копіювання повних копій знову 3.
	limit := w.Conf.Down + 5*time.Minute
	for m := time.Duration(0); m <= limit; m += time.Minute {
		if !w.RunUntil(lostAt+m-w.Now(), func() bool {
			if res.Repaired == 0 && w.Check.FullCopies(c.Space) >= 3 {
				res.Repaired = w.Now() - lostAt
			}
			return false
		}) && w.Check.Failed() {
			return fail("")
		}
		res.Copies = append(res.Copies, w.Check.FullCopies(c.Space))
	}
	if res.Copies[len(res.Copies)-1] < 3 {
		return fail("%d full copies after repair", res.Copies[len(res.Copies)-1])
	}

	// Умова 1: новий читач без кешу отримує всі повідомлення від хостів, що
	// лишилися. Автор вимкнений, щоб не допоміг.
	w.Crash(c.Owner)
	reader := w.AddClient("reader")
	var known []net.NodeID
	for _, h := range c.Hosts {
		known = append(known, h.ID)
	}
	reader.Client().Open(c.Space, known)
	read := func() int {
		g := reader.Client().Space(c.Space).Graph()
		if g == nil {
			return 0
		}
		n := 0
		for _, id := range sent {
			if g.Has(id) {
				n++
			}
		}
		return n
	}
	if !w.RunUntil(5*time.Minute, func() bool { return read() == Messages }) {
		return fail("reader got %d of %d messages", read(), Messages)
	}

	// Умова 3: порядок однаковий на всіх вузлах.
	want := messageOrder(reader.Client().Space(c.Space).Graph(), sent)
	if !slices.Equal(want, sent) {
		return fail("reader sees another order")
	}
	for _, h := range c.Hosts {
		if h.Host() == nil {
			continue
		}
		if sp := h.Host().Space(c.Space); sp != nil && !slices.Equal(messageOrder(sp.Graph(), sent), want) {
			return fail("%s has another order", h.Name)
		}
	}
	res.Trace = w.Trace()
	res.Err = w.Check.Err()
	return res
}

func messageOrder(g *core.Graph, only []core.ID) []core.ID {
	set := map[core.ID]bool{}
	for _, id := range only {
		set[id] = true
	}
	return slices.DeleteFunc(g.Order(), func(id core.ID) bool { return !set[id] })
}

// LossOptions описує дослід із одночасною втратою дисків.
type LossOptions struct {
	W         uint64
	Disks     int     // скільки активних хостів втрачає диски
	Loss      float64 // втрати мережі
	ThirdAway bool    // активний хост, який не втрачає диск, саме перезавантажується
	KeepOwner bool    // автор запису лишається на зв'язку
}

// LossResult це результат одного досліду.
type LossResult struct {
	Lost      bool            // збереженого запису більше немає на хостах
	Latencies []time.Duration // від створення запису до W квитанцій
	Err       error
}

// SimultaneousLoss записує 20 повідомлень. Щойно останнє показано як збережене,
// Disks активних хостів назавжди втрачають диски. Це найгірший випадок: першими
// гинуть ті, хто вже має останнє повідомлення. Те, що вже в дорозі, доходить.
func SimultaneousLoss(seed uint64, o LossOptions) LossResult {
	w := NewWorld(seed)
	w.Net.Loss, w.Net.Spike = o.Loss, 0.01
	c := NewCluster(w, Options{Hosts: 5, R: 3, W: o.W})
	var res LossResult
	active := c.Ranked()[:3]
	w.rng.Shuffle(len(active), func(i, j int) { active[i], active[j] = active[j], active[i] })
	save := func(limit time.Duration, done func() bool) bool {
		if !w.RunUntil(limit, done) {
			res.Err = fmt.Errorf("seed %d, %s: write was not saved: %w", seed, w.Now(), w.Check.Err())
			return false
		}
		return true
	}
	if !save(time.Hour, func() bool { return c.AllSaved(c.Owner) }) {
		return res
	}
	for i := range 20 {
		if i == 19 && o.ThirdAway {
			w.Run(time.Minute) // щоб хост устиг отримати попереднє
			away := active[2]
			w.Crash(away)
			w.At(4*time.Minute, func() { w.Start(away) })
		}
		start := w.Now()
		id := c.Write(c.Owner, make([]byte, 200))
		if !save(time.Hour, func() bool { _, ok := w.Check.SavedAt(c.Space, id); return ok }) {
			return res
		}
		res.Latencies = append(res.Latencies, w.Now()-start)
	}
	if !o.KeepOwner {
		w.Crash(c.Owner)
	}
	slices.SortStableFunc(active, func(a, b *Node) int { return len(b.Disk.Ops(c.Space)) - len(a.Disk.Ops(c.Space)) })
	for _, h := range active[:o.Disks] {
		w.Wipe(h)
	}
	w.Run(5 * time.Minute)
	res.Lost, res.Err = w.Check.Lost() > 0, w.Check.Err()
	return res
}

// ChaosResult це підсумок сценарію з випадковими збоями.
type ChaosResult struct {
	Saved, Lost int
	Trace       string
	Err         error
}

// Chaos дві години випадково ламає кластер, поки кілька клієнтів пишуть: аварії,
// втрати дисків, розділення мережі, зміни пулу й ролей, відмови хостів. Потім усе
// лагодить і перевіряє INV-7. Решту інваріантів Checker перевіряє на кожному
// кроці.
func Chaos(seed uint64) ChaosResult { return chaosIn(seed, false) }

// PrivateChaos це Chaos у приватному просторі, де ще й двоє адмінів час від часу забирають і
// повертають доступ. Наприкінці кожен учасник має прочитати все.
func PrivateChaos(seed uint64) ChaosResult { return chaosIn(seed, true) }

func chaosIn(seed uint64, private bool) ChaosResult {
	w := NewWorld(seed)
	randomNet(w)
	c := NewCluster(w, Options{Hosts: 5 + w.rng.IntN(4), R: 3, W: 2, Private: private})
	var res ChaosResult
	fail := func(format string, args ...any) ChaosResult {
		res.Err = w.Check.Err()
		if res.Err == nil {
			res.Err = fmt.Errorf("seed %d, %s: "+format, append([]any{seed, w.Now()}, args...)...)
		}
		return res
	}
	if !w.RunUntil(10*time.Minute, func() bool { return c.AllSaved(c.Owner) }) {
		return fail("space was not created")
	}
	writers := []*Node{c.Owner}
	for i := range 1 + w.rng.IntN(3) {
		n := w.AddClient(fmt.Sprintf("writer%d", i))
		writers = append(writers, n)
		if _, err := c.Owner.Client().Append(c.Space, core.KindACL, core.ACLChange{Key: n.Author(), Role: core.RoleWriter}.Encode()); err != nil {
			return fail("grant: %v", err)
		}
		n.Client().Open(c.Space, []net.NodeID{c.Hosts[0].ID, c.Hosts[1].ID, c.Hosts[2].ID, c.Hosts[3].ID, c.Hosts[4].ID})
	}
	var admin *Node
	if private {
		admin = w.AddClient("admin")
		if _, err := c.Owner.Client().Append(c.Space, core.KindACL, core.ACLChange{Key: admin.Author(), Role: core.RoleAdmin}.Encode()); err != nil {
			return fail("grant: %v", err)
		}
		admin.Client().Open(c.Space, []net.NodeID{c.Hosts[0].ID, c.Hosts[1].ID, c.Hosts[2].ID, c.Hosts[3].ID, c.Hosts[4].ID})
	}

	const chaos = 2 * time.Hour
	stop := w.Now() + chaos
	// every повторює дію з випадковими паузами, доки триває хаос.
	every := func(mean time.Duration, do func()) {
		var again func()
		again = func() {
			if w.Now() < stop {
				do()
				w.At(w.between(mean/10, 2*mean), again)
			}
		}
		w.At(w.between(0, mean), again)
	}
	pick := func(nodes []*Node) *Node { return nodes[w.rng.IntN(len(nodes))] }
	every(time.Minute, func() {
		n := pick(writers)
		if cl := n.Client(); cl != nil {
			// Помилка означає, що клієнт ще не знає простору або своєї ролі.
			cl.Append(c.Space, core.KindData, make([]byte, w.rng.IntN(2000)))
		}
	})
	restart := func(n *Node, after time.Duration) { w.At(after, func() { w.Start(n) }) }
	every(8*time.Minute, func() {
		n := pick(c.Hosts)
		w.Crash(n)
		restart(n, w.between(time.Second, 25*time.Minute))
	})
	every(20*time.Minute, func() {
		n := pick(writers)
		w.Crash(n)
		restart(n, w.between(time.Second, 10*time.Minute))
	})
	// Диски гинуть поодинці й рідше, ніж триває ремонт.
	every(40*time.Minute, func() {
		if w.rng.IntN(2) == 0 {
			n := pick(c.Hosts)
			w.Wipe(n)
			restart(n, w.between(time.Second, 40*time.Minute))
		}
	})
	every(15*time.Minute, func() {
		group := slices.Clone(w.nodes)
		w.rng.Shuffle(len(group), func(i, j int) { group[i], group[j] = group[j], group[i] })
		w.Partition(group[:1+w.rng.IntN(len(group)-1)]...)
		w.At(w.between(10*time.Second, 25*time.Minute), w.Heal)
	})
	every(25*time.Minute, func() { // новий пул: щонайменше три хости з наявних
		cl := c.Owner.Client()
		if cl == nil {
			return
		}
		hosts := slices.Clone(c.Hosts)
		w.rng.Shuffle(len(hosts), func(i, j int) { hosts[i], hosts[j] = hosts[j], hosts[i] })
		var grants []*core.Grant
		for _, h := range hosts[:3+w.rng.IntN(len(hosts)-2)] {
			grants = append(grants, w.Consent(h, core.GrantTerms{Space: c.Space}))
		}
		if _, err := cl.SetHosts(c.Space, grants); err != nil {
			w.Check.fail("HOST-3a", "%v", err)
		}
	})
	if private {
		every(15*time.Minute, func() {
			by, n := pick([]*Node{c.Owner, admin}), pick(writers[1:])
			if cl := by.Client(); cl != nil {
				change := core.ACLChange{Key: n.Author(), Revoke: w.rng.IntN(2) == 0}
				if !change.Revoke {
					change.Role = core.RoleWriter
				}
				cl.Append(c.Space, core.KindACL, change.Encode())
			}
		})
	}
	w.Run(chaos)

	w.Heal()
	for _, n := range w.nodes {
		w.Start(n)
	}
	if private {
		// Хто впав, не встигнувши нічого отримати, відкриває посилання ще раз.
		for _, n := range append(slices.Clone(writers[1:]), admin) {
			if n.Client().Space(c.Space) == nil {
				n.Client().Open(c.Space, []net.NodeID{c.Hosts[0].ID, c.Hosts[1].ID, c.Hosts[2].ID, c.Hosts[3].ID, c.Hosts[4].ID})
			}
		}
	}
	w.Net.Loss = min(w.Net.Loss, 0.05)
	w.Run(2*w.Conf.Down + w.Conf.Surplus + 30*time.Minute)
	res.Saved, res.Lost, res.Trace = w.Check.Saved(), w.Check.Lost(), w.Trace()
	if w.Check.Failed() {
		return fail("")
	}
	if n := w.Check.FullCopies(c.Space); n < 3 {
		return fail("INV-7: %d full copies after recovery", n)
	}
	for _, n := range writers {
		if !c.AllSaved(n) {
			return fail("%s still has unsaved writes", n.Name)
		}
	}
	if private {
		if err := c.privateErr(append(writers, admin)); err != nil {
			return fail("%v", err)
		}
	}
	return res
}

// WriteLatency пише раз на 5 секунд протягом 20 хвилин і повертає час від
// створення кожного запису до W квитанцій. Якщо задано outage, на п'ятій хвилині
// один активний хост на 5 хвилин вимикається, і повертаються лише записи, зроблені
// в ці 5 хвилин.
func WriteLatency(seed, writes uint64, outage bool) ([]time.Duration, error) {
	w := NewWorld(seed)
	w.Net.Loss, w.Net.Spike = 0.01, 0.01
	c := NewCluster(w, Options{Hosts: 5, R: 3, W: writes})
	if !w.RunUntil(10*time.Minute, func() bool { return c.AllSaved(c.Owner) }) {
		return nil, fmt.Errorf("seed %d: space was not created: %w", seed, w.Check.Err())
	}
	start := map[core.ID]time.Duration{}
	const from, length = 5 * time.Minute, 5 * time.Minute
	if outage {
		h := c.Ranked()[w.rng.IntN(3)]
		w.At(from, func() { w.Crash(h) })
		w.At(from+length, func() { w.Start(h) })
	}
	for t := time.Duration(0); t < 20*time.Minute; t += 5 * time.Second {
		w.At(t+time.Second, func() {
			id := c.Write(c.Owner, make([]byte, 200))
			if t >= from && t < from+length {
				start[id] = w.Now()
			}
		})
	}
	w.Run(25 * time.Minute)
	var out []time.Duration
	for id, at := range start {
		saved, ok := w.Check.SavedAt(c.Space, id)
		if !ok {
			return nil, fmt.Errorf("seed %d: write was not saved: %w", seed, w.Check.Err())
		}
		out = append(out, saved-at)
	}
	slices.Sort(out)
	return out, w.Check.Err()
}

// RepairCost добу перезавантажує хости (у середньому раз на 4 години кожен, на 3
// хвилини) і повертає, скільки разів за цю добу по мережі пройшов повний обсяг
// простору.
func RepairCost(seed uint64, down time.Duration) (float64, error) {
	w := NewWorld(seed)
	w.Conf.Down = down
	c := NewCluster(w, Options{Hosts: 6, R: 3, W: 2})
	for range 100 {
		c.Write(c.Owner, make([]byte, 10<<10))
	}
	if !w.RunUntil(10*time.Minute, func() bool { return c.AllSaved(c.Owner) }) {
		return 0, fmt.Errorf("seed %d: not saved: %w", seed, w.Check.Err())
	}
	w.Run(2 * time.Minute)
	size := 0
	for _, id := range c.Owner.Client().Space(c.Space).Graph().Since(0) {
		size += len(c.Owner.Client().Space(c.Space).Graph().Get(id).Encode())
	}
	before := w.Traffic["page"]
	exp := func(mean time.Duration) time.Duration { return time.Duration(w.rng.ExpFloat64() * float64(mean)) }
	for _, h := range c.Hosts {
		var again func()
		again = func() {
			w.Crash(h)
			w.At(exp(3*time.Minute), func() {
				w.Start(h)
				w.At(exp(4*time.Hour), again)
			})
		}
		w.At(exp(4*time.Hour), again)
	}
	w.Run(24 * time.Hour)
	return float64(w.Traffic["page"]-before) / float64(size), w.Check.Err()
}

// TrafficResult це байти за типом повідомлення.
type TrafficResult struct {
	Idle   map[string]int // за годину без записів, увесь кластер
	Writes map[string]int // за 100 записів по 1 КіБ, без простою
}

// MeasureTraffic вимірює трафік кластера з п'яти хостів і одного клієнта.
func MeasureTraffic(seed uint64) (TrafficResult, error) {
	w := NewWorld(seed)
	c := NewCluster(w, Options{Hosts: 5, R: 3, W: 2})
	w.Run(2 * time.Minute)
	take := func(run func()) map[string]int {
		before := maps.Clone(w.Traffic)
		run()
		out := map[string]int{}
		for k, v := range w.Traffic {
			out[k] = v - before[k]
		}
		return out
	}
	res := TrafficResult{Idle: take(func() { w.Run(time.Hour) })}
	res.Writes = take(func() {
		for range 100 {
			c.Write(c.Owner, make([]byte, 1<<10))
			w.Run(100 * time.Millisecond)
		}
		w.Run(2 * time.Second)
	})
	return res, w.Check.Err()
}

// privateErr перевіряє, що кожен учасник читає всі записи, а нові записи шифрує ключем, якого
// не має ніхто з відкликаних (PRIV-2, PRIV-3).
func (c *Cluster) privateErr(people []*Node) error {
	full := c.Owner.Client().Space(c.Space).Graph()
	probe, err := c.Owner.Client().Append(c.Space, core.KindData, []byte("probe"))
	if err != nil {
		return err
	}
	for _, n := range people {
		g := n.Client().Space(c.Space).Graph()
		member := full.Role(n.Author()) != core.RoleNone
		if member && g.Len() < full.Len()-1 {
			return fmt.Errorf("%s has %d operations of %d", n.Name, g.Len(), full.Len())
		}
		// Відкликаному даємо все, що є на хостах: шифр має встояти й тоді.
		v, err := vault.New(n.author, full, nil)
		if err != nil {
			return err
		}
		for _, id := range full.Since(0) {
			op := full.Get(id)
			if op.Kind() != core.KindData {
				continue
			}
			_, err := v.Open(op)
			if member && err != nil {
				return fmt.Errorf("%s cannot read %s: %v", n.Name, id, err)
			}
			if !member && err == nil && id == probe.ID() {
				return fmt.Errorf("%s is revoked but reads new records", n.Name)
			}
		}
	}
	return nil
}
