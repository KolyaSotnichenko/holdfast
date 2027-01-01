package sim

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/net"
	"github.com/KolyaSotnichenko/holdfast/internal/replica"
)

const roomy = 1 << 30

// holdsAll каже, чи має помічник на диску все, що є у власника.
func (c *Cluster) holdsAll(helper *Node) bool {
	want := c.Owner.Disk.Ops(c.Space)
	return len(want) > 0 && !slices.ContainsFunc(want, func(id core.ID) bool { return !helper.Disk.Has(c.Space, id) })
}

// helperRestores: усі хости втратили диски, автора немає, а помічник прокинувся й віддав копію.
func helperRestores(seed uint64) error {
	w := NewWorld(seed)
	randomNet(w)
	c := NewCluster(w, Options{Hosts: 4, R: 3, W: 2, Private: seed%2 == 0})
	ids := c.hostIDs()
	if !c.RunUntil(5*time.Minute, func() bool { return c.AllSaved(c.Owner) && c.Owner.Client().HasKey(c.Space) }) {
		return fmt.Errorf("seed %d: the space was not created", seed)
	}
	helper := c.AddHelper("phone", roomy)
	c.Hold(helper, c.Space, c.Owner, ids...)
	for i := range 10 {
		c.Write(c.Owner, fmt.Appendf(nil, "message %d", i))
		c.Run(w.between(0, 5*time.Second))
	}
	if !c.RunUntil(10*time.Minute, func() bool { return c.AllSaved(c.Owner) && c.holdsAll(helper) }) {
		return fmt.Errorf("seed %d: the helper has no full copy", seed)
	}
	c.Crash(helper) // телефон зняли із зарядки
	c.Crash(c.Owner)
	want := c.Owner.Disk.Ops(c.Space)
	for _, h := range c.Hosts {
		c.Wipe(h)
	}
	for _, h := range c.Hosts {
		c.Start(h)
	}
	c.Run(time.Minute)
	c.Start(helper)
	back := func() bool {
		n := 0
		for _, h := range c.Hosts {
			if !slices.ContainsFunc(want, func(id core.ID) bool { return !h.Disk.Has(c.Space, id) }) {
				n++
			}
		}
		return n >= 3 && helper.Client().Settled(c.Space)
	}
	if !c.RunUntil(15*time.Minute, back) {
		return fmt.Errorf("seed %d: the hosts did not get the copy back", seed)
	}
	return c.Check.Err()
}

// T-HELP-1.
func TestHELP1HelperRestoresTheSpace(t *testing.T) { forSeeds(t, *seeds, helperRestores) }

// T-HELP-2: поява й зникнення помічника не змінюють нічого, що бачать хости й клієнти.
func TestHELP2HelperIsNotAHost(t *testing.T) {
	c := newTest(t, Options{Hosts: 5})
	ids := c.writeAndSave(t, 5)
	settled := func() bool { st, _ := c.Owner.Client().Status(c.Space); return st.Copies == 3 }
	c.until(t, 5*time.Minute, "three copies", settled)
	type picture struct {
		Status   replica.SpaceStatus
		Receipts []int
		Holders  []string
	}
	look := func() (p picture) {
		p.Status, _ = c.Owner.Client().Status(c.Space)
		for _, id := range ids {
			p.Receipts = append(p.Receipts, c.Owner.Client().Receipts(c.Space, id))
		}
		for _, h := range c.Holders() {
			p.Holders = append(p.Holders, h.Name)
		}
		return p
	}
	before := look()
	c.Filter = func(from, _ *Node, m net.Message) net.Message {
		if _, ok := m.(*net.Receipt); ok && from.limit > 0 {
			t.Error("the helper gives a receipt")
		}
		return m
	}
	helper := c.AddHelper("phone", roomy)
	c.Hold(helper, c.Space, c.Owner, c.hostIDs()...)
	c.until(t, 5*time.Minute, "a full copy on the phone", func() bool { return c.holdsAll(helper) })
	c.Run(5 * time.Minute)
	if got := look(); !reflect.DeepEqual(got, before) {
		t.Errorf("with the helper: %+v, without: %+v", got, before)
	}
	c.Crash(helper)
	c.Run(30 * time.Minute)
	if got := look(); !reflect.DeepEqual(got, before) {
		t.Errorf("after the helper left: %+v, before: %+v", got, before)
	}
}

// T-HELP-3, T-HELP-4: помічник нічого не пише, не читає приватного, а його доведення не
// годиться іншому вузлові.
func TestHELP3HelperHasNoKeys(t *testing.T) {
	c, _ := newPrivate(t, 3)
	c.say(t, c.Owner, "таємниця")
	helper := c.AddHelper("phone", roomy)
	c.Hold(helper, c.Space, c.Owner, c.hostIDs()...)
	c.until(t, time.Minute, "a full copy on the phone", func() bool { return c.holdsAll(helper) })
	if _, err := helper.Client().Append(c.Space, core.KindData, []byte("ні")); !errors.Is(err, replica.ErrNoAuthor) {
		t.Errorf("the helper writes: %v", err)
	}
	if helper.Client().HasKey(c.Space) || strings.Contains(c.read(helper), "таємниця") {
		t.Error("the helper reads a private space")
	}
	// Людину впустив власник, і помічник власника не роздає ключів замість нього.
	c.Crash(c.Owner)
	before := len(helper.Disk.Ops(c.Space))
	c.Run(5 * time.Minute)
	if n := len(helper.Disk.Ops(c.Space)); n != before {
		t.Errorf("%d new operations while nobody writes", n-before)
	}

	thief := c.AddHelper("thief", roomy)
	thief.Client().Hold(c.Space, c.hostIDs(), []*net.Access{helper.holds[0].proof})
	c.Run(5 * time.Minute)
	if n := len(thief.Disk.Ops(c.Space)); n > 0 {
		t.Errorf("a stolen proof gave %d operations", n)
	}
}

// T-HELP-5.
func TestHELP5RevokedPersonGetsNothingNew(t *testing.T) {
	c, _ := newPrivate(t, 3)
	ivan := c.AddClient("ivan")
	c.change(t, c.Owner, ivan.Author(), core.RoleWriter)
	helper := c.AddHelper("phone", roomy)
	c.Hold(helper, c.Space, ivan, c.hostIDs()...)
	c.say(t, c.Owner, "перше")
	c.until(t, 2*time.Minute, "a full copy on the phone", func() bool { return c.holdsAll(helper) })
	c.change(t, c.Owner, ivan.Author(), core.RoleNone)
	c.until(t, time.Minute, "revocation saved", func() bool { return c.AllSaved(c.Owner) })
	c.Run(time.Minute)
	secret := c.say(t, c.Owner, "друге")
	c.Run(10 * time.Minute)
	if helper.Disk.Has(c.Space, secret) {
		t.Error("the helper of a revoked person got a new record")
	}
}

// T-HELP-6, частина про ядро: межу не перевищено, а зайве можна прибрати й звільнити місце.
func TestHELP6Limit(t *testing.T) {
	c := newTest(t, Options{Hosts: 3})
	for range 4 {
		c.Write(c.Owner, make([]byte, 100_000))
	}
	c.until(t, time.Minute, "messages saved", func() bool { return c.AllSaved(c.Owner) })
	helper := c.AddHelper("phone", 250_000)
	c.Hold(helper, c.Space, c.Owner, c.hostIDs()...)
	c.until(t, 2*time.Minute, "the limit", func() bool { return helper.Client().Over(c.Space) })
	c.Run(5 * time.Minute)
	if n := helper.Client().Bytes(); n > 250_000 || n < 200_000 {
		t.Errorf("the helper holds %d bytes", n)
	}
	if helper.Client().Settled(c.Space) && !helper.Client().Over(c.Space) {
		t.Error("an incomplete copy is not marked")
	}
	helper.Client().Forget(c.Space)
	c.Run(time.Minute)
	if n := len(helper.Disk.Ops(c.Space)); n > 0 || helper.Client().Bytes() > 0 {
		t.Errorf("%d operations left after Forget", n)
	}
}
