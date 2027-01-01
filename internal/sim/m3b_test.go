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

// relayWorld це сервер, ноутбук за NAT і власник, який створив спільний приватний чат на обох.
// Телефон отримав доступ до чату, але до ноутбука не дістається.
func relayWorld(t *testing.T) (w *World, server, laptop, phone *Node, space core.ID) {
	t.Helper()
	w = NewWorld(1)
	server, laptop = w.AddHost("server"), w.AddHost("laptop")
	owner := w.AddClient("owner")
	phone = w.AddClient("phone")
	for _, n := range []*Node{server, laptop, owner, phone} {
		w.Start(n)
	}
	for _, h := range []*Node{server, laptop} {
		h.Host().SetOffer(replica.Offer{Quota: 1 << 20, Total: 1 << 30})
	}
	w.Cut(phone, laptop)
	w.Cut(laptop, phone)
	space, err := owner.Client().CreateSpace(core.Manifest{R: 2, W: 1, Private: true}, nil, offers(t, w, owner, server, laptop))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := owner.Client().Append(space, core.KindACL, core.ACLChange{Key: phone.Author(), Role: core.RoleWriter}.Encode()); err != nil {
		t.Fatal(err)
	}
	if !w.RunUntil(time.Minute, func() bool { st, _ := owner.Client().Status(space); return st.Copies == 2 }) {
		t.Fatal("the shared space has no two copies")
	}
	phone.Client().Open(space, []net.NodeID{server.ID})
	if !w.RunUntil(time.Minute, func() bool {
		sp := phone.Client().Space(space)
		return sp.Graph() != nil && len(sp.Graph().Pool()) == 2 && !sp.Syncing()
	}) {
		t.Fatal("the phone does not see the shared space")
	}
	return w, server, laptop, phone, space
}

// T-OFFER-3 (HOST-7f): телефон не дістається ноутбука, але новий чат має копію і там.
func TestOFFER3SpaceThroughACommonHost(t *testing.T) {
	w, server, laptop, phone, _ := relayWorld(t)
	got := offers(t, w, phone, server, laptop)
	if len(got) != 2 {
		t.Fatalf("%d grants, want 2", len(got))
	}
	id, err := phone.Client().CreateSpace(core.Manifest{R: 2, W: 1, Private: true}, nil, got)
	if err != nil {
		t.Fatal(err)
	}
	op, err := phone.Client().Append(id, core.KindData, []byte("привіт"))
	if err != nil {
		t.Fatal(err)
	}
	if !w.RunUntil(time.Minute, func() bool { return server.Disk.Has(id, op.ID()) && laptop.Disk.Has(id, op.ID()) }) {
		t.Error("the laptop has no copy")
	}
	if !w.RunUntil(15*time.Minute, func() bool { total, _ := phone.Client().Queued(id); return total == 0 }) {
		t.Error("the phone never stops sending")
	}
	if err := w.Check.Err(); err != nil {
		t.Error(err)
	}
}

// T-OFFER-4 (HOST-7f): через посередника просять лише знайомі, і підробити згоду він не може.
func TestOFFER4RelayServesOnlyAcquaintances(t *testing.T) {
	w, server, laptop, phone, space := relayWorld(t)
	far := w.AddHost("far") // хост, з яким спільного простору немає
	stranger := w.AddClient("stranger")
	w.Start(far)
	w.Start(stranger)
	far.Host().SetOffer(replica.Offer{Quota: 1 << 20, Total: 1 << 30})
	asked := 0
	w.Filter = func(from, to *Node, m net.Message) net.Message {
		if via, ok := m.(*net.AskVia); ok && from == server && to.ID == via.Host {
			asked++
		}
		return m
	}
	var got []*core.Grant
	for _, c := range []*Node{phone, stranger} {
		c.Client().OnOffer = func(_ net.NodeID, g *core.Grant) { got = append(got, g) }
	}
	ask := func(from, via *Node, host net.NodeID) {
		via.Host().Handle(from.ID, net.Encode(&net.AskVia{Host: host, Owner: from.Author()}))
		w.Run(10 * time.Second)
	}
	ask(stranger, server, laptop.ID) // не може читати спільного чату
	ask(phone, server, far.ID)       // спільного простору з ним немає
	if asked != 0 || got != nil {
		t.Errorf("the relay passed %d requests, %d grants", asked, len(got))
	}
	ask(stranger, laptop, laptop.ID) // посередник не з нашого пулу
	if got != nil {
		t.Error("the host answered a foreign relay")
	}
	ask(phone, server, laptop.ID)
	if asked != 1 || len(got) != 1 || got[0].Host() != laptop.ID || got[0].Owner != phone.Author() {
		t.Fatalf("the acquaintance got %v after %d requests", got, asked)
	}

	// Посередник підсовує власну згоду як чужу, а потім згоду для іншого.
	mine := w.Consent(server, core.GrantTerms{Owner: phone.Author()})
	other := w.Consent(laptop, core.GrantTerms{Owner: stranger.Author()})
	for _, g := range []*core.Grant{mine, other} {
		phone.Client().Handle(server.ID, net.Encode(&net.OfferVia{Host: laptop.ID, Owner: phone.Author(), Grant: g.Encode()}))
	}
	// Відповідь, якої ніхто не чекає, посередник не передає.
	server.Host().Handle(laptop.ID, net.Encode(&net.OfferVia{Host: laptop.ID, Owner: phone.Author(), Grant: got[0].Encode()}))
	w.Run(10 * time.Second)
	if len(got) != 1 {
		t.Errorf("the client took a forged or unexpected grant: %d", len(got))
	}

	// Ноутбук заснув: посередник це знає й марно не чекає.
	w.Crash(laptop)
	w.Run(2 * time.Minute)
	ask(phone, server, laptop.ID)
	if asked != 1 {
		t.Error("the relay asks a host that is down")
	}
	_ = space
}

// T-OFFER-4: скільки прохань без відповіді тримає посередник і з чиєї адреси їх рахує хост.
func TestOFFER4RelayLimits(t *testing.T) {
	w, server, laptop, phone, _ := relayWorld(t)
	laptop.Host().Origin = func(n net.NodeID) string { return n.String() }
	passed, given := 0, 0
	w.Filter = func(from, _ *Node, m net.Message) net.Message {
		switch m.(type) {
		case *net.AskVia:
			passed++
		case *net.OfferVia:
			if from == laptop {
				given++
			}
		}
		return m
	}
	for i := range 20 {
		server.Host().Handle(phone.ID, net.Encode(&net.AskVia{Host: laptop.ID, Owner: core.PublicKey{byte(i + 1)}}))
	}
	if passed != 8 {
		t.Errorf("the relay passed %d requests of one node, want 8", passed)
	}
	w.Run(time.Minute)
	if given != 5 {
		t.Errorf("%d new grants through one relay, want 5", given)
	}
	server.Host().Handle(phone.ID, net.Encode(&net.AskVia{Host: laptop.ID, Owner: core.PublicKey{99}}))
	if passed != 9 {
		t.Error("old requests still take room")
	}
}

// T-OFFER-5: сервер старої версії губить AskVia, а пряме прохання до нього працює.
func TestOFFER5OldRelay(t *testing.T) {
	w, server, laptop, phone, _ := relayWorld(t)
	w.Filter = func(_, _ *Node, m net.Message) net.Message {
		if _, ok := m.(*net.AskVia); ok {
			return nil
		}
		return m
	}
	var got []*core.Grant
	phone.Client().OnOffer = func(_ net.NodeID, g *core.Grant) { got = append(got, g) }
	phone.Client().AskSpace(server.ID, laptop.ID)
	w.Run(time.Minute)
	if len(got) != 1 || got[0].Host() != server.ID {
		t.Errorf("got %v, want one grant of the server", got)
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
