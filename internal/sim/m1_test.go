package sim

import (
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/net"
	"github.com/KolyaSotnichenko/holdfast/internal/replica"
	hsync "github.com/KolyaSotnichenko/holdfast/internal/sync"
)

// newTest створює кластер у надійній мережі й чекає, доки простір збережено.
func newTest(t *testing.T, o Options) *Cluster {
	t.Helper()
	if o.R == 0 {
		o.R, o.W = 3, 2
	}
	c := NewCluster(NewWorld(1), o)
	c.until(t, time.Minute, "space created", func() bool { return c.AllSaved(c.Owner) })
	t.Cleanup(func() {
		if err := c.Check.Err(); err != nil {
			t.Error(err)
		}
	})
	return c
}

func (c *Cluster) until(t *testing.T, limit time.Duration, what string, done func() bool) {
	t.Helper()
	if !c.RunUntil(limit, done) {
		t.Fatalf("%s: not within %s (%v)", what, limit, c.Check.Err())
	}
}

func (c *Cluster) writeAndSave(t *testing.T, n int) (ids []core.ID) {
	t.Helper()
	for i := range n {
		ids = append(ids, c.Write(c.Owner, fmt.Appendf(nil, "message %d", i)))
	}
	c.until(t, time.Minute, "messages saved", func() bool { return c.AllSaved(c.Owner) })
	return ids
}

func (c *Cluster) wantHolders(t *testing.T, want ...*Node) {
	t.Helper()
	got := c.Holders()
	if !slices.Equal(got, want) {
		names := func(ns []*Node) (out []string) {
			for _, n := range ns {
				out = append(out, n.Name)
			}
			return out
		}
		t.Errorf("holders are %v, want %v", names(got), names(want))
	}
}

// T-REP-1 (REP-4, INV-2): аварія між записом і fsync. Квитанції немає, а якщо вона
// є, операція переживає перезапуск. Те й те перевіряє Checker для кожної квитанції.
func TestREP1NoReceiptBeforeFsync(t *testing.T) {
	c := newTest(t, Options{Hosts: 3})
	c.Disk = DiskConfig{MinSync: 5 * time.Second, MaxSync: 5 * time.Second}
	id := c.Write(c.Owner, []byte("x"))
	host := c.Hosts[0]
	c.until(t, 8*time.Second, "operation reached the host", func() bool { return host.Host().Space(c.Space).Graph().Has(id) })
	if host.Disk.Has(c.Space, id) || host.receipts[ref{c.Space, id}] {
		t.Fatal("receipt or durable write before fsync")
	}
	c.Crash(host)
	c.Run(time.Second)
	c.Start(host)
	c.until(t, 2*time.Minute, "message saved", func() bool { return c.AllSaved(c.Owner) })
}

// T-REP-2 (REP-1).
func TestREP2SameViewSameActiveSet(t *testing.T) {
	c := newTest(t, Options{Hosts: 8})
	c.Run(2 * time.Minute)
	want := c.Ranked()[:3]
	c.wantHolders(t, want...)
	ownerView, _ := c.Owner.Client().Status(c.Space)
	for _, h := range want {
		st, ok := h.Host().Status(c.Space)
		if !ok || !slices.Equal(st.Active, ownerView.Active) || st.Active[0] != want[0].ID {
			t.Errorf("%s sees active set %v, the client sees %v", h.Name, st.Active, ownerView.Active)
		}
	}
}

// T-REP-3 (REP-3, INV-7).
func TestREP3NextHostTakesOver(t *testing.T) {
	c := newTest(t, Options{Hosts: 5})
	c.writeAndSave(t, 20)
	rank := c.Ranked()
	c.Wipe(rank[0])
	c.Run(c.Conf.Down - 30*time.Second)
	if len(rank[3].Disk.Ops(c.Space)) != 0 {
		t.Error("the copy started before T_down")
	}
	c.Run(time.Minute)
	c.wantHolders(t, rank[1], rank[2], rank[3])
	if n := c.Check.FullCopies(c.Space); n != 3 {
		t.Errorf("%d full copies, want 3", n)
	}
}

// T-REP-4 (REP-2).
func TestREP4ShortOutageCopiesNothing(t *testing.T) {
	c := newTest(t, Options{Hosts: 5})
	c.writeAndSave(t, 5)
	rank := c.Ranked()
	c.Crash(rank[1])
	c.Run(c.Conf.Down - time.Minute)
	missed := c.writeAndSave(t, 5)
	c.Start(rank[1])
	c.Run(3 * time.Minute)
	c.wantHolders(t, rank[:3]...)
	for _, id := range missed {
		if !rank[1].Disk.Has(c.Space, id) {
			t.Error("the host did not catch up after the outage")
		}
	}
}

// T-REP-5 (REP-5, INV-6): резервний хост віддає місце, лише коли старий хост
// наздогнав усе. Момент видалення перевіряє Checker.
func TestREP5SurplusHostWaits(t *testing.T) {
	c := newTest(t, Options{Hosts: 5})
	c.writeAndSave(t, 5)
	rank := c.Ranked()
	c.Crash(rank[0])
	c.Run(c.Conf.Down + time.Minute)
	c.wantHolders(t, rank[:4]...) // диск rank[0] цілий, хоч сам хост вимкнено
	c.writeAndSave(t, 5)
	c.Start(rank[0])
	c.Run(c.Conf.Surplus - time.Minute)
	c.wantHolders(t, rank[:4]...)
	c.Run(5 * time.Minute)
	c.wantHolders(t, rank[:3]...)
}

// T-REP-6 (REP-6).
func TestREP6ClientRetries(t *testing.T) {
	c := newTest(t, Options{Hosts: 5})
	c.Run(time.Minute)
	c.Partition(c.Owner)
	id := c.Write(c.Owner, []byte("offline"))
	c.Run(2 * time.Minute)
	if c.AllSaved(c.Owner) || c.Check.Copies(c.Space, id) != 0 {
		t.Fatal("saved without a network")
	}
	c.Heal()
	c.until(t, 2*time.Minute, "message saved", func() bool { return c.AllSaved(c.Owner) })
	c.until(t, 2*time.Minute, "queue empty", func() bool { n, _ := c.Owner.Client().Queued(c.Space); return n == 0 })
	if n := c.Check.Copies(c.Space, id); n != 3 {
		t.Errorf("%d copies when the queue is empty, want 3", n)
	}
}

// T-REP-7 (REP-9).
func TestREP7Degraded(t *testing.T) {
	c := newTest(t, Options{Hosts: 4})
	rank := c.Ranked()
	degraded := func(n *Node) bool {
		if n == c.Owner {
			st, _ := n.Client().Status(c.Space)
			return st.Degraded
		}
		st, _ := n.Host().Status(c.Space)
		return st.Degraded
	}
	c.Crash(rank[0])
	c.Run(c.Conf.Down + time.Minute)
	if degraded(c.Owner) || degraded(rank[1]) {
		t.Error("degraded with three live hosts")
	}
	c.Crash(rank[3])
	c.Run(c.Conf.Down + time.Minute)
	if !degraded(c.Owner) || !degraded(rank[1]) {
		t.Error("not degraded with two live hosts")
	}
	c.writeAndSave(t, 1) // двох ще досить для W
	c.Start(rank[0])
	c.Run(time.Minute)
	if degraded(c.Owner) || degraded(rank[1]) {
		t.Error("still degraded after the host returned")
	}
}

// T-REP-8 (REP-5a), R = 1. Хост A вичерпав квоту й хоче віддати копію B, а B про це не
// знає й хоче віддати копію A, бо той вищий за рангом. Обидва перевіряють одне
// одного одночасно, обидва мають усі операції. Врятувати останню копію може лише
// обіцянка.
func TestREP8MutualSurplusKeepsACopy(t *testing.T) {
	c := newTest(t, Options{Hosts: 2, R: 1, W: 1, Terms: func(_ int, _ core.ID, owner core.PublicKey) core.GrantTerms {
		return core.GrantTerms{Owner: owner, Quota: 10_000}
	}})
	c.writeAndSave(t, 3)
	a, b := c.Ranked()[0], c.Ranked()[1]
	pool := func(hosts ...*Node) {
		var grants []*core.Grant
		for _, h := range hosts {
			grants = append(grants, c.Check.consents[h][0].grant)
		}
		if _, err := c.Owner.Client().SetHosts(c.Space, grants); err != nil {
			t.Fatal(err)
		}
	}
	pool(b)
	c.Run(90 * time.Second)
	c.wantHolders(t, a, b)
	c.Filter = func(from, to *Node, m net.Message) net.Message {
		if from == a && to == b {
			switch m.(type) {
			case *net.Ping:
				return &net.Ping{}
			case *net.Pong:
				return &net.Pong{}
			}
		}
		return m
	}
	// Тепер активний A, а зайвий B. Завеликий запис бачить лише A, після чого клієнт
	// зникає, тож зайвими обидва стають майже водночас.
	pool(a, b)
	big := c.Write(c.Owner, make([]byte, 12_000))
	c.until(t, time.Minute, "quota refusal", func() bool {
		_, code := c.Owner.Client().Status(c.Space)
		return code == net.CodeQuota
	})
	c.Crash(c.Owner)
	if c.Check.Copies(c.Space, big) != 0 {
		t.Fatal("the oversized write was stored")
	}
	// Відповідь іде довше за крок heartbeat, тож перевірки перетнуться.
	c.Net.MinLatency, c.Net.MaxLatency = 8*time.Second, 8*time.Second
	for range 120 {
		c.Run(time.Minute)
		if len(c.Holders()) == 0 {
			t.Fatal("both hosts dropped the space")
		}
	}
	// Щойно B дізнається правду, зайвою лишається тільки копія A.
	c.Filter, c.Net.MinLatency, c.Net.MaxLatency = nil, 10*time.Millisecond, 100*time.Millisecond
	c.Run(30 * time.Minute)
	c.wantHolders(t, b)
}

// Повільна мережа не робить чесний хост ненадійним (REP-8a): відповідь, яка йде довше
// за крок heartbeat, теж рахується.
func TestSlowHostPassesAudit(t *testing.T) {
	c := newTest(t, Options{Hosts: 5})
	c.writeAndSave(t, 5)
	c.Net.MinLatency, c.Net.MaxLatency = 7*time.Second, 9*time.Second
	c.Run(3 * time.Hour)
	for _, h := range c.Hosts {
		if c.Owner.Client().Unreliable(c.Space, h.ID) {
			t.Errorf("%s is marked unreliable", h.Name)
		}
	}
	c.wantHolders(t, c.Ranked()[:3]...)
}

// T-REP-9 (REP-5a): хост повертається з порожнім диском і тим самим ключем.
func TestREP9EmptyHostReturns(t *testing.T) {
	c := newTest(t, Options{Hosts: 4})
	c.writeAndSave(t, 10)
	rank := c.Ranked()
	c.Wipe(rank[0])
	c.Run(c.Conf.Down + time.Minute)
	c.wantHolders(t, rank[1:4]...)
	c.Start(rank[0])
	c.Run(c.Conf.Surplus + 10*time.Minute)
	c.wantHolders(t, rank[:3]...)
	if n := c.Check.FullCopies(c.Space); n != 3 {
		t.Errorf("%d full copies, want 3", n)
	}
}

// T-REP-10 (REP-6): черга клієнта переживає його аварію.
func TestREP10ClientQueueSurvivesCrash(t *testing.T) {
	c := newTest(t, Options{Hosts: 3})
	c.Run(time.Minute)
	c.Partition(c.Owner)
	id := c.Write(c.Owner, []byte("x"))
	c.Run(time.Second) // fsync на пристрої пройшов
	c.Crash(c.Owner)
	c.Heal()
	c.Run(time.Minute)
	if c.Check.Copies(c.Space, id) != 0 {
		t.Fatal("the operation left a disconnected client")
	}
	c.Start(c.Owner)
	c.until(t, time.Minute, "message saved", func() bool { _, ok := c.Check.SavedAt(c.Space, id); return ok })
	if n, _ := c.Owner.Client().Queued(c.Space); n > 1 {
		t.Errorf("%d operations queued: finished ones came back", n)
	}
}

// T-REP-11 (REP-3b).
func TestREP11TwoSilentHostsDoNotBlockWrites(t *testing.T) {
	c := newTest(t, Options{Hosts: 5})
	c.writeAndSave(t, 5)
	rank := c.Ranked()
	c.Run(time.Minute)
	c.Crash(rank[0])
	c.Crash(rank[2])
	id := c.Write(c.Owner, []byte("x"))
	c.until(t, 2*time.Minute, "message saved", func() bool { return c.AllSaved(c.Owner) })
	if !rank[1].Disk.Has(c.Space, id) || !rank[3].Disk.Has(c.Space, id) {
		t.Error("the write is not on the remaining active host and the next one")
	}
	if len(rank[4].Disk.Ops(c.Space)) != 0 {
		t.Error("more spare hosts than W needs")
	}
}

// T-HOST-1 (HOST-1, INV-5).
func TestHOST1NoConsentNoStorage(t *testing.T) {
	c := newTest(t, Options{Hosts: 3})
	c.writeAndSave(t, 3)
	stranger := c.AddHost("stranger")
	c.Consent(stranger, core.GrantTerms{Space: core.ID{9}})
	c.Consent(stranger, core.GrantTerms{Owner: core.PublicKey{9}})
	g := c.Owner.Client().Space(c.Space).Graph()
	page, _ := g.Page(nil, 1<<20)
	ops := &net.Ops{Space: c.Space, Receipts: true}
	for _, op := range page {
		ops.Ops = append(ops.Ops, op.Encode())
	}
	// І запис клієнта, і запрошення від хоста.
	stranger.Host().Handle(c.Owner.ID, net.Encode(ops))
	stranger.Host().Handle(c.Hosts[0].ID, net.Encode(&net.Heads{Space: c.Space, Heads: g.Heads(), Invite: true}))
	c.Run(5 * time.Minute)
	if len(stranger.Disk.Ops(c.Space)) != 0 || stranger.Host().Space(c.Space) != nil {
		t.Error("the host keeps a space nobody agreed to")
	}
}

// T-HOST-4 (HOST-4, HOST-4a), і те саме для кінця терміну згоди (HOST-2a).
func TestHOST4LeaveAndExpiry(t *testing.T) {
	for _, expires := range []bool{false, true} {
		t.Run(fmt.Sprintf("expires=%v", expires), func(t *testing.T) {
			end := epoch.Add(30 * time.Minute)
			w := NewWorld(1)
			var victim *Node
			c := NewCluster(w, Options{Hosts: 5, R: 3, W: 2})
			victim = c.Ranked()[0]
			grants := map[*Node]*core.Grant{}
			var list []*core.Grant
			for _, h := range c.Hosts {
				terms := core.GrantTerms{Space: c.Space}
				if h == victim {
					w.Check.consents[h] = nil // стару безстрокову згоду замінено
					*h.Consents = *replica.NewConsents()
					if expires {
						terms.Expires = uint64(end.Unix())
					}
				}
				grants[h] = w.Consent(h, terms)
				list = append(list, grants[h])
			}
			if _, err := c.Owner.Client().SetHosts(c.Space, list); err != nil {
				t.Fatal(err)
			}
			w.Run(end.Sub(w.now))
			if !expires {
				w.Leave(victim, grants[victim])
			}
			w.Run(time.Minute)
			rank := c.Ranked()
			c.wantHolders(t, rank[:4]...) // замінник уже має копію, а T_down не минув
			if n := w.Check.FullCopies(c.Space); n != 4 {
				t.Errorf("%d full copies, want 4", n)
			}
			w.Run(23 * time.Hour)
			c.wantHolders(t, rank[:4]...)
			w.Run(time.Hour)
			c.wantHolders(t, rank[1:4]...)
			if err := w.Check.Err(); err != nil {
				t.Error(err)
			}
		})
	}
}

// T-HOST-5 (HOST-6): max_bytes діє для всіх хостів, заміна не допомагає.
func TestHOST5SpaceQuota(t *testing.T) {
	c := newTest(t, Options{Hosts: 5, MaxBytes: 10_000})
	c.writeAndSave(t, 1)
	id := c.Write(c.Owner, make([]byte, 9_000))
	c.Run(3 * time.Minute)
	if _, saved := c.Check.SavedAt(c.Space, id); saved || c.Check.Copies(c.Space, id) != 0 {
		t.Error("the write exceeded the quota")
	}
	if _, code := c.Owner.Client().Status(c.Space); code != net.CodeQuota {
		t.Errorf("the client sees %q, want QUOTA", code)
	}
	c.wantHolders(t, c.Ranked()[:3]...)
}

// T-HOST-6 (HOST-5).
func TestHOST6BlockedSpace(t *testing.T) {
	for _, byOwner := range []bool{false, true} { // згода на простір і на власника
		c := newTest(t, Options{Hosts: 5, Terms: func(_ int, space core.ID, owner core.PublicKey) core.GrantTerms {
			if byOwner {
				return core.GrantTerms{Owner: owner}
			}
			return core.GrantTerms{Space: space}
		}})
		c.writeAndSave(t, 3)
		c.Run(time.Minute)
		rank := c.Ranked()
		c.Block(rank[0], c.Space)
		c.Run(time.Minute)
		c.wantHolders(t, rank[1:4]...)
		c.Run(time.Hour)
		c.wantHolders(t, rank[1:4]...)
	}
}

// T-HOST-7 (HOST-6a).
func TestHOST7FullHostIsReplaced(t *testing.T) {
	c := newTest(t, Options{Hosts: 5, Terms: func(_ int, _ core.ID, owner core.PublicKey) core.GrantTerms {
		return core.GrantTerms{Owner: owner, Quota: 20_000}
	}})
	rank := c.Ranked()
	// Найвищий за рангом хост має набагато меншу квоту: частину вже зайняв інший
	// простір того самого власника.
	g, err := c.Owner.Client().Create(core.Manifest{R: 1, W: 1, Nonce: [32]byte{2}})
	if err != nil {
		t.Fatal(err)
	}
	other := g.ID()
	grant := c.Consent(rank[0], core.GrantTerms{Owner: c.Owner.Author(), Quota: 20_000})
	if _, err := c.Owner.Client().SetHosts(other, []*core.Grant{grant}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Owner.Client().Append(other, core.KindData, make([]byte, 15_000)); err != nil {
		t.Fatal(err)
	}
	c.Run(time.Minute)
	c.Write(c.Owner, make([]byte, 6_000))
	c.Run(2 * time.Minute)
	if n := c.Check.FullCopies(c.Space); n != 3 {
		t.Errorf("%d full copies, want 3", n)
	}
	if len(rank[3].Disk.Ops(c.Space)) == 0 {
		t.Error("the full host was not replaced")
	}
	c.Run(time.Hour)
	if len(rank[0].Disk.Ops(c.Space)) != 0 {
		t.Error("the full host keeps a stale copy")
	}
}

// natCluster відтворює пробу через інтернет: один із двох хостів загинув, а новий
// стоїть за NAT і не бачить того, хто тримає копію. Клієнт бачить обох.
func natCluster(t *testing.T) (c *Cluster, alive, fresh *Node, ids []core.ID) {
	c = newTest(t, Options{Hosts: 2, R: 2, W: 2})
	ids = c.writeAndSave(t, 50)
	c.Run(2 * time.Minute) // клієнт і хости звірили голови
	alive, fresh = c.Hosts[0], c.AddHost("fresh")
	c.Cut(alive, fresh)
	c.Cut(fresh, alive)
	c.Wipe(c.Hosts[1])
	c.Crash(c.Hosts[1])
	c.Hosts = []*Node{alive, fresh}
	var grants []*core.Grant
	for _, h := range c.Hosts {
		grants = append(grants, c.Consent(h, core.GrantTerms{Space: c.Space}))
	}
	if _, err := c.Owner.Client().SetHosts(c.Space, grants); err != nil {
		t.Fatal(err)
	}
	return c, alive, fresh, ids
}

// T-REP-13 (REP-3c).
func TestREP13ClientBringsTheCopy(t *testing.T) {
	c, _, fresh, ids := natCluster(t)
	c.until(t, 2*time.Minute, "fresh host has every message", func() bool {
		return !slices.ContainsFunc(ids, func(id core.ID) bool { return !fresh.Disk.Has(c.Space, id) })
	})
	// Квитанцію хост дає одразу після копії, а не після паузи перед повтором.
	c.until(t, 2*time.Second, "new pool saved", func() bool { return c.AllSaved(c.Owner) })
}

// T-REP-14 (REP-9a): хостів у пулі знову досить, але копія ще одна.
func TestREP14LiveHostIsNotACopy(t *testing.T) {
	c, alive, fresh, _ := natCluster(t)
	client := func() replica.SpaceStatus { st, _ := c.Owner.Client().Status(c.Space); return st }
	if st := client(); st.Degraded || st.Copies != 1 || st.Want != 2 {
		t.Errorf("right after adding the host: %+v, want one copy of two", st)
	}
	c.until(t, 2*time.Minute, "client counts the new copy", func() bool { return client().Copies == 2 })
	if n := c.Check.FullCopies(c.Space); n != 2 {
		t.Errorf("client counts two copies, but there are %d", n)
	}
	// Хост, який не бачить іншого, не має права казати, що копій дві.
	c.Run(5 * time.Minute)
	if st, _ := alive.Host().Status(c.Space); st.Copies != 1 {
		t.Errorf("isolated host counts %d copies", st.Copies)
	}
	c.Heal()
	c.Run(3 * time.Minute)
	for _, h := range []*Node{alive, fresh} {
		if st, _ := h.Host().Status(c.Space); st.Copies != 2 {
			t.Errorf("%s counts %d copies after the network healed", h.Name, st.Copies)
		}
	}
	// Живий хост зі стертим диском перестає рахуватися, доки не відновить копію.
	// Другого хоста відрізаємо, щоб він не відновив її раніше, ніж це видно клієнту.
	c.Cut(alive, fresh)
	c.Cut(fresh, alive)
	c.Wipe(fresh)
	c.Start(fresh)
	c.until(t, 2*time.Minute, "client notices the empty disk", func() bool { return client().Copies == 1 })
	c.until(t, 2*time.Minute, "client counts the restored copy", func() bool { return client().Copies == 2 })
}

// T-REP-15 (REP-9a): копію хоста, який замовк, не рахуємо, не чекаючи T_down.
func TestREP15SilentHostIsNotACopy(t *testing.T) {
	c := newTest(t, Options{Hosts: 3})
	c.writeAndSave(t, 10)
	c.Run(2 * time.Minute)
	rank := c.Ranked()
	copies := func() [2]int {
		mine, _ := c.Owner.Client().Status(c.Space)
		theirs, _ := rank[0].Host().Status(c.Space)
		return [2]int{mine.Copies, theirs.Copies}
	}
	if got := copies(); got != [2]int{3, 3} {
		t.Fatalf("copies %v before the failure, want 3", got)
	}
	c.Crash(rank[1])
	c.Run(c.Conf.Suspect + time.Second)
	if got := copies(); got != [2]int{2, 2} {
		t.Errorf("copies %v with a silent host, want 2", got)
	}
	c.Start(rank[1])
	c.Run(time.Minute)
	if got := copies(); got != [2]int{3, 3} {
		t.Errorf("copies %v after the host returned, want 3", got)
	}
}

// Те саме, що T-REP-13, коли клієнт не має чого надсилати: наступний за рангом стає активним сам.
func TestREP13IdleClientBringsTheCopy(t *testing.T) {
	c := newTest(t, Options{Hosts: 3, R: 2, W: 2})
	ids := c.writeAndSave(t, 10)
	rank := c.Ranked()
	c.Cut(rank[0], rank[2])
	c.Cut(rank[2], rank[0])
	c.Crash(rank[1])
	c.until(t, 5*time.Minute, "the spare host has every message", func() bool {
		return !slices.ContainsFunc(ids, func(id core.ID) bool { return !rank[2].Disk.Has(c.Space, id) })
	})
}

// Зміна пулу на зовсім інші хости переносить дані (REP-3a, REP-5a).
func TestPoolCanMoveToNewHosts(t *testing.T) {
	c := newTest(t, Options{Hosts: 3})
	ids := c.writeAndSave(t, 10)
	old := c.Hosts
	c.Hosts = nil
	var grants []*core.Grant
	for i := range 3 {
		h := c.AddHost(fmt.Sprintf("new%d", i))
		c.Hosts = append(c.Hosts, h)
		grants = append(grants, c.Consent(h, core.GrantTerms{Space: c.Space}))
	}
	if _, err := c.Owner.Client().SetHosts(c.Space, grants); err != nil {
		t.Fatal(err)
	}
	c.Run(3 * time.Minute)
	if n := c.Check.FullCopies(c.Space); n != 6 {
		t.Errorf("%d full copies after the move, want 6", n)
	}
	c.Run(30 * time.Minute)
	for _, h := range old {
		if len(h.Disk.Ops(c.Space)) != 0 {
			t.Errorf("%s still keeps the space", h.Name)
		}
	}
	for _, id := range ids {
		if n := c.Check.Copies(c.Space, id); n != 3 {
			t.Errorf("%d copies, want 3", n)
		}
	}
	c.writeAndSave(t, 3)
}

// T-SYNC-1 (SYNC-1): під час розділення обидві сторони пишуть своє.
func TestSYNC1DivergedNodesConverge(t *testing.T) {
	c := newTest(t, Options{Hosts: 4, R: 4, W: 2})
	friend := c.AddClient("friend")
	if _, err := c.Owner.Client().Append(c.Space, core.KindACL, core.ACLChange{Key: friend.Author(), Role: core.RoleWriter}.Encode()); err != nil {
		t.Fatal(err)
	}
	c.until(t, time.Minute, "role saved", func() bool { return c.AllSaved(c.Owner) })
	friend.Client().Open(c.Space, []net.NodeID{c.Hosts[0].ID, c.Hosts[1].ID})
	c.until(t, time.Minute, "friend joined", func() bool {
		g := friend.Client().Space(c.Space).Graph()
		return g != nil && g.Role(friend.Author()) == core.RoleWriter
	})
	c.Partition(friend, c.Hosts[0], c.Hosts[1])
	for i := range 30 {
		c.Write(c.Owner, fmt.Appendf(nil, "a%d", i))
		c.Write(friend, fmt.Appendf(nil, "b%d", i))
	}
	c.Run(2 * time.Minute)
	if !c.AllSaved(c.Owner) || !c.AllSaved(friend) {
		t.Fatal("a side with W hosts could not save")
	}
	c.Heal()
	c.Run(3 * time.Minute)
	want := c.Owner.Client().Space(c.Space).Graph().Order()
	if len(want) != 63 {
		t.Errorf("%d operations, want 63", len(want))
	}
	for _, h := range c.Hosts {
		if !slices.Equal(h.Host().Space(c.Space).Graph().Order(), want) {
			t.Errorf("%s did not converge", h.Name)
		}
	}
}

// Довга історія передається сторінками.
func TestLargeSpaceIsCopied(t *testing.T) {
	c := newTest(t, Options{Hosts: 4})
	for range 40 {
		c.Write(c.Owner, make([]byte, 200<<10))
	}
	c.until(t, 5*time.Minute, "messages saved", func() bool { return c.AllSaved(c.Owner) })
	c.Wipe(c.Ranked()[0])
	c.Run(c.Conf.Down + 2*time.Minute)
	if n := c.Check.FullCopies(c.Space); n != 3 {
		t.Errorf("%d full copies, want 3", n)
	}
}

// T-SYNC-2 (SYNC-2).
func TestSYNC2InvalidOperationIsNotStored(t *testing.T) {
	c := newTest(t, Options{Hosts: 3})
	id := c.writeAndSave(t, 1)[0]
	host := c.Hosts[0]
	sign := func(n *Node, parents ...core.ID) *core.Op {
		op, err := core.Sign(n.Key, core.Body{Space: c.Space, Parents: parents, Kind: core.KindData, Payload: []byte("spam")})
		if err != nil {
			t.Fatal(err)
		}
		return op
	}
	forbidden := sign(c.Hosts[1], id) // ключ хоста не має права писати
	child := sign(c.Hosts[1], forbidden.ID())
	tampered := forbidden.Encode()
	tampered[len(tampered)-1] ^= 1
	host.Host().Handle(c.Hosts[1].ID, net.Encode(&net.Ops{Space: c.Space, Ops: [][]byte{child.Encode(), forbidden.Encode(), tampered, {1, 2, 3}}}))
	c.Run(time.Minute)
	for _, bad := range []core.ID{forbidden.ID(), child.ID(), core.IDOf(tampered)} {
		if host.Disk.Has(c.Space, bad) || c.Check.Copies(c.Space, bad) != 0 {
			t.Errorf("invalid operation %s was stored", bad)
		}
	}
	if host.Host().Score(c.Hosts[1].ID) >= 0 {
		t.Error("the source of invalid operations keeps its score")
	}
}

// T-AUD-1 (REP-8): диск тихо загубив операцію.
func TestAUD1LostOperationFailsAudit(t *testing.T) {
	c := newTest(t, Options{Hosts: 5})
	id := c.writeAndSave(t, 5)[2]
	c.Run(time.Minute)
	rank := c.Ranked()
	rank[0].Disk.Forget(c.World, rank[0], c.Space, id)
	c.Owner.Client().Audit(c.Space, rank[0].ID)
	c.Owner.Client().Audit(c.Space, rank[1].ID)
	c.until(t, 2*time.Minute, "audit failed", func() bool { return c.Owner.Client().Unreliable(c.Space, rank[0].ID) })
	if c.Owner.Client().Unreliable(c.Space, rank[1].ID) {
		t.Error("an honest host failed the audit")
	}
	// Хости проводять такі самі аудити й залучають наступного за рангом.
	c.Run(c.Conf.AuditEvery + 10*time.Minute)
	if n := c.Check.Copies(c.Space, id); n != 3 {
		t.Errorf("%d copies of the lost operation, want 3", n)
	}
}

// liar підписує квитанції на все, запам'ятовує голови й нічого не зберігає.
type liar struct {
	key   *Node
	env   hsync.Env
	heads map[core.ID][]core.ID
}

func (*liar) Start() {}

func (l *liar) Handle(from net.NodeID, raw []byte) {
	m, _ := net.Decode(raw)
	switch m := m.(type) {
	case *net.Ping:
		l.env.Send(from, &net.Pong{})
	case *net.Heads:
		if len(m.Heads) > 0 {
			l.heads[m.Space] = m.Heads
		}
		if !m.Reply {
			l.env.Send(from, &net.Heads{Space: m.Space, Heads: l.heads[m.Space], Reply: true})
		}
	case *net.Ops:
		for _, op := range m.Ops {
			if m.Receipts {
				l.env.Send(from, &net.Receipt{Raw: core.SignReceipt(l.key.Key, m.Space, core.IDOf(op)).Encode()})
			}
		}
	case *net.Challenge:
		l.env.Send(from, &net.Proof{Space: m.Space, Nonce: m.Nonce, Digests: make([]core.ID, len(m.IDs)), Promise: true})
	}
}

// T-AUD-2 (REP-8a).
func TestAUD2LiarLosesItsPlace(t *testing.T) {
	c := newTest(t, Options{Hosts: 4})
	// Замінюємо найвищий за рангом хост зловмисником із тим самим ключем.
	bad := c.Ranked()[0]
	c.Wipe(bad)
	bad.custom = func(e hsync.Env) Process { return &liar{bad, e, map[core.ID][]core.ID{}} }
	c.Start(bad)
	ids := c.writeAndSave(t, 5)
	c.Run(c.Conf.AuditEvery + 5*time.Minute)
	for _, id := range ids {
		if n := c.Check.Copies(c.Space, id); n != 3 {
			t.Errorf("%d honest copies, want 3", n)
		}
	}
	if !c.Owner.Client().Unreliable(c.Space, bad.ID) {
		t.Error("the client still trusts the liar")
	}
}

// Після помилки fsync стан диска невідомий: хост мовчить і не бреше.
func TestDiskFailureStopsTheHost(t *testing.T) {
	c := newTest(t, Options{Hosts: 5})
	rank := c.Ranked()
	rank[0].Disk.Break()
	id := c.writeAndSave(t, 1)[0]
	c.Run(c.Conf.Down + 5*time.Minute)
	if rank[0].Disk.Has(c.Space, id) {
		t.Fatal("a broken disk accepted a write")
	}
	if n := c.Check.Copies(c.Space, id); n != 3 {
		t.Errorf("%d copies, want 3", n)
	}
}

// Падіння трьох хостів одночасно при W = 2 втрачає дані. Два диски теж можуть,
// якщо третій активний хост саме тоді не відповідав, а автор зник (REP-6c).
func TestLossBeyondTheGuarantee(t *testing.T) {
	for _, tc := range []struct {
		o    LossOptions
		lost bool
	}{
		{LossOptions{W: 2, Disks: 1, ThirdAway: true}, false},
		{LossOptions{W: 2, Disks: 2, ThirdAway: true}, true},
		{LossOptions{W: 2, Disks: 2, ThirdAway: true, KeepOwner: true}, false},
		{LossOptions{W: 3, Disks: 2, ThirdAway: true}, false},
		{LossOptions{W: 2, Disks: 3}, true},
	} {
		for seed := range uint64(5) {
			r := SimultaneousLoss(seed, tc.o)
			if r.Err != nil {
				t.Fatal(r.Err)
			}
			if r.Lost != tc.lost {
				t.Errorf("%+v, seed %d: lost = %v", tc.o, seed, r.Lost)
			}
		}
	}
}

// T-LC-4 (LC-3b): поки клієнт був вимкнений, пул повністю змінився, а старі хости
// зникли. Клієнт дізнається про новий пул від хоста-підказки, навіть якщо той
// відповів не одразу.
func TestLC4StaleClientUsesHints(t *testing.T) {
	c := newTest(t, Options{Hosts: 3})
	reader := c.AddClient("reader")
	hosts := func(ns []*Node) (ids []net.NodeID) {
		for _, n := range ns {
			ids = append(ids, n.ID)
		}
		return ids
	}
	reader.Client().Open(c.Space, hosts(c.Hosts))
	c.until(t, time.Minute, "reader has the space", func() bool { return len(reader.Disk.Ops(c.Space)) > 1 })
	c.Crash(reader)

	var fresh []*Node
	var grants []*core.Grant
	for i := range 3 {
		h := c.AddHost(fmt.Sprintf("fresh%d", i))
		fresh = append(fresh, h)
		grants = append(grants, c.Consent(h, core.GrantTerms{Space: c.Space}))
	}
	if _, err := c.Owner.Client().SetHosts(c.Space, grants); err != nil {
		t.Fatal(err)
	}
	id := c.writeAndSave(t, 1)[0]
	c.until(t, time.Hour, "old hosts removed their copies", func() bool { return len(c.Holders()) == 0 })
	for _, h := range append(c.Hosts, fresh...) {
		c.Crash(h)
	}
	c.Crash(c.Owner)

	c.Start(reader)
	reader.Client().Open(c.Space, hosts(fresh))
	c.Run(time.Minute)
	for _, h := range fresh {
		c.Start(h)
	}
	c.until(t, 3*time.Minute, "reader found the new pool", func() bool { return reader.Client().Space(c.Space).Graph().Has(id) })
}
