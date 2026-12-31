package core

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"slices"

	"github.com/KolyaSotnichenko/holdfast/internal/cbor"
)

// rulesVersion це версія правил виконання модуля: дозволених інструкцій, їхніх цін і
// меж (RULE-1a). Змінити їх можна лише разом із версією, бо від них залежить
// валідність операцій.
const rulesVersion = 1

var (
	// ErrBadRules: неправильний payload операції rules або сам модуль.
	ErrBadRules = errors.New("core: bad rules")
	// ErrRejected: операцію відхилили правила застосунку.
	ErrRejected = errors.New("core: rejected by the space rules")
)

// RulesEngine виконує модулі правил (розділ 7 SPEC). Відповіді мають залежати лише від
// аргументів. Якщо виконати модуль завадив сам вузол, а не модуль, engine має
// зупинити вузол, а не повертати помилку (RULE-4b).
type RulesEngine interface {
	// Check каже, чи можна взяти модуль за правила (RULE-3a).
	Check(module []byte) error
	// Validate повертає nil, якщо модуль приймає вхід. id це SHA-256 модуля.
	Validate(id ID, module, input []byte) error
}

// EncodeRules повертає payload операції rules. Порожній модуль вимикає правила.
func EncodeRules(module []byte) []byte {
	b := cbor.AppendHead(nil, cbor.MajorMap, 2)
	b = cbor.AppendHead(cbor.AppendText(b, "v"), cbor.MajorUint, rulesVersion)
	return cbor.AppendBytes(cbor.AppendText(b, "module"), module)
}

// RulesID повертає ідентифікатор модуля для маніфесту (RULE-1).
func RulesID(module []byte) ID { return sha256.Sum256(module) }

// ruleModule це розібраний payload операції rules.
type ruleModule struct {
	id   ID
	code []byte // порожній: правил немає
}

func decodeRules(raw []byte) (*ruleModule, error) {
	r := cbor.NewReader(raw)
	if n := r.Head(cbor.MajorMap); r.Err() == nil && n != 2 {
		r.Malformed("%d fields", n)
	}
	r.Key("v")
	if v := r.Head(cbor.MajorUint); r.Err() == nil && v != rulesVersion {
		return nil, fmt.Errorf("%w: version %d", ErrBadRules, v)
	}
	r.Key("module")
	code := r.Bytes()
	if err := r.Done(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBadRules, err)
	}
	return &ruleModule{RulesID(code), code}, nil
}

// ruleSet це незмінна множина операцій rules серед предків: відсортовані індекси
// вузлів. Вузли між двома такими операціями ділять одну множину.
type ruleSet struct {
	ops  []int
	last int // остання в порядку OP-6, має сенс, якщо ops не порожній
}

// unionRules повертає об'єднання множин і, якщо може, використовує одну з них.
func (g *Graph) unionRules(sets []*ruleSet) *ruleSet {
	largest := slices.MaxFunc(sets, func(a, b *ruleSet) int { return len(a.ops) - len(b.ops) })
	ops := slices.Clone(largest.ops)
	for _, s := range sets {
		ops = append(ops, s.ops...)
	}
	slices.Sort(ops)
	if ops = slices.Compact(ops); len(ops) == len(largest.ops) {
		return largest
	}
	return &ruleSet{ops, g.lastOf(ops)}
}

// lastOf повертає останню в порядку OP-6 із заданих операцій.
func (g *Graph) lastOf(ops []int) (last int) {
	var set []int
	for i := range g.withAncestors(ops) {
		set = append(set, i)
	}
	for _, i := range g.canonical(set) {
		if slices.Contains(ops, i) {
			last = i
		}
	}
	return last
}

// checkRules перевіряє нову операцію rules (RULE-1a, RULE-1b).
func (g *Graph) checkRules(op *Op, before *ruleSet) error {
	if first := g.manifest.Rules; first != nil && len(before.ops) == 0 && op.rules.id != *first {
		return fmt.Errorf("%w: the manifest names another first module", ErrBadRules)
	}
	if len(op.rules.code) == 0 {
		return nil
	}
	if g.engine == nil {
		return fmt.Errorf("%w: this node cannot run rules", ErrBadRules)
	}
	if err := g.engine.Check(op.rules.code); err != nil {
		return fmt.Errorf("%w: %w", ErrBadRules, err)
	}
	return nil
}

// applyRules перевіряє операцію data чинними для неї правилами (RULE-1b, RULE-2b).
func (g *Graph) applyRules(op *Op, before *ruleSet, author standing) error {
	if len(before.ops) == 0 {
		if g.manifest.Rules != nil {
			return fmt.Errorf("%w: the module from the manifest is not published yet", ErrRejected)
		}
		return nil
	}
	rules := g.nodes[before.last].op.rules
	if len(rules.code) == 0 {
		return nil
	}
	if err := g.engine.Validate(rules.id, rules.code, g.ruleInput(op, author.role)); err != nil {
		return fmt.Errorf("%w: %w", ErrRejected, err)
	}
	return nil
}

var ruleKinds = []Kind{KindGenesis, KindData, KindACL, KindHosts, KindRules, KindJoin, KindKeys}

// ruleRoles це номери ролей у вході модуля. Вони не змінюються, тому нові ролі йдуть
// наприкінці, а не за старшинством.
var ruleRoles = []Role{RoleNone, RoleReader, RoleWriter, RoleAdmin, RoleOwner, RoleGuest}

// ruleInput кодує вхід модуля (RULE-2a). Батьки op уже в графі.
func (g *Graph) ruleInput(op *Op, role Role) []byte {
	u32 := binary.LittleEndian.AppendUint32
	b := u32(nil, 1)
	b = u32(b, uint32(slices.Index(ruleRoles, role)))
	b = append(b, op.author[:]...)
	b = append(b, op.id[:]...)
	b = u32(b, uint32(len(op.body.Parents)))
	b = u32(b, uint32(len(op.body.Payload)))
	for _, id := range op.body.Parents {
		p := g.nodes[g.index[id]].op
		b = append(b, p.id[:]...)
		b = append(b, p.author[:]...)
		b = u32(b, uint32(slices.Index(ruleKinds, p.Kind())))
		b = u32(b, uint32(len(p.body.Payload)))
	}
	return append(b, op.body.Payload...)
}

// Rules повертає модуль, який діятиме для операції поверх усіх голів графа, або nil.
func (g *Graph) Rules() []byte {
	var sets []*ruleSet
	for _, n := range g.nodes {
		if len(n.children) == 0 {
			sets = append(sets, n.rulesAfter)
		}
	}
	all := g.unionRules(sets)
	if len(all.ops) == 0 {
		return nil
	}
	return slices.Clone(g.nodes[all.last].op.rules.code)
}
