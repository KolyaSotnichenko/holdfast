package core

import (
	"container/heap"
	"errors"
	"fmt"
	"maps"
	"slices"
)

// Limits обмежує пам'ять для операцій із невідомими батьками (OP-4). Коли ліміт
// вичерпано, найстарішу операцію викидаємо. Її можна додати знову пізніше.
type Limits struct {
	PendingOps   int
	PendingBytes int
}

// DefaultLimits діють для нульових полів Limits.
var DefaultLimits = Limits{PendingOps: 1024, PendingBytes: 16 << 20}

// Status каже, що Graph.Add зробив з операцією.
type Status int

const (
	StatusRejected Status = iota // невалідна, див. помилку
	StatusAccepted               // валідна, тепер у графі
	StatusKnown                  // уже була в графі
	StatusPending                // чекає на невідомих батьків
)

// Rejection це операція, яка чекала й виявилася невалідною.
type Rejection struct {
	ID  ID
	Err error
}

// Result описує всі наслідки одного виклику Graph.Add.
type Result struct {
	Status Status
	// Accepted: операції, які потрапили до графа, спершу батьки. Серед них
	// можуть бути ті, що чекали.
	Accepted []ID
	// Missing: батьки, яких треба запитати. Лише для StatusPending.
	Missing []ID
	// Rejected: операції, які чекали й виявилися невалідними.
	Rejected []Rejection
	// Evicted: операції, які викинуто з буфера через Limits.
	Evicted []ID
}

// maxRejected: скільки відхилених ID пам'ятає граф. Це лише економить роботу:
// діти забутої операції чекатимуть, а не будуть відхилені одразу, але прийнято їх
// не буде в жодному разі.
const maxRejected = 1024

// node це операція в графі. На вузли посилаємося за індексом у Graph.nodes, де
// батьки завжди стоять перед дітьми.
type node struct {
	op       *Op
	parents  []int
	children []int
	before   *aclSet // acl-операції серед предків
	after    *aclSet // те саме й ця операція, якщо вона acl

	rulesAfter *ruleSet // операції rules серед предків і ця, якщо вона rules
}

// waiting це операція з невідомими батьками.
type waiting struct {
	op      *Op
	missing int // скількох батьків немає в графі
}

// Graph зберігає валідні операції одного простору. Одночасний доступ із кількох
// горутин не дозволено.
type Graph struct {
	space    ID
	manifest Manifest
	limits   Limits
	engine   RulesEngine

	nodes []node
	index map[ID]int

	pending      map[ID]*waiting
	pendingQueue []ID        // спершу найстаріші
	pendingBytes int         // сумарний розмір кодувань
	waitingFor   map[ID][]ID // невідомий батько і діти, що на нього чекають

	joins map[PublicKey]int // операції join кожного ключа запрошення, разом із буфером

	hostsOps []int    // усі операції hosts
	pool     []*Grant // чинний пул (HOST-3a)

	rejected      map[ID]error
	rejectedQueue []ID // спершу найстаріші
}

// NewGraph починає простір з операції genesis. Якщо engine це nil, вузол не вміє
// виконувати правила й відхиляє операції, яким вони потрібні.
func NewGraph(genesis *Op, limits Limits, engine RulesEngine) (*Graph, error) {
	if genesis.Kind() != KindGenesis {
		return nil, fmt.Errorf("%w: %s is not a genesis operation", ErrBadKind, genesis.Kind())
	}
	if limits.PendingOps == 0 {
		limits.PendingOps = DefaultLimits.PendingOps
	}
	if limits.PendingBytes == 0 {
		limits.PendingBytes = DefaultLimits.PendingBytes
	}
	none := &aclSet{}
	return &Graph{
		space:      genesis.ID(),
		manifest:   *genesis.manifest,
		limits:     limits,
		engine:     engine,
		nodes:      []node{{op: genesis, before: none, after: none, rulesAfter: &ruleSet{}}},
		index:      map[ID]int{genesis.ID(): 0},
		pending:    map[ID]*waiting{},
		joins:      map[PublicKey]int{},
		waitingFor: map[ID][]ID{},
		rejected:   map[ID]error{},
	}, nil
}

// Space повертає ID простору.
func (g *Graph) Space() ID { return g.space }

// Has каже, чи є в графі валідна операція з таким ID.
func (g *Graph) Has(id ID) bool {
	_, ok := g.index[id]
	return ok
}

// Len повертає кількість операцій у графі.
func (g *Graph) Len() int { return len(g.nodes) }

// Add перевіряє op за її предками й додає до графа. Помилка є тоді й лише тоді,
// коли Status дорівнює StatusRejected.
//
// Які операції опиняться в графі, не залежить від порядку викликів, якщо
// викинуті з буфера операції додати знову (OP-5).
func (g *Graph) Add(op *Op) (Result, error) {
	id := op.ID()
	if g.Has(id) {
		return Result{Status: StatusKnown}, nil
	}
	if w := g.pending[id]; w != nil {
		return Result{Status: StatusPending, Missing: g.missing(op)}, nil
	}
	var res Result
	if op.Space() != g.space {
		err := fmt.Errorf("%w: %s", ErrWrongSpace, op.Space())
		g.reject(id, err, &res)
		return res, err
	}
	unknown := 0
	for _, p := range op.body.Parents {
		if cause := g.rejected[p]; cause != nil {
			err := invalidParent(p, cause)
			g.reject(id, err, &res)
			return res, err
		}
		if !g.Has(p) {
			unknown++
		}
	}
	if unknown > 0 {
		g.wait(op, unknown, &res)
		res.Status, res.Missing = StatusPending, g.missing(op)
		return res, nil
	}
	if err := g.insert(op); err != nil {
		g.reject(id, err, &res)
		return res, err
	}
	res.Status = StatusAccepted
	g.release(id, &res)
	return res, nil
}

func invalidParent(parent ID, cause error) error {
	// Лишаємо тільки першопричину, щоб довгі ланцюги не вкладали помилки.
	if errors.Is(cause, ErrInvalidParent) {
		return cause
	}
	return fmt.Errorf("%w %s: %w", ErrInvalidParent, parent, cause)
}

// missing повертає батьків op, яких немає ні в графі, ні в буфері.
func (g *Graph) missing(op *Op) []ID {
	var ids []ID
	for _, p := range op.body.Parents {
		if !g.Has(p) && g.pending[p] == nil {
			ids = append(ids, p)
		}
	}
	return ids
}

// wait кладе op у буфер і звільняє місце, викидаючи найстаріші операції.
func (g *Graph) wait(op *Op, unknown int, res *Result) {
	for len(g.pendingQueue) > 0 &&
		(len(g.pendingQueue) >= g.limits.PendingOps || g.pendingBytes+len(op.raw) > g.limits.PendingBytes) {
		oldest := g.pendingQueue[0]
		g.unwait(oldest)
		res.Evicted = append(res.Evicted, oldest)
	}
	id := op.ID()
	g.pending[id] = &waiting{op: op, missing: unknown}
	g.pendingQueue = append(g.pendingQueue, id)
	g.pendingBytes += len(op.raw)
	if op.join != nil {
		g.joins[op.author]++
	}
	for _, p := range op.body.Parents {
		if !g.Has(p) {
			g.waitingFor[p] = append(g.waitingFor[p], id)
		}
	}
}

// unwait прибирає операцію з буфера. Ті, що чекають на неї, лишаються.
func (g *Graph) unwait(id ID) {
	op := g.pending[id].op
	delete(g.pending, id)
	i := slices.Index(g.pendingQueue, id)
	g.pendingQueue = slices.Delete(g.pendingQueue, i, i+1)
	g.pendingBytes -= len(op.raw)
	if op.join != nil {
		if g.joins[op.author]--; g.joins[op.author] == 0 {
			delete(g.joins, op.author)
		}
	}
	for _, p := range op.body.Parents {
		children := g.waitingFor[p]
		if i := slices.Index(children, id); i >= 0 {
			children = slices.Delete(children, i, i+1)
		}
		if len(children) == 0 {
			delete(g.waitingFor, p)
		} else {
			g.waitingFor[p] = children
		}
	}
}

// release фіксує, що id прийнято, і пробує все, що на неї чекало.
func (g *Graph) release(id ID, res *Result) {
	res.Accepted = append(res.Accepted, id)
	for ready := []ID{id}; len(ready) > 0; ready = ready[1:] {
		children := g.waitingFor[ready[0]]
		delete(g.waitingFor, ready[0])
		for _, child := range children {
			w := g.pending[child]
			if w == nil {
				continue // щойно викинута разом із відхиленим предком
			}
			if w.missing--; w.missing > 0 {
				continue
			}
			g.unwait(child)
			if err := g.insert(w.op); err != nil {
				res.Rejected = append(res.Rejected, Rejection{child, err})
				g.reject(child, err, res)
				continue
			}
			res.Accepted = append(res.Accepted, child)
			ready = append(ready, child)
		}
	}
}

// reject запам'ятовує, що id невалідна, і викидає з буфера всіх її нащадків.
func (g *Graph) reject(id ID, cause error, res *Result) {
	g.remember(id, cause)
	for bad := []Rejection{{id, cause}}; len(bad) > 0; bad = bad[1:] {
		for _, child := range slices.Clone(g.waitingFor[bad[0].ID]) {
			r := Rejection{child, invalidParent(bad[0].ID, bad[0].Err)}
			g.unwait(child)
			g.remember(child, r.Err)
			res.Rejected = append(res.Rejected, r)
			bad = append(bad, r)
		}
	}
}

func (g *Graph) remember(id ID, cause error) {
	if g.rejected[id] != nil {
		return
	}
	if len(g.rejectedQueue) == maxRejected {
		delete(g.rejected, g.rejectedQueue[0])
		g.rejectedQueue = g.rejectedQueue[1:]
	}
	g.rejected[id] = cause
	g.rejectedQueue = append(g.rejectedQueue, id)
}

// insert додає операцію, всі батьки якої вже в графі, якщо її автор мав на це
// право.
func (g *Graph) insert(op *Op) error {
	n := node{op: op, parents: make([]int, len(op.body.Parents))}
	sets := make([]*aclSet, len(n.parents))
	rules := make([]*ruleSet, len(n.parents))
	for i, p := range op.body.Parents {
		n.parents[i] = g.index[p]
		sets[i], rules[i] = g.nodes[n.parents[i]].after, g.nodes[n.parents[i]].rulesAfter
	}
	n.before = unionACL(sets)
	if err := g.authorize(op, n.before); err != nil {
		return err
	}
	if err := g.checkForm(op); err != nil {
		return err
	}
	n.rulesAfter = g.unionRules(rules)
	switch op.Kind() {
	case KindRules:
		if err := g.checkRules(op, n.rulesAfter); err != nil {
			return err
		}
	case KindData:
		if err := g.applyRules(op, n.rulesAfter, g.standingIn(n.before, op.author)); err != nil {
			return err
		}
	}
	self := len(g.nodes)
	if op.rules != nil {
		// Ця операція посилається на всі попередні, тож у порядку вона остання.
		n.rulesAfter = &ruleSet{append(slices.Clone(n.rulesAfter.ops), self), self}
	}
	n.after = n.before
	if op.acl != nil {
		// self поки що найбільший індекс, тож множина лишається відсортованою.
		n.after = &aclSet{ops: append(slices.Clone(n.before.ops), self)}
	}
	g.nodes = append(g.nodes, n)
	g.index[op.ID()] = self
	for _, p := range n.parents {
		g.nodes[p].children = append(g.nodes[p].children, self)
	}
	if op.join != nil {
		g.joins[op.author]++
	}
	if op.grants != nil {
		g.updatePool(self)
	}
	return nil
}

// updatePool обирає останню операцію hosts у порядку OP-6. Нові операції не
// змінюють відносного порядку старих, тому перераховуємо лише після нової hosts.
func (g *Graph) updatePool(added int) {
	g.hostsOps = append(g.hostsOps, added)
	for _, i := range g.canonical(slices.Collect(maps.Keys(g.withAncestors(g.hostsOps)))) {
		if grants := g.nodes[i].op.grants; grants != nil {
			g.pool = grants
		}
	}
}

// Pool повертає згоди хостів чинного пулу за зростанням ключа хоста. Порожній,
// доки власник не створив операцію hosts.
func (g *Graph) Pool() []*Grant { return slices.Clone(g.pool) }

// Manifest повертає маніфест простору.
func (g *Graph) Manifest() Manifest { return g.manifest }

// PendingBytes повертає розмір операцій, які чекають на батьків.
func (g *Graph) PendingBytes() int { return g.pendingBytes }

// Get повертає операцію графа або nil.
func (g *Graph) Get(id ID) *Op {
	if i, ok := g.index[id]; ok {
		return g.nodes[i].op
	}
	return nil
}

// Since повертає ID операцій, починаючи з n-ї прийнятої. Батьки завжди стоять
// перед дітьми. Since(0) повертає всі.
func (g *Graph) Since(n int) []ID {
	ids := make([]ID, 0, max(0, len(g.nodes)-n))
	for i := n; i < len(g.nodes); i++ {
		ids = append(ids, g.nodes[i].op.id)
	}
	return ids
}

// Page повертає операції, які не є ні головами have, ні їхніми предками, батьки
// перед дітьми, доки сума кодувань не перевищить limit байтів (SYNC-1). Одну
// операцію повертає завжди. more каже, що це не всі. Невідомі голови не
// враховуються.
func (g *Graph) Page(have []ID, limit int) (ops []*Op, more bool) {
	var known []int
	for _, id := range have {
		if i, ok := g.index[id]; ok {
			known = append(known, i)
		}
	}
	skip := make([]bool, len(g.nodes))
	for i := range g.withAncestors(known) {
		skip[i] = true
	}
	size := 0
	for i, n := range g.nodes {
		if skip[i] {
			continue
		}
		if size += len(n.op.raw); size > limit && len(ops) > 0 {
			return ops, true
		}
		ops = append(ops, n.op)
	}
	return ops, false
}

// Ancestors повертає ID відомих операцій із heads та всіх їхніх предків.
func (g *Graph) Ancestors(heads []ID) []ID {
	var known []int
	for _, id := range heads {
		if i, ok := g.index[id]; ok {
			known = append(known, i)
		}
	}
	nodes := slices.Sorted(maps.Keys(g.withAncestors(known)))
	ids := make([]ID, len(nodes))
	for i, n := range nodes {
		ids[i] = g.nodes[n].op.id
	}
	return ids
}

// Heads повертає відсортовані операції без дітей.
func (g *Graph) Heads() []ID {
	var ids []ID
	for _, n := range g.nodes {
		if len(n.children) == 0 {
			ids = append(ids, n.op.ID())
		}
	}
	slices.SortFunc(ids, ID.Compare)
	return ids
}

// Order повертає всі операції в канонічному порядку (OP-6).
func (g *Graph) Order() []ID {
	ids := make([]ID, 0, len(g.nodes))
	for _, i := range g.canonicalAll() {
		ids = append(ids, g.nodes[i].op.ID())
	}
	return ids
}

func (g *Graph) canonicalAll() []int {
	all := make([]int, len(g.nodes))
	for i := range all {
		all[i] = i
	}
	return g.canonical(all)
}

// canonical сортує вузли в канонічному порядку. Разом із кожним вузлом у set
// мають бути його батьки. У всіх таких множинах дві операції стоять в однаковому
// відносному порядку, бо вибір між ними залежить лише від їхніх предків.
func (g *Graph) canonical(set []int) []int {
	in := make(map[int]int, len(set)) // вузол і скільки його батьків ще не розставлено
	ready := &byID{g: g}
	for _, i := range set {
		in[i] = len(g.nodes[i].parents)
		if in[i] == 0 {
			ready.nodes = append(ready.nodes, i)
		}
	}
	heap.Init(ready)
	out := make([]int, 0, len(set))
	for ready.Len() > 0 {
		i := heap.Pop(ready).(int)
		out = append(out, i)
		for _, c := range g.nodes[i].children {
			if left, ok := in[c]; ok {
				in[c] = left - 1
				if left == 1 {
					heap.Push(ready, c)
				}
			}
		}
	}
	return out
}

// byID це купа вузлів, нагорі якої найменший OpID.
type byID struct {
	g     *Graph
	nodes []int
}

func (h *byID) Len() int { return len(h.nodes) }
func (h *byID) Less(i, j int) bool {
	return h.g.nodes[h.nodes[i]].op.id.Compare(h.g.nodes[h.nodes[j]].op.id) < 0
}
func (h *byID) Swap(i, j int) { h.nodes[i], h.nodes[j] = h.nodes[j], h.nodes[i] }
func (h *byID) Push(x any)    { h.nodes = append(h.nodes, x.(int)) }
func (h *byID) Pop() any {
	last := h.nodes[len(h.nodes)-1]
	h.nodes = h.nodes[:len(h.nodes)-1]
	return last
}
