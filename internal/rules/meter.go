// Package rules виконує модулі правил (розділ 7 SPEC). Перед запуском модуль
// перевіряють і переписують: Meter вставляє лічильники палива й стека, тому
// результат не залежить від швидкості вузла (RULE-4a, D-31). Сам запуск роблять
// wazero на сервері й рушій браузера.
//
// Усе в цьому файлі є частиною формату: інша ціна чи межа змінює валідність операцій.
package rules

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"unicode/utf8"
)

// Межі версії 1 (RULE-3a, RULE-4).
const (
	Fuel     = 10_000_000
	Stack    = 8192
	MaxPages = 256 // по 64 КіБ
	MaxInput = 512 << 10

	maxFuncs    = 4096
	maxLocals   = 1024 // разом із параметрами
	maxNesting  = 256
	maxBody     = 64 << 10
	maxTable    = 4096
	frameCost   = 8
	segmentCost = 5 // сам лічильник теж коштує часу
	growCost    = 10_000
	bulkPerFuel = 3 // зсув: 8 байтів за одиницю
)

// Назви, які має експортувати модуль (RULE-2).
const (
	ExportMemory   = "memory"
	ExportAlloc    = "alloc"
	ExportValidate = "validate"
)

// ExportOOM це глобальна змінна, яку додає Meter. Якщо вона не нуль, пам'яті
// забракло самому вузлу, і вердикту немає (RULE-4b).
const ExportOOM = "holdfast.oom"

var (
	// ErrModule: модуль не можна взяти за правила (RULE-3a).
	ErrModule = errors.New("rules: bad module")
	// ErrTrap: модуль зупинився, не давши відповіді.
	ErrTrap = errors.New("rules: module trapped")
	// ErrVerdict: модуль відхилив операцію.
	ErrVerdict = errors.New("rules: rejected with code")
)

const (
	tI32 = 0x7f
	tI64 = 0x7e
)

// Секції WebAssembly.
const (
	secCustom = iota
	secType
	secImport
	secFunction
	secTable
	secMemory
	secGlobal
	secExport
	secStart
	secElement
	secCode
	secData
	secDataCount
)

// Інструкції, які Meter вставляє або обробляє окремо.
const (
	opUnreachable  = 0x00
	opBlock        = 0x02
	opLoop         = 0x03
	opIf           = 0x04
	opElse         = 0x05
	opEnd          = 0x0b
	opBr           = 0x0c
	opBrIf         = 0x0d
	opBrTable      = 0x0e
	opReturn       = 0x0f
	opCall         = 0x10
	opCallIndirect = 0x11
	opLocalGet     = 0x20
	opLocalSet     = 0x21
	opGlobalGet    = 0x23
	opGlobalSet    = 0x24
	opMemorySize   = 0x3f
	opMemoryGrow   = 0x40
	opI32Const     = 0x41
	opI64Const     = 0x42
	opI32Eq        = 0x46
	opI32GtU       = 0x4b
	opI64LtS       = 0x53
	opI32Add       = 0x6a
	opI32Sub       = 0x6b
	opI32ShrU      = 0x76
	opI64Sub       = 0x7d
	opI64ExtendU   = 0xad
	opPrefix       = 0xfc
	blockEmpty     = 0x40
)

// funcType це типи параметрів і результату, по байту на кожен.
type funcType struct{ params, result string }

// reader розбирає двійковий формат. Перша помилка зупиняє все через panic(fault),
// яку ловить Meter.
type reader struct{ b []byte }

type fault struct{ err error }

func fail(format string, args ...any) {
	panic(fault{fmt.Errorf("%w: %s", ErrModule, fmt.Sprintf(format, args...))})
}

func (r *reader) byte() byte {
	if len(r.b) == 0 {
		fail("unexpected end")
	}
	c := r.b[0]
	r.b = r.b[1:]
	return c
}

func (r *reader) take(n uint32) []byte {
	if uint64(n) > uint64(len(r.b)) {
		fail("unexpected end")
	}
	part := r.b[:n:n]
	r.b = r.b[n:]
	return part
}

// u32 читає беззнакове LEB128.
func (r *reader) u32() uint32 {
	var v uint64
	for shift := 0; ; shift += 7 {
		c := r.byte()
		v |= uint64(c&0x7f) << shift
		if c < 0x80 {
			if v > math.MaxUint32 {
				fail("integer too large")
			}
			return uint32(v)
		}
		if shift == 28 {
			fail("integer too long")
		}
	}
}

// signed копіює знакове LEB128 на bits бітів, перевіряючи його довжину.
func (r *reader) signed(bits int) (v int64) {
	for shift := 0; ; shift += 7 {
		c := r.byte()
		v |= int64(c&0x7f) << shift
		if left := bits - shift; left < 7 {
			// В останньому байті зайві біти мають повторювати знак.
			if top := int8(c<<1) >> left; c >= 0x80 || top != 0 && top != -1 {
				fail("integer too large")
			}
		}
		if c < 0x80 {
			if shift+7 < 64 && c&0x40 != 0 {
				v |= -1 << (shift + 7)
			}
			return v
		}
	}
}

// index читає номер, менший за n.
func (r *reader) index(what string, n int) uint32 {
	i := r.u32()
	if uint64(i) >= uint64(n) {
		fail("%s %d out of range", what, i)
	}
	return i
}

func (r *reader) valueType() byte {
	t := r.byte()
	if t != tI32 && t != tI64 {
		fail("value type 0x%02x is not allowed", t)
	}
	return t
}

func (r *reader) limits(what string, most uint32) (lo, hi uint32) {
	hi = most
	flag := r.byte()
	if flag > 1 {
		fail("%s limits 0x%02x are not allowed", what, flag)
	}
	lo = r.u32()
	if flag == 1 {
		declared := r.u32()
		if declared < lo {
			fail("%s maximum below minimum", what)
		}
		hi = min(hi, declared)
	}
	if lo > most {
		fail("%s of %d is too large", what, lo)
	}
	return lo, hi
}

// constant читає вираз ініціалізації: одне число.
func (r *reader) constant(t byte) int64 {
	op, bits := byte(opI32Const), 32
	if t == tI64 {
		op, bits = opI64Const, 64
	}
	if got := r.byte(); got != op {
		fail("initializer 0x%02x is not allowed", got)
	}
	v := r.signed(bits)
	if r.byte() != opEnd {
		fail("initializer is not a constant")
	}
	return v
}

func u32(b []byte, v uint32) []byte {
	for ; v >= 0x80; v >>= 7 {
		b = append(b, byte(v)|0x80)
	}
	return append(b, byte(v))
}

func s64(b []byte, v int64) []byte {
	for {
		c := byte(v) & 0x7f
		v >>= 7
		if v == 0 && c&0x40 == 0 || v == -1 && c&0x40 != 0 {
			return append(b, c)
		}
		b = append(b, c|0x80)
	}
}

func section(b []byte, id byte, body []byte) []byte {
	return append(u32(append(b, id), uint32(len(body))), body...)
}

// vector дописує елементи extra до вже закодованих items.
func vector(n int, items []byte, extra ...[]byte) []byte {
	b := append(u32(nil, uint32(n+len(extra))), items...)
	for _, e := range extra {
		b = append(b, e...)
	}
	return b
}

// module це те, що Meter знає про модуль, доки його переписує.
type module struct {
	types   []funcType
	funcs   []uint32 // тип кожної функції
	globals []bool   // чи змінна
	tables  int
	table   uint32 // розмір таблиці
	memory  int
	pages   uint32 // початковий розмір пам'яті
	maximum uint32
}

// Номери того, що додає Meter: одразу після власного вмісту модуля.
func (m *module) charge() uint32 { return uint32(len(m.funcs)) }
func (m *module) bulk() uint32   { return uint32(len(m.funcs)) + 1 }
func (m *module) grow() uint32   { return uint32(len(m.funcs)) + 2 }
func (m *module) fuel() uint32   { return uint32(len(m.globals)) }
func (m *module) stack() uint32  { return uint32(len(m.globals)) + 1 }
func (m *module) oom() uint32    { return uint32(len(m.globals)) + 2 }

// Meter перевіряє модуль за RULE-3a і повертає його з лічильниками. Типів операндів не
// перевіряє: це зробить рушій під час компіляції.
func Meter(code []byte) (out []byte, err error) {
	defer func() {
		if p := recover(); p != nil {
			f, ok := p.(fault)
			if !ok {
				panic(p)
			}
			out, err = nil, f.err
		}
	}()
	r := &reader{code}
	if string(r.take(8)) != "\x00asm\x01\x00\x00\x00" {
		fail("not a WebAssembly module")
	}
	m := &module{}
	out = append(out, code[:8]...)
	order := []byte{secType, secImport, secFunction, secTable, secMemory, secGlobal, secExport, secStart, secElement, secDataCount, secCode, secData}
	next := 0
	// Секції, які Meter доповнює, пише й тоді, коли в модулі їх немає.
	upTo := func(id int) {
		for ; next < id; next++ {
			switch order[next] {
			case secGlobal:
				out = m.rewriteGlobals(out, &reader{[]byte{0}})
			case secType, secFunction, secMemory, secExport, secCode:
				fail("section %d is missing", order[next])
			}
		}
	}
	for len(r.b) > 0 {
		id := r.byte()
		body := &reader{r.take(r.u32())}
		if id == secCustom {
			// Назви й інші примітки на роботу не впливають, але мають бути правильними.
			if !utf8.Valid(body.take(body.u32())) {
				fail("bad name")
			}
			continue
		}
		at := slices.Index(order, id)
		if at < next {
			fail("unexpected section %d", id)
		}
		upTo(at)
		next++
		switch id {
		case secType:
			out = m.rewriteTypes(out, body)
		case secImport:
			if body.u32() != 0 {
				fail("imports are not allowed")
			}
		case secFunction:
			out = m.rewriteFunctions(out, body)
		case secTable:
			out = m.copyTable(out, body)
		case secMemory:
			out = m.rewriteMemory(out, body)
		case secGlobal:
			out = m.rewriteGlobals(out, body)
		case secExport:
			out = m.rewriteExports(out, body)
		case secStart:
			f := body.index("function", len(m.funcs))
			if t := m.types[m.funcs[f]]; t != (funcType{}) {
				fail("start function has parameters or results")
			}
			out = section(out, secStart, u32(nil, f))
		case secElement:
			out = m.copyElements(out, body)
		case secDataCount:
			body.u32() // потрібна лише для memory.init, якої немає
		case secCode:
			out = m.rewriteCode(out, body)
		case secData:
			out = m.copyData(out, body)
		}
		if len(body.b) != 0 {
			fail("section %d has extra bytes", id)
		}
	}
	upTo(len(order))
	return out, nil
}

func (m *module) rewriteTypes(out []byte, r *reader) []byte {
	n := r.u32()
	start := r.b
	for range n {
		if r.byte() != 0x60 {
			fail("only function types are allowed")
		}
		var t funcType
		for _, list := range []*string{&t.params, &t.result} {
			var types []byte
			for range r.u32() {
				types = append(types, r.valueType())
			}
			*list = string(types)
		}
		if len(t.result) > 1 {
			fail("several results are not allowed")
		}
		m.types = append(m.types, t)
	}
	return section(out, secType, vector(len(m.types), start[:len(start)-len(r.b)],
		[]byte{0x60, 1, tI32, 0}, []byte{0x60, 1, tI32, 1, tI32}))
}

func (m *module) rewriteFunctions(out []byte, r *reader) []byte {
	n := r.u32()
	if n > maxFuncs {
		fail("%d functions", n)
	}
	var items []byte
	for range n {
		t := r.index("type", len(m.types))
		m.funcs = append(m.funcs, t)
		items = u32(items, t)
	}
	toVoid, toI32 := u32(nil, uint32(len(m.types))), u32(nil, uint32(len(m.types)+1))
	return section(out, secFunction, vector(len(m.funcs), items, toVoid, toI32, toI32))
}

func (m *module) copyTable(out []byte, r *reader) []byte {
	n := r.u32()
	if n > 1 {
		fail("%d tables", n)
	}
	if n == 0 {
		return out
	}
	if r.byte() != 0x70 {
		fail("only function tables are allowed")
	}
	lo, hi := r.limits("table", maxTable)
	m.tables, m.table = 1, lo
	return section(out, secTable, u32(u32([]byte{1, 0x70, 1}, lo), hi))
}

func (m *module) rewriteMemory(out []byte, r *reader) []byte {
	if n := r.u32(); n != 1 {
		fail("%d memories", n)
	}
	m.memory = 1
	m.pages, m.maximum = r.limits("memory", MaxPages)
	return section(out, secMemory, u32(u32([]byte{1, 1}, m.pages), m.maximum))
}

func (m *module) rewriteGlobals(out []byte, r *reader) []byte {
	n := r.u32()
	var items []byte
	for range n {
		t, mutable := r.valueType(), r.byte()
		if mutable > 1 {
			fail("bad global")
		}
		v := r.constant(t)
		op := byte(opI32Const)
		if t == tI64 {
			op = opI64Const
		}
		items = append(s64(append(items, t, mutable, op), v), opEnd)
		m.globals = append(m.globals, mutable == 1)
	}
	return section(out, secGlobal, vector(int(n), items,
		append(s64([]byte{tI64, 1, opI64Const}, Fuel), opEnd),
		[]byte{tI32, 1, opI32Const, 0, opEnd},
		[]byte{tI32, 1, opI32Const, 0, opEnd}))
}

func (m *module) rewriteExports(out []byte, r *reader) []byte {
	n := r.u32()
	start := r.b
	seen, have := map[string]byte{}, map[string]uint32{}
	for range n {
		raw := r.take(r.u32())
		name := string(raw)
		if _, dup := seen[name]; dup || !utf8.Valid(raw) || name == ExportOOM {
			fail("bad export name %q", name)
		}
		kind := r.byte()
		if kind > 3 {
			fail("bad export kind %d", kind)
		}
		have[name] = r.index("export", []int{len(m.funcs), m.tables, m.memory, len(m.globals)}[kind])
		seen[name] = kind
	}
	if kind, ok := seen[ExportMemory]; !ok || kind != 2 {
		fail("no exported memory")
	}
	for name, want := range map[string]funcType{ExportAlloc: {"\x7f", "\x7f"}, ExportValidate: {"\x7f\x7f", "\x7f"}} {
		if kind, ok := seen[name]; !ok || kind != 0 || m.types[m.funcs[have[name]]] != want {
			fail("no exported function %s with %d i32 parameters and an i32 result", name, len(want.params))
		}
	}
	oom := append(u32(nil, uint32(len(ExportOOM))), ExportOOM...)
	return section(out, secExport, vector(int(n), start[:len(start)-len(r.b)], u32(append(oom, 3), m.oom())))
}

func (m *module) copyElements(out []byte, r *reader) []byte {
	n := r.u32()
	start := r.b
	for range n {
		if r.u32() != 0 || m.tables == 0 {
			fail("only active elements are allowed")
		}
		offset := uint32(r.constant(tI32))
		count := r.u32()
		if uint64(offset)+uint64(count) > uint64(m.table) {
			fail("elements outside the table")
		}
		for range count {
			r.index("function", len(m.funcs))
		}
	}
	return section(out, secElement, vector(int(n), start[:len(start)-len(r.b)]))
}

func (m *module) copyData(out []byte, r *reader) []byte {
	n := r.u32()
	start := r.b
	for range n {
		if r.u32() != 0 {
			fail("only active data is allowed")
		}
		offset := uint32(r.constant(tI32))
		size := r.u32()
		r.take(size)
		if uint64(offset)+uint64(size) > uint64(m.pages)<<16 {
			fail("data outside the memory")
		}
	}
	return section(out, secData, vector(int(n), start[:len(start)-len(r.b)]))
}

func (m *module) rewriteCode(out []byte, r *reader) []byte {
	if n := r.u32(); uint64(n) != uint64(len(m.funcs)) {
		fail("%d bodies for %d functions", n, len(m.funcs))
	}
	var items []byte
	for i := range m.funcs {
		size := r.u32()
		if size > maxBody {
			fail("function %d is too long", i)
		}
		body := m.rewriteBody(m.types[m.funcs[i]], &reader{r.take(size)})
		items = append(u32(items, uint32(len(body))), body...)
	}
	sized := func(body []byte) []byte { return append(u32(nil, uint32(len(body))), body...) }
	return section(out, secCode, vector(len(m.funcs), items, sized(m.chargeBody()), sized(m.bulkBody()), sized(m.growBody())))
}

// spend знімає паливо, кількість якого (i64) лежить на стеку, і зупиняє модуль, якщо
// його забракло.
func (m *module) spend(b, amount []byte) []byte {
	b = u32(append(b, opGlobalGet), m.fuel())
	b = append(append(b, amount...), opI64Sub, opGlobalSet)
	b = u32(b, m.fuel())
	b = u32(append(b, opGlobalGet), m.fuel())
	return append(b, opI64Const, 0, opI64LtS, opIf, blockEmpty, opUnreachable, opEnd)
}

// chargeBody: (units i32).
func (m *module) chargeBody() []byte {
	return append(m.spend([]byte{0}, []byte{opLocalGet, 0, opI64ExtendU}), opEnd)
}

// bulkBody: (n i32) -> n. Оплачує memory.copy і memory.fill на n байтів.
func (m *module) bulkBody() []byte {
	b := m.spend([]byte{0}, []byte{opLocalGet, 0, opI32Const, bulkPerFuel, opI32ShrU, opI64ExtendU})
	return append(b, opLocalGet, 0, opEnd)
}

// growBody: (delta i32) -> i32. Робить те саме, що memory.grow, але відрізняє межу
// модуля від нестачі пам'яті у вузла.
func (m *module) growBody() []byte {
	b := m.spend([]byte{0}, s64([]byte{opI64Const}, growCost))
	b = s64(append(b, opLocalGet, 0, opI32Const), int64(m.maximum))
	b = append(b, opMemorySize, 0, opI32Sub, opI32GtU, opIf, blockEmpty, opI32Const, 0x7f, opReturn, opEnd)
	b = append(b, opLocalGet, 0, opMemoryGrow, 0, opLocalSet, 0)
	b = append(b, opLocalGet, 0, opI32Const, 0x7f, opI32Eq, opIf, blockEmpty, opI32Const, 1, opGlobalSet)
	b = append(u32(b, m.oom()), opUnreachable, opEnd)
	return append(b, opLocalGet, 0, opEnd)
}

// frame це один вкладений блок.
type frame struct {
	op     byte
	base   int // висота стека на вході
	result int
	dead   bool // код після безумовного переходу
}

// body переписує одну функцію.
type body struct {
	m      *module
	out    []byte
	seg    []byte // ділянка, за яку ще не заплачено
	cost   int
	ctrl   []frame
	height int
	peak   int
}

func (b *body) top() *frame { return &b.ctrl[len(b.ctrl)-1] }

func (b *body) pop(n int) {
	b.height -= n
	if f := b.top(); b.height < f.base {
		if !f.dead {
			fail("operand stack underflow")
		}
		b.height = f.base // у недосяжному коді операндів вистачає завжди
	}
}

func (b *body) push(n int) {
	b.height += n
	b.peak = max(b.peak, b.height)
}

func (b *body) effect(pop, push int) { b.pop(pop); b.push(push) }

// flush платить за ділянку й дописує її.
func (b *body) flush() {
	if b.cost > 0 {
		b.out = s64(append(b.out, opI32Const), segmentCost+int64(b.cost))
		b.out = u32(append(b.out, opCall), b.m.charge())
	}
	b.out = append(b.out, b.seg...)
	b.seg, b.cost = b.seg[:0], 0
}

// jump закінчує ділянку після безумовного переходу.
func (b *body) jump() {
	b.flush()
	f := b.top()
	b.height, f.dead = f.base, true
}

func (b *body) emit(raw ...byte) { b.seg = append(b.seg, raw...) }

func (b *body) label(r *reader) uint32 { return r.index("label", len(b.ctrl)) }

func (m *module) rewriteBody(t funcType, r *reader) []byte {
	start := r.b
	locals := uint64(len(t.params))
	for range r.u32() {
		locals += uint64(r.u32())
		r.valueType()
	}
	if locals > maxLocals {
		fail("%d local variables", locals)
	}
	header := start[:len(start)-len(r.b)]

	b := &body{m: m, ctrl: []frame{{op: opBlock, result: len(t.result)}}}
	for len(b.ctrl) > 0 {
		b.instruction(r)
	}
	if len(r.b) != 0 {
		fail("extra bytes after a function")
	}

	// Початкове тіло стає блоком, тому всі виходи з нього сходяться в одному місці,
	// де повертаємо стек.
	cost := int64(frameCost) + int64(locals) + int64(b.peak)
	out := s64(append(slices.Clone(header), opI32Const), cost)
	out = u32(append(out, opGlobalGet), m.stack())
	out = u32(append(out, opI32Add, opGlobalSet), m.stack())
	out = u32(append(out, opGlobalGet), m.stack())
	out = s64(append(out, opI32Const), Stack)
	out = append(out, opI32GtU, opIf, blockEmpty, opUnreachable, opEnd)
	result := byte(blockEmpty)
	if t.result != "" {
		result = t.result[0]
	}
	out = append(append(out, opBlock, result), b.out...)
	out = u32(append(out, opGlobalGet), m.stack())
	out = s64(append(out, opI32Const), cost)
	out = u32(append(out, opI32Sub, opGlobalSet), m.stack())
	return append(out, opEnd)
}

func (b *body) instruction(r *reader) {
	op := r.byte()
	b.cost++
	switch {
	case op == opBlock || op == opLoop || op == opIf:
		if op == opIf {
			b.pop(1)
		}
		bt := r.byte()
		if bt != blockEmpty && bt != tI32 && bt != tI64 {
			fail("block type 0x%02x is not allowed", bt)
		}
		f := frame{op: op, base: b.height}
		if bt != blockEmpty {
			f.result = 1
		}
		if b.ctrl = append(b.ctrl, f); len(b.ctrl) > maxNesting+1 {
			fail("blocks are nested too deep")
		}
		b.emit(op, bt)
		if op != opBlock {
			b.flush()
		}
	case op == opElse || op == opEnd:
		f := *b.top()
		b.pop(f.result)
		if b.height != f.base {
			fail("operands left at the end of a block")
		}
		b.emit(op)
		b.flush()
		if op == opElse {
			if f.op != opIf {
				fail("else without if")
			}
			*b.top() = frame{op: opElse, base: f.base, result: f.result}
			return
		}
		b.ctrl = b.ctrl[:len(b.ctrl)-1]
		b.push(f.result)
	case op == opUnreachable:
		b.emit(op)
		b.jump()
	case op == opBr:
		b.emit(op)
		b.seg = u32(b.seg, b.label(r))
		b.jump()
	case op == opBrIf:
		b.pop(1)
		b.emit(op)
		b.seg = u32(b.seg, b.label(r))
		b.flush()
	case op == opBrTable:
		b.pop(1)
		n := r.u32()
		b.emit(op)
		b.seg = u32(b.seg, n)
		for range uint64(n) + 1 {
			b.seg = u32(b.seg, b.label(r))
		}
		b.jump()
	case op == opReturn:
		b.emit(opBr)
		b.seg = u32(b.seg, uint32(len(b.ctrl)-1))
		b.jump()
	case op == opCall:
		f := r.index("function", len(b.m.funcs))
		t := b.m.types[b.m.funcs[f]]
		b.emit(op)
		b.seg = u32(b.seg, f)
		b.effect(len(t.params), len(t.result))
	case op == opCallIndirect:
		i := r.index("type", len(b.m.types))
		if r.u32() != 0 || b.m.tables == 0 {
			fail("no such table")
		}
		b.emit(op)
		b.seg = append(u32(b.seg, i), 0)
		b.effect(len(b.m.types[i].params)+1, len(b.m.types[i].result))
	case op == opGlobalGet || op == opGlobalSet:
		g := r.index("global", len(b.m.globals))
		b.emit(op)
		b.seg = u32(b.seg, g)
		if op == opGlobalGet {
			b.push(1)
		} else {
			b.pop(1)
		}
	case op >= opLocalGet && op <= 0x22:
		b.emit(op)
		b.seg = u32(b.seg, r.u32())
		switch op {
		case opLocalGet:
			b.push(1)
		case opLocalSet:
			b.pop(1)
		default: // local.tee
			b.effect(1, 1)
		}
	case op == 0x28 || op == 0x29 || op >= 0x2c && op <= 0x35, // load
		op == 0x36 || op == 0x37 || op >= 0x3a && op <= 0x3e: // store
		align := r.u32()
		if align > 3 {
			fail("bad alignment")
		}
		b.emit(op)
		b.seg = u32(u32(b.seg, align), r.u32())
		if op < 0x36 {
			b.effect(1, 1)
		} else {
			b.pop(2)
		}
	case op == opMemorySize:
		b.zero(r)
		b.emit(op, 0)
		b.push(1)
	case op == opMemoryGrow:
		b.zero(r)
		b.emit(opCall)
		b.seg = u32(b.seg, b.m.grow())
		b.effect(1, 1)
	case op == opI32Const || op == opI64Const:
		bits := 32
		if op == opI64Const {
			bits = 64
		}
		b.emit(op)
		b.seg = s64(b.seg, r.signed(bits))
		b.push(1)
	case op == opPrefix:
		sub := r.u32()
		if sub != 10 && sub != 11 {
			fail("instruction 0xfc %d is not allowed", sub)
		}
		for range 12 - sub { // copy називає пам'ять двічі
			b.zero(r)
		}
		b.emit(opCall)
		b.seg = u32(b.seg, b.m.bulk())
		b.emit(opPrefix, byte(sub))
		b.seg = append(b.seg, make([]byte, 12-sub)...)
		b.pop(3)
	default:
		pop, push, ok := plain(op)
		if !ok {
			fail("instruction 0x%02x is not allowed", op)
		}
		b.emit(op)
		b.effect(pop, push)
	}
}

// zero читає номер пам'яті, яка тут завжди одна.
func (b *body) zero(r *reader) {
	if r.byte() != 0 || b.m.memory == 0 {
		fail("no such memory")
	}
}

// plain описує інструкції без аргументів.
func plain(op byte) (pop, push int, ok bool) {
	switch {
	case op == 0x01: // nop
		return 0, 0, true
	case op == 0x1a: // drop
		return 1, 0, true
	case op == 0x1b: // select
		return 3, 1, true
	case op == 0x45, op == 0x50, // eqz
		op >= 0x67 && op <= 0x69, op >= 0x79 && op <= 0x7b, // clz, ctz, popcnt
		op == 0xa7, op == 0xac, op == 0xad, // wrap, extend
		op >= 0xc0 && op <= 0xc4: // розширення знака
		return 1, 1, true
	case op >= 0x46 && op <= 0x4f, op >= 0x51 && op <= 0x5a, // порівняння
		op >= 0x6a && op <= 0x78, op >= 0x7c && op <= 0x8a: // арифметика
		return 2, 1, true
	}
	return 0, 0, false
}
