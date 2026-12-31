package sim

import (
	"bytes"
	"fmt"
	"strings"
	"testing"
	"testing/cryptotest"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/net"
	"github.com/KolyaSotnichenko/holdfast/internal/replica"
	"github.com/KolyaSotnichenko/holdfast/internal/sync"
	"github.com/KolyaSotnichenko/holdfast/internal/vault"
)

// newPrivate створює приватний простір. Хости записують усе, що пройшло мережею: шукаємо там
// відкритий текст.
func newPrivate(t *testing.T, hosts int) (c *Cluster, wire *bytes.Buffer) {
	t.Helper()
	cryptotest.SetGlobalRandom(t, 1)
	c = newTest(t, Options{Hosts: hosts, Private: true})
	wire = &bytes.Buffer{}
	c.Filter = func(_, _ *Node, m net.Message) net.Message { wire.Write(net.Encode(m)); return m }
	c.until(t, time.Minute, "the first key", func() bool { return c.Owner.Client().HasKey(c.Space) })
	return c, wire
}

func (c *Cluster) hostIDs() (ids []net.NodeID) {
	for _, h := range c.Hosts {
		ids = append(ids, h.ID)
	}
	return ids
}

func (c *Cluster) change(t *testing.T, by *Node, key core.PublicKey, role core.Role) {
	t.Helper()
	if _, err := by.Client().Append(c.Space, core.KindACL, core.ACLChange{Key: key, Role: role, Revoke: role == core.RoleNone}.Encode()); err != nil {
		t.Fatal(err)
	}
}

// read повертає все, що може прочитати клієнт, у канонічному порядку.
func (c *Cluster) read(n *Node) string {
	sp := n.Client().Space(c.Space)
	if sp == nil || sp.Graph() == nil {
		return ""
	}
	var out []string
	for _, id := range sp.Graph().Order() {
		if op := sp.Graph().Get(id); op.Kind() == core.KindData {
			if text, err := n.Client().Read(op); err == nil {
				out = append(out, string(text))
			}
		}
	}
	return strings.Join(out, " ")
}

func (c *Cluster) say(t *testing.T, n *Node, text string) core.ID {
	t.Helper()
	op, err := n.Client().Append(c.Space, core.KindData, []byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return op.ID()
}

// T-PRIV-1 (PRIV-1, PRIV-2, ACL-10a): запрошений просить доступ, його впускають, він читає всю
// історію. На дисках хостів і в мережі немає ні тексту, ні імені.
func TestPRIV1HostsSeeOnlyCiphertext(t *testing.T) {
	c, wire := newPrivate(t, 3)
	c.say(t, c.Owner, "таємниця-один")
	guest, err := c.Owner.Client().Invite(c.Space)
	if err != nil {
		t.Fatal(err)
	}
	c.until(t, time.Minute, "saved", func() bool { return c.AllSaved(c.Owner) })
	ivan := c.AddClient("ivan")
	ivan.Client().SetGuest(c.Space, guest)
	ivan.Client().Open(c.Space, c.hostIDs())
	c.until(t, 10*time.Second, "the guest has the space", func() bool {
		sp := ivan.Client().Space(c.Space)
		return sp.Graph() != nil && sp.Graph().Role(core.PublicKeyOf(guest)) == core.RoleGuest
	})
	if got := c.read(ivan); got != "" || ivan.Client().HasKey(c.Space) {
		t.Fatalf("the guest reads %q before being let in", got)
	}
	for range 2 { // вдруге поспіль прохання не створюється
		if err := ivan.Client().Ask(c.Space, guest, "Іван-Таємний"); err != nil {
			t.Fatal(err)
		}
	}
	c.until(t, 10*time.Second, "the request", func() bool { return len(pendingRequests(c.Owner, c.Space)) == 1 })
	r := pendingRequests(c.Owner, c.Space)[0]
	if name := c.Owner.Client().Name(c.Space, r.JoinRequest); name != "Іван-Таємний" || r.Key != ivan.Author() {
		t.Errorf("the owner sees the name %q", name)
	}
	c.change(t, c.Owner, r.Key, core.RoleWriter)
	c.until(t, 5*time.Second, "ivan reads the history", func() bool { return c.read(ivan) == "таємниця-один" })
	// Запрошення вимкнули, а в Івана вже своя роль.
	c.change(t, c.Owner, core.PublicKeyOf(guest), core.RoleNone)
	c.Run(2 * time.Minute)
	c.say(t, ivan, "таємниця-два")
	c.until(t, 5*time.Second, "the owner reads ivan", func() bool { return c.read(c.Owner) == "таємниця-один таємниця-два" })
	c.until(t, time.Minute, "saved", func() bool { return c.AllSaved(ivan) && c.AllSaved(c.Owner) })

	seen := [][]byte{wire.Bytes()}
	for _, h := range c.Hosts {
		ops := h.Disk.Ops(c.Space)
		if len(ops) < 7 {
			t.Fatalf("%s holds only %d operations", h.Name, len(ops))
		}
		for _, id := range ops {
			raw, _ := diskView{d: h.Disk}.Get(c.Space, id)
			seen = append(seen, raw)
		}
	}
	for _, raw := range seen {
		for _, secret := range []string{"таємниця", "Таємний"} {
			if bytes.Contains(raw, []byte(secret)) {
				t.Errorf("a host sees %q", secret)
			}
		}
	}
}

// T-PRIV-2 (PRIV-3): після відкликання людина не прочитає нових записів, навіть якщо дістане
// всі байти з хоста, а старі читає й далі.
func TestPRIV2RevokedReaderCannotReadNewRecords(t *testing.T) {
	c, _ := newPrivate(t, 3)
	ivan, olya := c.AddClient("ivan"), c.AddClient("olya")
	for _, n := range []*Node{ivan, olya} {
		c.change(t, c.Owner, n.Author(), core.RoleWriter)
		n.Client().Open(c.Space, c.hostIDs())
	}
	old := c.say(t, c.Owner, "старе")
	c.until(t, time.Minute, "both read", func() bool { return c.read(ivan) == "старе" && c.read(olya) == "старе" })
	c.change(t, c.Owner, ivan.Author(), core.RoleNone)
	fresh := c.say(t, c.Owner, "нове")
	c.until(t, 5*time.Second, "olya reads on", func() bool { return c.read(olya) == "старе нове" })
	late := c.say(t, olya, "відповідь")
	c.until(t, 5*time.Second, "the owner reads olya", func() bool { return c.read(c.Owner) == "старе нове відповідь" })

	g := c.Owner.Client().Space(c.Space).Graph()
	v, err := vault.New(ivan.author, g, nil)
	if err != nil {
		t.Fatal(err)
	}
	if text, err := v.Open(g.Get(old)); err != nil || string(text) != "старе" {
		t.Errorf("the old record: %q, %v", text, err)
	}
	for _, id := range []core.ID{fresh, late} {
		if text, err := v.Open(g.Get(id)); err == nil {
			t.Errorf("the revoked reader reads %q", text)
		}
	}
	// Хости нових записів йому вже не віддають, але про відкликання він дізнався.
	c.Run(5 * time.Minute)
	if ivan.Client().Space(c.Space).Graph().Role(ivan.Author()) != core.RoleNone {
		t.Error("the revoked reader does not know about it")
	}
	if _, code := ivan.Client().Status(c.Space); code != net.CodeNoAccess {
		t.Errorf("the revoked reader sees code %q", code)
	}
	if ivan.Client().Space(c.Space).Graph().Has(fresh) {
		t.Error("a host gave a new record to the revoked reader")
	}
	// Повернули доступ: читає все.
	c.change(t, c.Owner, ivan.Author(), core.RoleWriter)
	c.until(t, 2*time.Minute, "ivan is back", func() bool { return c.read(ivan) == "старе нове відповідь" })
}

// T-PRIV-3 (PRIV-5, PRIV-5a): хто знає лише SpaceID, не дістає нічого, навіть ID операцій.
func TestPRIV3StrangerGetsNothing(t *testing.T) {
	c, _ := newPrivate(t, 3)
	c.say(t, c.Owner, "таємниця")
	got := map[string]int{}
	var member core.PublicKey
	var sig [64]byte
	w := c.World
	spy := w.AddCustom("spy", func(n *Node, env sync.Env) Process { return &spyProcess{got: got, env: env} })
	ivan := c.AddClient("ivan")
	c.change(t, c.Owner, ivan.Author(), core.RoleReader)
	c.Filter = func(from, _ *Node, m net.Message) net.Message {
		if a, ok := m.(*net.Access); ok && from == ivan && a.Key == ivan.Author() {
			member, sig = a.Key, a.Sig
		}
		return m
	}
	ivan.Client().Open(c.Space, c.hostIDs())
	c.until(t, time.Minute, "ivan reads", func() bool { return c.read(ivan) == "таємниця" })

	own := core.SignAccess(spy.Key, c.Space, spy.ID)
	for _, h := range c.Hosts {
		env := spy.proc.(*spyProcess).env
		env.Send(h.ID, &net.Access{Space: c.Space, Key: spy.ID, Sig: own}) // свій ключ без ролі
		env.Send(h.ID, &net.Access{Space: c.Space, Key: member, Sig: sig}) // чужий підпис для чужого вузла
		env.Send(h.ID, &net.Heads{Space: c.Space})
		env.Send(h.ID, &net.Pull{Space: c.Space, Seq: 1})
	}
	c.Run(10 * time.Second)
	c.say(t, c.Owner, "ще одна")
	c.Run(3 * time.Minute)
	if got["refuse"] == 0 || got["heads"]+got["page"]+got["forward"] > 0 {
		t.Errorf("the stranger got %v", got)
	}
	if _, err := ivan.Client().Append(c.Space, core.KindData, []byte("ні")); err == nil {
		t.Error("a reader writes")
	}
}

type spyProcess struct {
	got map[string]int
	env sync.Env
}

func (*spyProcess) Start() {}
func (s *spyProcess) Handle(_ net.NodeID, raw []byte) {
	if m, err := net.Decode(raw); err == nil {
		s.got[m.Name()]++
	}
}

// T-PRIV-5 (PRIV-2a, PRIV-2c): власник і адмін без зв'язку між собою відкликають різних людей.
// Після зустрічі всі учасники читають усе, відкликані нового не читають, а новенький читає
// записи під обома ключами. Обмін ключами при цьому затихає.
func TestPRIV5ParallelRotations(t *testing.T) {
	c, _ := newPrivate(t, 3)
	names := []string{"admin", "olya", "ivan", "petro"}
	people := map[string]*Node{}
	for _, name := range names {
		n := c.AddClient(name)
		role := core.RoleWriter
		if name == "admin" {
			role = core.RoleAdmin
		}
		c.change(t, c.Owner, n.Author(), role)
		n.Client().Open(c.Space, c.hostIDs())
		people[name] = n
	}
	c.say(t, c.Owner, "перше")
	c.until(t, time.Minute, "all read", func() bool {
		for _, n := range people {
			if c.read(n) != "перше" {
				return false
			}
		}
		return true
	})
	admin := people["admin"]
	c.Partition(admin)
	c.change(t, admin, people["ivan"].Author(), core.RoleNone)
	c.change(t, c.Owner, people["petro"].Author(), core.RoleNone)
	c.say(t, admin, "адмінове")
	c.say(t, c.Owner, "власникове")
	c.Run(time.Minute)
	c.Heal()
	all := func(n *Node, words ...string) bool {
		text := c.read(n)
		for _, w := range words {
			if !strings.Contains(text, w) {
				return false
			}
		}
		return true
	}
	c.until(t, 3*time.Minute, "members read both sides", func() bool {
		return all(c.Owner, "перше", "адмінове", "власникове") && all(admin, "перше", "адмінове", "власникове") &&
			all(people["olya"], "перше", "адмінове", "власникове")
	})
	c.Run(time.Minute)
	marta := c.AddClient("marta")
	c.change(t, c.Owner, marta.Author(), core.RoleReader)
	marta.Client().Open(c.Space, c.hostIDs())
	c.until(t, time.Minute, "the newcomer reads both sides", func() bool { return all(marta, "перше", "адмінове", "власникове") })
	c.Run(2 * time.Minute)
	size := c.Owner.Client().Space(c.Space).Len()
	c.Run(30 * time.Minute)
	if now := c.Owner.Client().Space(c.Space).Len(); now != size {
		t.Errorf("admins keep sharing keys: %d operations became %d", size, now)
	}
	if err := c.privateErr([]*Node{c.Owner, admin, people["olya"], people["ivan"], people["petro"], marta}); err != nil {
		t.Error(err)
	}
}

// Простір, у якому пише кожен, хто має посилання, не може бути приватним: ключа такому немає
// від кого отримати.
func TestOpenSpaceCannotBePrivate(t *testing.T) {
	w := NewWorld(1)
	owner := w.AddClient("owner")
	if _, err := owner.Client().CreateSpace(core.Manifest{R: 1, W: 1, Private: true, Open: true}, nil, nil); err != replica.ErrOpenPrivate {
		t.Errorf("got %v", err)
	}
}

// T-PRIV-6 (REP-3, REP-3c, PRIV-5): приватний простір ремонтується так само: хост, що взяв
// місце зниклого, забирає копію в іншого хоста, а якщо їх немає, то в клієнта.
func TestPRIV6RepairOfPrivateSpace(t *testing.T) {
	c, _ := newPrivate(t, 5)
	c.say(t, c.Owner, "таємниця")
	c.until(t, time.Minute, "saved", func() bool { return c.AllSaved(c.Owner) })
	c.Wipe(c.Ranked()[0])
	c.until(t, 15*time.Minute, "three copies again", func() bool { return c.Check.FullCopies(c.Space) == 3 })
	for _, h := range c.Hosts {
		if h.Up() {
			c.Wipe(h)
		}
	}
	for _, h := range c.Hosts {
		c.Start(h)
	}
	c.until(t, 5*time.Minute, "copies from the client", func() bool { return c.Check.FullCopies(c.Space) == 3 })
}

// Випадкові збої разом зі змінами доступу. Випадковість HPKE одна на процес, тому seed ідуть
// по черзі: інакше збій не вдалося б повторити. Через це їх типово мало, решту проходить нічний
// прогін.
func TestPrivateChaos(t *testing.T) {
	n := *seeds / 40
	if testing.Short() {
		n = 3
	}
	for seed := range uint64(n) {
		t.Run(fmt.Sprint(seed), func(t *testing.T) {
			cryptotest.SetGlobalRandom(t, seed)
			if res := PrivateChaos(seed); res.Err != nil {
				t.Error(res.Err)
			}
		})
	}
}
