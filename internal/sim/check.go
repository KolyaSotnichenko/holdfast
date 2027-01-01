package sim

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/net"
	"github.com/KolyaSotnichenko/holdfast/internal/replica"
)

// Checker бачить усі вузли одразу й перевіряє інваріанти з TEST_PLAN.md за справжнім
// вмістом дисків, а не за словами вузлів.
type Checker struct {
	w        *World
	failures []error

	copies   map[ref]int // на скількох дисках хостів є операція
	saved    map[ref]time.Duration
	leaving  map[hostSpace]bool // простір видаляється, бо згоди більше немає
	verdict  map[ref]bool       // чи валідна операція на думку першого вузла
	states   map[[32]byte][32]byte
	changed  []hostSpace // графи, які змінилися на цьому кроці
	bad      map[*Node]map[core.ID]bool
	consents map[*Node][]consent
}

type hostSpace struct {
	n     *Node
	space core.ID
}

// consent це власний облік згод, незалежний від коду хоста (INV-5).
type consent struct {
	grant *core.Grant
	ended bool
}

func newChecker(w *World) *Checker {
	return &Checker{w: w, copies: map[ref]int{}, saved: map[ref]time.Duration{},
		leaving: map[hostSpace]bool{}, verdict: map[ref]bool{}, states: map[[32]byte][32]byte{},
		bad: map[*Node]map[core.ID]bool{}, consents: map[*Node][]consent{}}
}

func (c *Checker) fail(inv, format string, args ...any) {
	err := fmt.Errorf("seed %d, %s: %s: %s", c.w.Seed, c.w.Now(), inv, fmt.Sprintf(format, args...))
	c.w.note("FAIL %v", err)
	c.failures = append(c.failures, err)
}

// Failed каже, чи порушено якийсь інваріант.
func (c *Checker) Failed() bool { return len(c.failures) > 0 }

// Err повертає всі порушення.
func (c *Checker) Err() error { return errors.Join(c.failures...) }

// Saved повертає кількість операцій, які клієнти показали як збережені.
func (c *Checker) Saved() int { return len(c.saved) }

// SavedAt каже, коли операція вперше отримала W квитанцій.
func (c *Checker) SavedAt(space, op core.ID) (time.Duration, bool) {
	at, ok := c.saved[ref{space, op}]
	return at, ok
}

// Copies повертає кількість хостів, на дисках яких є операція.
func (c *Checker) Copies(space, op core.ID) int { return c.copies[ref{space, op}] }

// Lost повертає кількість збережених операцій, яких немає на жодному диску хоста.
func (c *Checker) Lost() int {
	n := 0
	for r := range c.saved {
		if c.copies[r] == 0 {
			n++
		}
	}
	return n
}

// FullCopies рахує ввімкнені хости чинного пулу, на дисках яких є всі збережені
// операції простору, що лишилися бодай десь.
func (c *Checker) FullCopies(space core.ID) int {
	n := 0
	for _, h := range c.w.nodes {
		if h.Host() != nil && c.full(h, space) {
			n++
		}
	}
	return n
}

func (c *Checker) full(h *Node, space core.ID) bool {
	any := false
	for r := range c.saved {
		if r.space == space && c.copies[r] > 0 {
			any = true
			if !h.Disk.Has(space, r.op) {
				return false
			}
		}
	}
	return any
}

// observe отримує події від вузлів.
func (c *Checker) observe(n *Node, e replica.Event) {
	r := ref{e.Space, e.Op}
	switch e.Kind {
	case replica.EventAccepted, replica.EventRejected:
		ok := e.Kind == replica.EventAccepted
		if before, seen := c.verdict[r]; seen && before != ok {
			c.fail("INV-4", "%s: valid = %v for %s, another node disagrees (%v)", n.Name, ok, r.op, e.Err)
		}
		c.verdict[r] = ok
		if !ok {
			return
		}
		c.changed = append(c.changed, hostSpace{n, e.Space})
		if h := n.Host(); h != nil && !c.mayStore(n, h.Space(e.Space).Graph()) {
			c.fail("INV-5", "%s accepted %s without consent", n.Name, r.op)
		}
	case replica.EventSaved:
		c.w.note("%s saved %s", n.Name, r.op)
		if _, ok := c.saved[r]; !ok {
			c.saved[r] = c.w.Now()
		}
	case replica.EventDrop:
		c.w.note("%s drops surplus %s", n.Name, e.Space)
		c.checkDrop(n, e)
	case replica.EventLeft:
		c.w.note("%s leaves %s", n.Name, e.Space)
		c.leaving[hostSpace{n, e.Space}] = true
	case replica.EventUnreliable, replica.EventReliable:
		c.w.note("%s: audit of %s, reliable = %v", n.Name, c.w.byID[e.Node].Name, e.Kind == replica.EventReliable)
	}
}

// mayStore перевіряє INV-5 за власним обліком згод.
func (c *Checker) mayStore(n *Node, g *core.Graph) bool {
	if c.bad[n][g.Space()] {
		return false
	}
	return slices.ContainsFunc(c.consents[n], func(x consent) bool {
		expires := int64(x.grant.Expires)
		return !x.ended && x.grant.Covers(g.Space(), g.Manifest().Owner) && (expires == 0 || c.w.now.Unix() < expires)
	})
}

// checkDrop перевіряє INV-6.
func (c *Checker) checkDrop(n *Node, e replica.Event) {
	g := n.Host().Space(e.Space).Graph()
	var pool []net.NodeID
	for _, grant := range g.Pool() {
		pool = append(pool, grant.Host())
	}
	ranked := replica.Rank(e.Space, pool)
	if st, _ := n.Host().Status(e.Space); slices.Contains(st.Active, n.ID) {
		c.fail("INV-6", "%s drops the space while active", n.Name)
	}
	if i := slices.Index(ranked, n.ID); i >= 0 && !e.Unfit {
		ranked = ranked[:i]
	}
	holders := map[net.NodeID]bool{}
	for _, id := range e.Hosts {
		h := c.w.byID[id]
		if !slices.Contains(ranked, id) {
			c.fail("INV-6", "%s relies on %s, which does not outrank it", n.Name, h.Name)
			continue
		}
		wipedMeanwhile := !h.wipedAt.IsZero() && !h.wipedAt.Before(e.Since)
		for _, op := range g.Since(0) {
			if !h.Disk.Has(e.Space, op) && !wipedMeanwhile {
				c.fail("INV-6", "%s drops the space but %s lacks %s", n.Name, h.Name, op)
				return
			}
		}
		holders[id] = true
	}
	if len(holders) < int(g.Manifest().R) {
		c.fail("INV-6", "%s drops the space with %d confirmations", n.Name, len(holders))
	}
}

// sent бачить кожне надіслане повідомлення.
func (c *Checker) sent(n *Node, m net.Message) {
	if offer, ok := m.(*net.Offer); ok && len(offer.Grant) > 0 {
		// Згода, яку хост дав сам (HOST-7).
		if g, err := core.DecodeGrant(offer.Grant); err == nil {
			c.consents[n] = append(c.consents[n], consent{grant: g})
		}
		return
	}
	if offer, ok := m.(*net.OfferVia); ok && offer.Host == n.ID {
		if g, err := core.DecodeGrant(offer.Grant); err == nil {
			c.consents[n] = append(c.consents[n], consent{grant: g})
		}
		return
	}
	rec, ok := m.(*net.Receipt)
	if !ok || n.Host() == nil {
		return // зловмисник може брехати скільки завгодно
	}
	r, err := core.DecodeReceipt(rec.Raw)
	if err != nil {
		c.fail("REP-4", "%s sent a bad receipt: %v", n.Name, err)
		return
	}
	at := ref{r.Space, r.Op}
	if !n.Disk.Has(r.Space, r.Op) {
		c.fail("REP-4", "%s sent a receipt for %s before fsync", n.Name, r.Op)
	}
	n.receipts[at] = true
}

// restarted перевіряє INV-2 після запуску.
func (c *Checker) restarted(n *Node) {
	h := n.Host()
	if h == nil {
		return
	}
	for r := range n.receipts {
		sp := h.Space(r.space)
		if sp == nil || !sp.Graph().Has(r.op) {
			c.fail("INV-2", "%s restarted without %s it gave a receipt for", n.Name, r.op)
			return
		}
	}
}

// stored і removed бачать кожну зміну диска.
func (c *Checker) stored(n *Node, r ref) {
	if n.Consents != nil {
		c.copies[r]++
		delete(c.leaving, hostSpace{n, r.space})
	}
}

func (c *Checker) removed(n *Node, r ref, disk bool) {
	if n.Consents == nil {
		return
	}
	c.copies[r]--
	if _, saved := c.saved[r]; saved && c.copies[r] == 0 && !disk && !c.leaving[hostSpace{n, r.space}] {
		c.fail("INV-1", "%s dropped the last copy of %s", n.Name, r.op)
	}
}

// step перевіряє INV-3 для графів, які щойно змінилися.
func (c *Checker) step() {
	for i, at := range c.changed {
		if slices.Contains(c.changed[:i], at) {
			continue
		}
		c.checkState(at)
	}
	c.changed = c.changed[:0]
}

func (c *Checker) checkState(at hostSpace) {
	var g *core.Graph
	switch p := at.n.proc.(type) {
	case *replica.Host:
		if sp := p.Space(at.space); sp != nil {
			g = sp.Graph()
		}
	case *replica.Client:
		g = p.Space(at.space).Graph()
	}
	if g == nil {
		return
	}
	var set [32]byte // XOR усіх OpID не залежить від порядку
	for _, id := range g.Since(0) {
		for i := range set {
			set[i] ^= id[i]
		}
	}
	h := sha256.New()
	for _, ids := range [][]core.ID{g.Order(), g.Effective(), g.Heads()} {
		fmt.Fprintf(h, "%d,", len(ids))
		for _, id := range ids {
			h.Write(id[:])
		}
	}
	for _, n := range c.w.nodes {
		// Клієнти без ролі не враховуються, щоб поява нового не змінила стану.
		if n.author != nil && g.Role(n.Author()) != core.RoleNone {
			fmt.Fprintf(h, "%s=%s,", n.Name, g.Role(n.Author()))
		}
	}
	for _, grant := range g.Pool() {
		id := grant.ID()
		h.Write(id[:])
	}
	state := [32]byte(h.Sum(nil))
	if before, ok := c.states[set]; ok && before != state {
		c.fail("INV-3", "%s has the same operations as another node but a different state", at.n.Name)
	}
	c.states[set] = state
}
