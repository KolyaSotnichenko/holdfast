package rules

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/chat"
)

var update = flag.Bool("update", false, "перезаписати testdata/vectors.json")

const vectorsFile = "testdata/vectors.json"

// vectors це спільні приклади для всіх рушіїв: wazero на amd64 і arm64 та браузера. Їх
// читає й тест SDK. Більшість випадків це модулі, зіпсовані в кількох байтах: саме на
// них реалізації найлегше могли б розійтися.
type vectors struct {
	Modules [][]byte
	Input   []byte
	Cases   []testCase
}

type testCase struct {
	Module  int
	Edits   [][2]int // зсув і новий байт
	Verdict string
}

func (v vectors) module(c testCase) []byte {
	m := slices.Clone(v.Modules[c.Module])
	for _, e := range c.Edits {
		m[e[0]] = byte(e[1])
	}
	return m
}

// verdict зводить відповідь до того, що мусить збігатися всюди.
func verdict(err error) string {
	var code uint32
	switch {
	case err == nil:
		return "accept"
	case errors.Is(err, ErrModule):
		return "bad"
	case errors.Is(err, ErrVerdict):
		fmt.Sscanf(err.Error(), ErrVerdict.Error()+" %d", &code)
		return fmt.Sprint("reject ", code)
	}
	return "trap"
}

func newVectors(t *testing.T) vectors {
	chatModule, err := os.ReadFile("../../examples/rules/chat.wasm")
	if err != nil {
		t.Fatal(err)
	}
	payload, err := chat.Message{Name: "Оля", Text: "Привіт", Time: time.Unix(1_800_000_000, 0)}.Encode()
	if err != nil {
		t.Fatal(err)
	}
	v := vectors{Input: chatInput(payload), Modules: [][]byte{
		chatModule,
		// Рахує суму квадратів по входу, з викликом через таблицю, copy, fill і grow.
		parts{locals: "\x02\x01\x7f\x01\x7e", add: map[byte]string{
			secTable: "\x01\x70\x00\x02", secElement: "\x01\x00\x41\x00\x0b\x02\x02\x00",
			secGlobal: "\x01\x7e\x01\x42\x05\x0b", secData: "\x01\x00\x41\x04\x0b\x03abc"},
			more: []string{"\x20\x00\x20\x00\x6c\xc0"},
			validate: "\x03\x40\x20\x00\x2d\x00\x00\x41\x00\x11\x00\x00\xac\x20\x03\x7c\x21\x03" +
				"\x20\x00\x41\x01\x6a\x21\x00\x20\x01\x41\x01\x6b\x22\x01\x0d\x00\x0b" +
				"\x41\x01\x40\x00\x1a\x41\x20\x41\x04\x41\x08\xfc\x0a\x00\x00\x41\x30\x41\x09\x41\x05\xfc\x0b\x00" +
				"\x20\x03\x23\x00\x7e\x24\x00\x23\x00\x42\x07\x81\xa7\x3f\x00\x6a\x41\x20\x28\x02\x00\x73"}.build(),
		parts{validate: "\x20\x01\x45\x04\x7f\x41\x01\x05\x20\x00\x20\x01\x41\x01\x6b\x10\x01\x0b\x41\x00\x71"}.build(),
	}}
	rng := rand.New(rand.NewPCG(3, 3))
	e := engines(t)["interpreter"]
	for i := range v.Modules {
		c := testCase{Module: i}
		c.Verdict = verdict(run(e, v.module(c), v.Input))
		v.Cases = append(v.Cases, c)
	}
	for bad, good := 0, 0; bad < 1500 || good < 1500; {
		c := testCase{Module: rng.IntN(len(v.Modules))}
		for range 1 + rng.IntN(2) {
			m := v.Modules[c.Module]
			at, b := 8+rng.IntN(len(m)-8), rng.IntN(256)
			if rng.IntN(2) == 0 {
				b = int(m[at]) ^ 1<<rng.IntN(8)
			}
			c.Edits = append(c.Edits, [2]int{at, b})
		}
		if c.Verdict = verdict(run(e, v.module(c), v.Input)); c.Verdict == "bad" {
			bad++
			if bad > 1500 {
				continue
			}
		} else if good++; good > 1500 {
			continue
		}
		v.Cases = append(v.Cases, c)
	}
	return v
}

// T-RULE-3 (RULE-2, RULE-4a): відповідь однакова на всіх процесорах і рушіях.
func TestRULE3SameVerdictEverywhere(t *testing.T) {
	var v vectors
	if *update {
		v = newVectors(t)
		raw, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(vectorsFile, append(raw, '\n'), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	raw, err := os.ReadFile(vectorsFile)
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatal(err)
	}
	for name, e := range engines(t) {
		for i, c := range v.Cases {
			err := run(e, v.module(c), v.Input)
			if got := verdict(err); got != c.Verdict {
				t.Errorf("%s: case %d: got %s (%v), want %s", name, i, got, err, c.Verdict)
			}
		}
	}
}

// Найдорожчі для компіляції модулі не мають зупиняти вузол надовго.
func TestCompilationIsBounded(t *testing.T) {
	repeat := strings.Repeat
	const body = maxBody - 100
	for name, p := range map[string]parts{
		"arithmetic": {validate: accept, more: slices.Repeat([]string{"\x20\x00" + repeat("\x20\x00\x6c", body/3)}, 3)},
		"deep stack": {validate: accept, more: slices.Repeat([]string{repeat("\x20\x00", body/4) + repeat("\x6a", body/4-1)}, 4)},
		"branches":   {validate: accept, more: slices.Repeat([]string{repeat("\x20\x00\x04\x40\x20\x00\x21\x00\x0b", body/9) + "\x20\x00"}, 3)},
		"tables":     {validate: accept, more: slices.Repeat([]string{"\x02\x40\x20\x00\x0e" + string(u32(nil, body-10)) + repeat("\x00", body-9) + "\x0b\x20\x00"}, 3)},
		"loads":      {validate: accept, more: slices.Repeat([]string{"\x20\x00" + repeat("\x28\x02\x00", body/3)}, 3)},
	} {
		module := p.build()
		if len(module) > 256<<10 {
			t.Fatalf("%s: %d bytes", name, len(module))
		}
		e := New()
		start := time.Now()
		if err := e.Check(module); err != nil {
			t.Errorf("%s: %v", name, err)
		}
		if d := time.Since(start); d > 2*time.Second {
			t.Errorf("%s: %v", name, d)
		}
		e.Close()
	}
}
