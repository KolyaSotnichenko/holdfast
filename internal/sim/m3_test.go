package sim

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/chat"
	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/net"
)

func openReader(t *testing.T, c *Cluster) *Node {
	t.Helper()
	reader := c.AddClient("reader")
	var hosts []net.NodeID
	for _, h := range c.Hosts {
		hosts = append(hosts, h.ID)
	}
	reader.Client().Open(c.Space, hosts)
	c.until(t, time.Minute, "reader has the space", func() bool {
		sp := reader.Client().Space(c.Space)
		return sp != nil && sp.Graph() != nil && len(sp.Graph().Pool()) == len(hosts)
	})
	return reader
}

// T-LC-1 (LC-2): хост підмінив операцію, клієнт її не бере, а справжню отримує від
// іншого.
func TestLC1ForgedOperationFromHost(t *testing.T) {
	c := newTest(t, Options{Hosts: 3})
	reader := openReader(t, c)
	bad := c.Ranked()[0]
	forged := 0
	c.Filter = func(from, to *Node, m net.Message) net.Message {
		ops, ok := m.(*net.Ops)
		if !ok || from != bad || to != reader {
			return m
		}
		fake := *ops
		fake.Ops = nil
		for _, raw := range ops.Ops {
			raw = slices.Clone(raw)
			raw[len(raw)-1] ^= 1
			fake.Ops = append(fake.Ops, raw)
			forged++
		}
		return &fake
	}
	ids := c.writeAndSave(t, 5)
	c.Run(2 * time.Minute)
	g := reader.Client().Space(c.Space).Graph()
	for _, id := range ids {
		if !g.Has(id) {
			t.Errorf("reader has no %s", id)
		}
	}
	if forged == 0 {
		t.Error("the host forged nothing, the test proves nothing")
	}
	if g.Len() != c.Owner.Client().Space(c.Space).Len() {
		t.Error("reader keeps something the owner does not have")
	}
}

// T-LC-2 (LC-3): хост приховує нову операцію й удає, що її немає. Клієнти бачать її в
// інших хостів і попереджають саме про цього.
func TestLC2HidingHostIsNoticed(t *testing.T) {
	for name, hide := range map[string]func(old []core.ID, m net.Message) net.Message{
		// Оголошує старі голови.
		"old heads": func(old []core.ID, m net.Message) net.Message {
			if h, ok := m.(*net.Heads); ok {
				return &net.Heads{Space: h.Space, Heads: old, Reply: h.Reply}
			}
			return m
		},
		// Оголошує голову, якої нікому не віддає.
		"heads nobody can get": func(old []core.ID, m net.Message) net.Message {
			if h, ok := m.(*net.Heads); ok {
				return &net.Heads{Space: h.Space, Heads: []core.ID{{1, 2, 3}}, Reply: h.Reply}
			}
			return m
		},
	} {
		t.Run(name, func(t *testing.T) {
			c := newTest(t, Options{Hosts: 3})
			reader := openReader(t, c)
			c.writeAndSave(t, 3)
			c.Run(3 * time.Minute)
			bad := c.Ranked()[1]
			old := c.Owner.Client().Space(c.Space).Heads()
			c.Filter = func(from, to *Node, m net.Message) net.Message {
				if from != bad || to != reader && to != c.Owner {
					return m
				}
				if ops, ok := m.(*net.Ops); ok {
					return &net.Ops{Space: ops.Space, Seq: ops.Seq}
				}
				return hide(old, m)
			}
			id := c.writeAndSave(t, 1)[0]
			behind := func(n *Node) []net.NodeID { st, _ := n.Client().Status(c.Space); return st.Behind }
			for _, n := range []*Node{reader, c.Owner} {
				c.until(t, 5*time.Minute, n.Name+" notices", func() bool { return len(behind(n)) > 0 })
				if got := behind(n); !slices.Equal(got, []net.NodeID{bad.ID}) {
					t.Errorf("%s suspects %v, want only %s", n.Name, got, bad.ID)
				}
			}
			if !reader.Client().Space(c.Space).Graph().Has(id) {
				t.Error("reader did not get the hidden operation from other hosts")
			}
			// Хост виправився, підозра зникає.
			c.Filter = nil
			c.until(t, 3*time.Minute, "the warning is gone", func() bool { return len(behind(reader))+len(behind(c.Owner)) == 0 })
		})
	}
}

// Чесні хости під час жвавої розмови в поганій мережі підозри не викликають.
func TestHonestHostsAreNotSuspected(t *testing.T) {
	for seed := range uint64(10) {
		w := NewWorld(seed)
		w.Net.Loss, w.Net.MaxLatency = 0.05, 300*time.Millisecond
		c := NewCluster(w, Options{Hosts: 4, R: 3, W: 2})
		reader := openReader(t, c)
		for range 300 {
			c.Write(c.Owner, []byte("x"))
			c.Run(3 * time.Second)
			for _, n := range []*Node{reader, c.Owner} {
				if st, _ := n.Client().Status(c.Space); len(st.Behind) > 0 {
					t.Fatalf("seed %d: %s suspects %v at %v", seed, n.Name, st.Behind, c.Now())
				}
			}
		}
	}
}

// RULE-5: правила діють у всіх, а порушника зупиняє кожен хост сам.
func TestRulesAreEnforcedByHosts(t *testing.T) {
	module, err := os.ReadFile("../../examples/rules/chat.wasm")
	if err != nil {
		t.Fatal(err)
	}
	c := newTest(t, Options{Hosts: 3})
	c.writeAndSave(t, 1) // без правил годиться будь-що
	if _, err := c.Owner.Client().Append(c.Space, core.KindRules, core.EncodeRules(module)); err != nil {
		t.Fatal(err)
	}
	message := func(text string) []byte {
		raw, err := chat.Message{Text: text, Time: epoch}.Encode()
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	good := c.Write(c.Owner, message("Привіт"))
	c.until(t, time.Minute, "saved", func() bool { return c.AllSaved(c.Owner) })
	if _, err := c.Owner.Client().Append(c.Space, core.KindData, message(strings.Repeat("a", 2000))); err == nil {
		t.Error("the client itself accepts a message that breaks the rules")
	}
	// Зловмисний клієнт не перевіряє себе й пише напряму хостам.
	bad, err := core.Sign(c.Owner.author, core.Body{Space: c.Space, Parents: []core.ID{good}, Kind: core.KindData, Payload: []byte("spam")})
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range c.Hosts {
		h.Host().Handle(c.Owner.ID, net.Encode(&net.Ops{Space: c.Space, Ops: [][]byte{bad.Encode()}, Receipts: true}))
	}
	c.Run(3 * time.Minute)
	if n := c.Check.Copies(c.Space, good); n != 3 {
		t.Errorf("%d copies of the good message, want 3", n)
	}
	for _, h := range c.Hosts {
		if h.Disk.Has(c.Space, bad.ID()) {
			t.Errorf("%s stored a message that breaks the rules", h.Name)
		}
		// Після перезапуску хост перевіряє все знову й доходить того самого.
		c.Crash(h)
		c.Start(h)
	}
	c.Run(time.Minute)
	if n := c.Check.Copies(c.Space, good); n != 3 {
		t.Errorf("%d copies after a restart, want 3", n)
	}
}
