package rules

import (
	"bytes"
	"encoding/binary"
	"errors"
	"os"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/tetratelabs/wazero"

	"github.com/KolyaSotnichenko/holdfast/internal/chat"
	"github.com/KolyaSotnichenko/holdfast/internal/core"
)

// parts описує невеликий модуль для тестів. Тип 0 це (i32) -> i32, тип 1 це
// (i32, i32) -> i32, тип 2 це () -> (). Функція 0 це alloc, 1 це validate.
type parts struct {
	alloc    string // тіла без локальних змінних і без кінцевого end
	validate string
	more     []string          // інші функції типу 0
	raw      map[byte]string   // замінити вміст секції
	add      map[byte]string   // додати секцію
	skip     map[byte]bool     // прибрати секцію
	locals   string            // оголошення локальних у validate, типово немає
	order    []byte            // інший порядок секцій
	custom   map[string]string // примітки на початку
}

const (
	accept = "\x41\x00"
	reject = "\x41\x07"
)

func sized(s string) string { return string(u32(nil, uint32(len(s)))) + s }

func (p parts) build() []byte {
	if p.alloc == "" {
		p.alloc = "\x41\x10" // адреса 16
	}
	if p.locals == "" {
		p.locals = "\x00"
	}
	funcs, bodies := "\x00\x01", sized("\x00"+p.alloc+"\x0b")+sized(p.locals+p.validate+"\x0b")
	for _, f := range p.more {
		funcs += "\x00"
		bodies += sized("\x00" + f + "\x0b")
	}
	count := string(u32(nil, uint32(2+len(p.more))))
	sections := map[byte]string{
		secType:     "\x03\x60\x01\x7f\x01\x7f\x60\x02\x7f\x7f\x01\x7f\x60\x00\x00",
		secFunction: count + funcs,
		secMemory:   "\x01\x00\x01",
		secExport:   "\x03" + sized("memory") + "\x02\x00" + sized("alloc") + "\x00\x00" + sized("validate") + "\x00\x01",
		secCode:     count + bodies,
	}
	for id, s := range p.add {
		sections[id] = s
	}
	for id, s := range p.raw {
		sections[id] = s
	}
	out := []byte("\x00asm\x01\x00\x00\x00")
	for name, s := range p.custom {
		out = section(out, secCustom, []byte(sized(name)+s))
	}
	order := p.order
	if order == nil {
		order = []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 12, 10, 11}
	}
	for _, id := range order {
		if s, ok := sections[id]; ok && !p.skip[id] {
			out = section(out, id, []byte(s))
		}
	}
	return out
}

// engines це інтерпретатор, з яким працює вузол, і компілятор wazero, якщо він є для
// цієї платформи: друга незалежна реалізація для звірки.
func engines(t testing.TB) map[string]*Engine {
	all := map[string]*Engine{"interpreter": newEngine(wazero.NewRuntimeConfigInterpreter())}
	if runtime.GOARCH == "amd64" || runtime.GOARCH == "arm64" {
		all["compiler"] = newEngine(wazero.NewRuntimeConfigCompiler())
	}
	for _, e := range all {
		t.Cleanup(func() { e.Close() })
	}
	return all
}

func run(e *Engine, module, input []byte) error {
	return e.Validate(core.RulesID(module), module, input)
}

func TestVerdicts(t *testing.T) {
	loop := "\x03\x40\x0c\x00\x0b"
	for _, tc := range []struct {
		name string
		p    parts
		want error
	}{
		{"accepts", parts{validate: accept}, nil},
		{"rejects", parts{validate: reject}, ErrVerdict},
		{"early return", parts{validate: accept + "\x0f" + reject}, nil},
		{"return from nested blocks", parts{validate: "\x02\x40\x03\x40" + accept + "\x0f\x0b\x0b" + reject}, nil},
		{"unreachable", parts{validate: "\x00"}, ErrTrap},
		{"division by zero", parts{validate: "\x41\x01\x41\x00\x6e"}, ErrTrap},
		{"outside the memory", parts{validate: "\x41\x7f\x28\x02\x00"}, ErrTrap},
		{"alloc points outside the memory", parts{alloc: "\x41\x7f", validate: accept}, ErrTrap},
		// T-RULE-2: нескінченні цикли й рекурсія зупиняються.
		{"endless loop", parts{validate: loop + accept}, ErrTrap},
		{"endless loop in alloc", parts{alloc: loop + "\x41\x00", validate: accept}, ErrTrap},
		{"endless loop in start", parts{validate: accept, add: map[byte]string{secStart: "\x02"},
			raw: map[byte]string{secFunction: "\x03\x00\x01\x02", secCode: "\x03" + sized("\x00\x41\x10\x0b") + sized("\x00"+accept+"\x0b") + sized("\x00"+loop+"\x0b")}}, ErrTrap},
		{"endless recursion", parts{validate: "\x20\x00\x20\x01\x10\x01"}, ErrTrap},
		{"endless loop through br_if", parts{validate: "\x03\x40\x41\x01\x0d\x00\x0b" + accept}, ErrTrap},
		{"endless loop through br_table", parts{validate: "\x03\x40\x41\x05\x0e\x01\x00\x00\x0b" + accept}, ErrTrap},
		{"grow within the limit", parts{validate: "\x41\xff\x01\x40\x00\x41\x01\x47"}, nil},
		{"grow past the limit is -1", parts{validate: "\x41\x80\x02\x40\x00\x41\x7f\x47"}, nil},
		{"grow by a negative number", parts{validate: "\x41\x7f\x40\x00\x41\x7f\x47"}, nil},
		{"fill is paid for", parts{validate: "\x41\xff\x01\x40\x00\x1a\x03\x40\x41\x00\x41\x00\x41\x80\x80\x80\x08\xfc\x0b\x00\x0c\x00\x0b" + accept}, ErrTrap},
		{"copy", parts{validate: "\x41\x00\x41\x10\x41\x04\xfc\x0a\x00\x00" + accept}, nil},
	} {
		for name, e := range engines(t) {
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				start := time.Now()
				if err := run(e, tc.p.build(), []byte("input")); !errors.Is(err, tc.want) {
					t.Errorf("got %v, want %v", err, tc.want)
				}
				if d := time.Since(start); d > 10*time.Second {
					t.Errorf("took %v", d)
				}
			})
		}
	}
}

// T-RULE-1 (RULE-3, RULE-3a): модуль не може ні попросити щось у вузла, ні вжити
// інструкцію, результат якої десь інший.
func TestRULE1ForbiddenModules(t *testing.T) {
	body := func(s string) parts { return parts{validate: s + accept} }
	add := func(id byte, s string) parts { return parts{validate: accept, add: map[byte]string{id: s}} }
	raw := func(id byte, s string) parts { return parts{validate: accept, raw: map[byte]string{id: s}} }
	exports := func(s string) parts { return raw(secExport, s) }
	mem, all, val := sized("memory")+"\x02\x00", sized("alloc")+"\x00\x00", sized("validate")+"\x00\x01"
	for name, p := range map[string]parts{
		"import clock":           add(secImport, "\x01"+sized("wasi_snapshot_preview1")+sized("clock_time_get")+"\x00\x00"),
		"f32.const":              body("\x43\x00\x00\x00\x00\x1a"),
		"f64 local":              {validate: accept, locals: "\x01\x01\x7c"},
		"f64 parameter":          raw(secType, "\x03\x60\x01\x7f\x01\x7f\x60\x02\x7f\x7f\x01\x7f\x60\x01\x7c\x00"),
		"v128":                   body("\xfd\x0c" + strings.Repeat("\x00", 16) + "\x1a"),
		"atomics":                body("\xfe\x03\x00"),
		"trunc_sat":              body("\x41\x00\xfc\x00\x1a"),
		"memory.init":            body("\x41\x00\x41\x00\x41\x00\xfc\x08\x00\x00"),
		"tail call":              {validate: "\x20\x00\x12\x00"},
		"ref.null":               body("\xd0\x70\x1a"),
		"typed select":           {validate: accept + accept + accept + "\x1c\x01\x7f"},
		"multi-value block":      body("\x02\x00\x0b"),
		"passive data":           add(secData, "\x01\x01\x01x"),
		"data outside":           add(secData, "\x01\x00\x41\xff\xff\x03\x0b\x02xx"),
		"shared memory":          raw(secMemory, "\x01\x03\x01\x01"),
		"64-bit memory":          raw(secMemory, "\x01\x04\x01"),
		"two memories":           raw(secMemory, "\x02\x00\x01\x00\x01"),
		"huge memory":            raw(secMemory, "\x01\x00\x81\x02"),
		"huge table":             add(secTable, "\x01\x70\x00\x81\x20"),
		"many locals":            {validate: accept, locals: "\x02\xff\xff\xff\xff\x0f\x7f\xff\xff\xff\xff\x0f\x7e"},
		"deep nesting":           body(strings.Repeat("\x02\x40", 300) + strings.Repeat("\x0b", 300)),
		"long function":          body(strings.Repeat("\x01", 70<<10)),
		"no memory export":       exports("\x02" + all + val),
		"no validate":            exports("\x02" + mem + all),
		"wrong signature":        exports("\x03" + mem + all + sized("validate") + "\x00\x00"),
		"duplicate export":       exports("\x04" + mem + all + val + val),
		"reserved export":        exports("\x04" + mem + all + val + sized(ExportOOM) + "\x00\x00"),
		"start with parameters":  add(secStart, "\x00"),
		"call to the meter":      body("\x41\x00\x10\x02"),
		"write to the fuel":      body("\x42\x00\x24\x00"),
		"unknown label":          body("\x0c\x05"),
		"underflow":              body("\x1a"),
		"underflow in a block":   body("\x41\x00\x02\x40\x1a\x0b"),
		"leftover operand":       body("\x02\x40\x41\x00\x0b"),
		"wrong operand type":     body("\x42\x00\x45\x1a"),
		"unknown section":        add(13, "\x00"),
		"sections out of order":  {validate: accept, order: []byte{3, 1, 5, 7, 10}},
		"no code":                {validate: accept, skip: map[byte]bool{secCode: true}},
		"extra bytes in section": raw(secMemory, "\x01\x00\x01\x00"),
		"bad custom name":        {validate: accept, custom: map[string]string{"\xff": ""}},
	} {
		if name == "unknown section" {
			p.order = []byte{1, 3, 5, 7, 10, 13}
		}
		for kind, e := range engines(t) {
			if err := e.Check(p.build()); !errors.Is(err, ErrModule) {
				t.Errorf("%s/%s: got %v, want ErrModule", name, kind, err)
			}
		}
	}
	for name, module := range map[string][]byte{"empty": {}, "text": []byte("not a module"), "header only": []byte("\x00asm\x01\x00\x00\x00")} {
		if _, err := Meter(module); !errors.Is(err, ErrModule) {
			t.Errorf("%s: got %v, want ErrModule", name, err)
		}
	}
	if err := engines(t)["interpreter"].Check(parts{validate: accept, custom: map[string]string{"producers": "x"}}.build()); err != nil {
		t.Errorf("custom section: %v", err)
	}
}

// RULE-3: попередня операція не лишає слідів для наступної.
func TestInstancesAreFresh(t *testing.T) {
	// Повертає старе значення комірки 0 і пише туди 1.
	module := parts{validate: "\x41\x00\x28\x02\x00\x41\x00\x41\x01\x36\x02\x00"}.build()
	for name, e := range engines(t) {
		for range 3 {
			if err := run(e, module, []byte("x")); err != nil {
				t.Errorf("%s: %v", name, err)
			}
		}
	}
}

// RULE-4a: паливо рахується точно. Цикл із n обертів вміщується, а з n+1 уже ні, і це
// однаково для всіх реалізацій.
func TestFuelIsExact(t *testing.T) {
	// local 2 = n; loop { local.get 2; i32.const 1; sub; local.tee 2; br_if 0 }; accept
	module := func(n int64) []byte {
		return parts{locals: "\x01\x01\x7f", validate: string(s64([]byte{0x41}, n)) +
			"\x21\x02\x03\x40\x20\x02\x41\x01\x6b\x22\x02\x0d\x00\x0b" + accept}.build()
	}
	// П'ять ділянок: alloc (const, end), validate (const, set, loop), n обертів по 5
	// інструкцій, end, і нарешті const, end.
	const around = 2 + 3 + 1 + 2 + 4*segmentCost
	n := int64((Fuel - around) / (5 + segmentCost))
	for name, e := range engines(t) {
		if err := run(e, module(n), nil); err != nil {
			t.Errorf("%s: %d turns: %v", name, n, err)
		}
		if err := run(e, module(n+1), nil); !errors.Is(err, ErrTrap) {
			t.Errorf("%s: %d turns: got %v, want ErrTrap", name, n+1, err)
		}
	}
}

// RULE-4a: глибина викликів теж точна. Функція 2 викликає себе n разів.
func TestStackIsExact(t *testing.T) {
	module := func(n int64) []byte {
		return parts{validate: string(s64([]byte{0x41}, n)) + "\x10\x02",
			more: []string{"\x20\x00\x45\x04\x7f\x41\x00\x05\x20\x00\x41\x01\x6b\x10\x02\x0b"}}.build()
	}
	// validate: 8+2+1. Функція 2: 8 + параметр + дві комірки операндів.
	const frame, outer = 8 + 1 + 2, 8 + 2 + 1
	n := int64((Stack-outer)/frame) - 1 // разом n+1 виклик
	for name, e := range engines(t) {
		if err := run(e, module(n), nil); err != nil {
			t.Errorf("%s: depth %d: %v", name, n, err)
		}
		if err := run(e, module(n+1), nil); !errors.Is(err, ErrTrap) {
			t.Errorf("%s: depth %d: got %v, want ErrTrap", name, n+1, err)
		}
	}
}

func chatInput(payload []byte) []byte {
	in := binary.LittleEndian.AppendUint32(nil, 1)
	in = append(in, make([]byte, 68)...)
	in = binary.LittleEndian.AppendUint32(in, 1)
	in = binary.LittleEndian.AppendUint32(in, uint32(len(payload)))
	return append(append(in, make([]byte, 72)...), payload...)
}

// Приклад із examples/rules зібрано справжнім компілятором AssemblyScript.
func TestChatRules(t *testing.T) {
	module, err := os.ReadFile("../../examples/rules/chat.wasm")
	if err != nil {
		t.Fatal(err)
	}
	message := func(text string) []byte {
		raw, err := chat.Message{Name: "Оля", Text: text, Time: time.Unix(1_800_000_000, 0)}.Encode()
		if err != nil {
			t.Fatal(err)
		}
		return raw
	}
	hi := message("Привіт")
	for name, e := range engines(t) {
		for _, tc := range []struct {
			name    string
			payload []byte
			ok      bool
		}{
			{"message", hi, true},
			{"longest text", message(strings.Repeat("a", 1000)), true},
			{"text too long", message(strings.Repeat("a", 1001)), false},
			{"garbage", []byte("hello"), false},
			{"empty", nil, false},
			{"trailing byte", append(bytes.Clone(hi), 0), false},
			{"cut short", hi[:len(hi)-1], false},
		} {
			if err := run(e, module, chatInput(tc.payload)); (err == nil) != tc.ok {
				t.Errorf("%s: %s: got %v, want ok=%v", name, tc.name, err, tc.ok)
			}
		}
	}
}

func FuzzMeter(f *testing.F) {
	f.Add(parts{validate: accept}.build())
	f.Fuzz(func(t *testing.T, module []byte) {
		if out, err := Meter(module); (err == nil) != (out != nil) {
			t.Error("either a module or an error is expected")
		}
	})
}

func BenchmarkChatRules(b *testing.B) {
	module, err := os.ReadFile("../../examples/rules/chat.wasm")
	if err != nil {
		b.Fatal(err)
	}
	payload, _ := chat.Message{Text: "hello", Time: time.Unix(1, 0)}.Encode()
	for name, e := range engines(b) {
		b.Run(name, func(b *testing.B) {
			for b.Loop() {
				if err := run(e, module, chatInput(payload)); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// Скільки коштує хостові найдорожча операція.
func BenchmarkAllFuel(b *testing.B) {
	module := parts{validate: "\x03\x40\x0c\x00\x0b" + accept}.build()
	for name, e := range engines(b) {
		b.Run(name, func(b *testing.B) {
			for b.Loop() {
				run(e, module, nil)
			}
		})
	}
}
