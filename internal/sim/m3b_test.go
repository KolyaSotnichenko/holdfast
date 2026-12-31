package sim

import (
	"testing"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/net"
	"github.com/KolyaSotnichenko/holdfast/internal/replica"
)

func pendingRequests(n *Node, space core.ID) []core.Request {
	g := n.Client().Space(space).Graph()
	return g.Requests(g.Effective())
}

// T-JOIN-3 (ACL-9, ACL-10, REP-6): людина просить доступ, поки хости мовчать, її клієнт
// перезапускається, і прохання все одно доходить. Після «Дозволити» вона пише.
func TestJOIN3RequestSurvivesRestart(t *testing.T) {
	c := newTest(t, Options{Hosts: 3})
	guest, err := c.Owner.Client().Invite(c.Space)
	if err != nil {
		t.Fatal(err)
	}
	again, err := c.Owner.Client().Invite(c.Space)
	if err != nil || !guest.Equal(again) {
		t.Fatalf("the second invite differs: %v", err)
	}
	c.until(t, time.Minute, "invite saved", func() bool { return c.AllSaved(c.Owner) })
	reader := openReader(t, c)
	c.until(t, time.Minute, "reader sees the invite", func() bool {
		return reader.Client().Space(c.Space).Graph().Role(core.PublicKeyOf(guest)) == core.RoleGuest
	})
	if _, err := reader.Client().Append(c.Space, core.KindData, []byte("ще не можна")); err == nil {
		t.Fatal("a stranger may write")
	}
	for _, h := range c.Hosts {
		c.Crash(h)
	}
	if err := reader.Client().Ask(c.Space, guest, "Іван"); err != nil {
		t.Fatal(err)
	}
	size := reader.Client().Space(c.Space).Len()
	if err := reader.Client().Ask(c.Space, guest, "Іван"); err != nil || reader.Client().Space(c.Space).Len() != size {
		t.Errorf("the second request in a row is not ignored: %v", err)
	}
	c.Run(time.Minute) // запис на диск клієнта
	c.Crash(reader)
	for _, h := range c.Hosts {
		c.Start(h)
	}
	c.Start(reader)
	c.until(t, 3*time.Minute, "owner sees the request", func() bool { return len(pendingRequests(c.Owner, c.Space)) == 1 })
	if r := pendingRequests(c.Owner, c.Space)[0]; r.Name != "Іван" || r.Key != reader.Author() {
		t.Errorf("wrong request %+v", r)
	}
	if _, err := c.Owner.Client().Append(c.Space, core.KindACL, core.ACLChange{Key: reader.Author(), Role: core.RoleWriter}.Encode()); err != nil {
		t.Fatal(err)
	}
	c.until(t, time.Minute, "reader may write", func() bool {
		return reader.Client().Space(c.Space).Graph().MayWrite(reader.Author())
	})
	if len(pendingRequests(c.Owner, c.Space)) != 0 {
		t.Error("an answered request is still pending")
	}
	c.Write(reader, []byte("дякую"))
	c.until(t, time.Minute, "saved", func() bool { return c.AllSaved(reader) })
}

// Після вимкнення запрошення наступне має інший ключ.
func TestInviteIsRenewedAfterRevocation(t *testing.T) {
	c := newTest(t, Options{Hosts: 3})
	owner := c.Owner.Client()
	first, err := owner.Invite(c.Space)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Append(c.Space, core.KindACL, core.ACLChange{Key: core.PublicKeyOf(first), Revoke: true}.Encode()); err != nil {
		t.Fatal(err)
	}
	second, err := owner.Invite(c.Space)
	if err != nil || first.Equal(second) {
		t.Errorf("the revoked key is used again: %v", err)
	}
	if err := owner.Ask(c.Space, first, "Іван"); err == nil {
		t.Error("the revoked invite works")
	}
	c.until(t, time.Minute, "saved", func() bool { return c.AllSaved(c.Owner) })
}

// T-JOIN-4 (HOST-6c).
func TestJOIN4RequestLimit(t *testing.T) {
	c := newTest(t, Options{Hosts: 3})
	guest, err := c.Owner.Client().Invite(c.Space)
	if err != nil {
		t.Fatal(err)
	}
	c.until(t, time.Minute, "invite saved", func() bool { return c.AllSaved(c.Owner) })
	for i := range replica.MaxJoins + 5 {
		if i == replica.MaxJoins { // хости мають побачити ті самі перші прохання
			c.until(t, 5*time.Minute, "requests saved", func() bool { return c.AllSaved(c.Owner) })
		}
		key := core.PublicKey{byte(i), byte(i >> 8), 1}
		if err := c.Owner.Client().AskFor(c.Space, guest, core.JoinRequest{Key: key, Name: "Спам"}); err != nil {
			t.Fatal(err)
		}
	}
	c.Run(3 * time.Minute)
	host := c.Ranked()[0].Host()
	if n := host.Space(c.Space).Graph().Joins(core.PublicKeyOf(guest)); n != replica.MaxJoins {
		t.Errorf("the host took %d requests, want %d", n, replica.MaxJoins)
	}
	if _, code := c.Owner.Client().Status(c.Space); code != net.CodeQuota {
		t.Errorf("the client sees %q, want QUOTA", code)
	}
}

// offers питає хости й збирає відповіді.
func offers(t *testing.T, w *World, client *Node, hosts ...*Node) (got []*core.Grant) {
	t.Helper()
	answers := 0
	client.Client().OnOffer = func(_ net.NodeID, g *core.Grant) {
		answers++
		if g != nil {
			got = append(got, g)
		}
	}
	for _, h := range hosts {
		client.Client().AskSpace(h.ID)
	}
	if !w.RunUntil(time.Minute, func() bool { return answers == len(hosts) }) {
		t.Fatalf("%d answers from %d hosts", answers, len(hosts))
	}
	return got
}

// T-OFFER-1 (HOST-7, HOST-7a, HOST-7b).
func TestOFFER1HostGivesSpaceWithinLimits(t *testing.T) {
	w := NewWorld(1)
	host := w.AddHost("host")
	clients := []*Node{w.AddClient("a"), w.AddClient("b"), w.AddClient("c")}
	w.Start(host)
	for _, c := range clients {
		w.Start(c)
	}
	w.Run(time.Minute)
	if got := offers(t, w, clients[0], host); got != nil {
		t.Fatal("a host gives space without the operator")
	}
	host.Host().SetOffer(replica.Offer{Quota: 1 << 20, Total: 2 << 20})
	first := offers(t, w, clients[0], host)
	if len(first) != 1 || first[0].Owner != clients[0].Author() || first[0].Quota != 1<<20 || first[0].Host() != host.ID {
		t.Fatalf("wrong offer %+v", first)
	}
	if again := offers(t, w, clients[0], host); len(again) != 1 || again[0].ID() != first[0].ID() {
		t.Error("the same person got a second grant")
	}
	host.Host().BlockOwner(clients[1].Author())
	if offers(t, w, clients[1], host) != nil {
		t.Error("a blocked owner got space")
	}
	host.Host().Unblock(clients[1].Author())
	// Рахунок обіцяного місця переживає запис налаштувань на диск.
	saved, err := replica.DecodeConsents(host.Consents.Encode())
	if err != nil {
		t.Fatal(err)
	}
	*host.Consents = *saved
	if len(offers(t, w, clients[1], host)) != 1 {
		t.Error("no offer though there is room")
	}
	if offers(t, w, clients[2], host) != nil {
		t.Error("the host promised more than the total")
	}
	host.Host().Leave(first[0])
	if len(offers(t, w, clients[2], host)) != 1 {
		t.Error("a withdrawn grant still takes room")
	}
	host.Host().SetOffer(replica.Offer{})
	if len(offers(t, w, clients[2], host)) != 1 {
		t.Error("a given grant is gone after the offer is off")
	}
	if offers(t, w, clients[0], host) != nil {
		t.Error("the offer is off, but the host still gives")
	}
	// Згоди справжні: простір зберігається.
	for _, c := range clients[1:] {
		id, err := c.Client().CreateSpace(core.Manifest{R: 1, W: 1}, nil, offers(t, w, c, host))
		if err != nil {
			t.Fatal(err)
		}
		if !w.RunUntil(time.Minute, func() bool { _, n := c.Client().Queued(id); return n == 0 }) {
			t.Errorf("the space is not saved: %v", w.Check.Err())
		}
	}
}

// T-OFFER-2 (HOST-7b).
func TestOFFER2LimitPerAddress(t *testing.T) {
	w := NewWorld(1)
	host := w.AddHost("host")
	w.Start(host)
	far := w.AddClient("far")
	w.Start(far)
	host.Host().SetOffer(replica.Offer{Quota: 1, Total: 1 << 20})
	host.Host().Origin = func(n net.NodeID) string {
		if n == far.ID {
			return "far"
		}
		return "near"
	}
	ask := func(name string) int {
		c := w.AddClient(name)
		w.Start(c)
		return len(offers(t, w, c, host))
	}
	for i := range 5 {
		if ask(string(rune('a'+i))) != 1 {
			t.Fatalf("no offer number %d", i+1)
		}
	}
	if ask("sixth") != 0 {
		t.Error("the sixth key from one address got space")
	}
	if len(offers(t, w, far, host)) != 1 {
		t.Error("another address is punished too")
	}
	w.Run(24 * time.Hour)
	if ask("tomorrow") != 1 {
		t.Error("no offer the next day")
	}
}

// T-SYNC-4a: перший чужий запис у щойно створеному просторі доходить до власника одразу, а
// не після чергової звірки голів.
func TestSYNC4aOwnerOfNewSpaceIsSubscribedAtOnce(t *testing.T) {
	w := NewWorld(1)
	host := w.AddHost("host")
	owner, reader := w.AddClient("owner"), w.AddClient("reader")
	for _, n := range []*Node{host, owner, reader} {
		w.Start(n)
	}
	w.Run(time.Minute)
	host.Host().SetOffer(replica.Offer{Quota: 1 << 20, Total: 1 << 20})
	id, err := owner.Client().CreateSpace(core.Manifest{R: 1, W: 1, Open: true}, nil, offers(t, w, owner, host))
	if err != nil {
		t.Fatal(err)
	}
	start := w.Now()
	done := w.RunUntil(20*time.Second, func() bool { st, _ := owner.Client().Status(id); return st.Copies == 1 })
	reader.Client().Open(id, []net.NodeID{host.ID})
	done = done && w.RunUntil(20*time.Second, func() bool {
		sp := reader.Client().Space(id)
		return sp.Graph() != nil && len(sp.Graph().Pool()) == 1
	})
	op, err := reader.Client().Append(id, core.KindData, []byte("привіт"))
	if err != nil {
		t.Fatal(err)
	}
	done = done && w.RunUntil(20*time.Second, func() bool { return owner.Client().Space(id).Graph().Has(op.ID()) })
	if took := w.Now() - start; !done || took > 3*time.Second {
		t.Errorf("the first record of another person took %v", took)
	}
}

// T-REP-6d: власник без зв'язку замінив усі хости й перезапустився. Старі хости теж мають
// дізнатися про новий пул, інакше далі приймали б записи, яких новий не бачить.
func TestREP6dOldPoolLearnsAboutTheNewOneAfterRestart(t *testing.T) {
	c := newTest(t, Options{Hosts: 2, R: 2, W: 2})
	c.writeAndSave(t, 5)
	old := c.Hosts
	fresh := []*Node{c.AddHost("fresh1"), c.AddHost("fresh2")}
	c.Partition(c.Owner)
	var grants []*core.Grant
	for _, h := range fresh {
		grants = append(grants, c.Consent(h, core.GrantTerms{Space: c.Space}))
	}
	op, err := c.Owner.Client().SetHosts(c.Space, grants)
	if err != nil {
		t.Fatal(err)
	}
	c.Run(time.Minute) // запис на диск клієнта
	c.Crash(c.Owner)
	c.Start(c.Owner)
	c.Heal()
	c.until(t, 3*time.Minute, "an old host knows the new pool", func() bool {
		return old[0].Disk.Has(c.Space, op.ID()) || old[1].Disk.Has(c.Space, op.ID())
	})
}
