package main

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"encoding/json"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/node"
	"github.com/KolyaSotnichenko/holdfast/internal/replica"
)

// T-HELP-1 для самої програми: справжні налаштування часу, план у stdin, стан у stdout.
// Тести в internal/node прискорюють час, тож помилок у справжніх числах не бачать.
func TestHELP1ProgramWithRealTimings(t *testing.T) {
	opts := func() node.Options {
		return node.Options{Dir: t.TempDir(), Replica: replica.DefaultConfig,
			Listen: []string{"/ip4/127.0.0.1/udp/0/quic-v1"}, Logf: t.Logf}
	}
	h, err := node.OpenHost(opts())
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()
	c, err := node.OpenClient(opts(), func(replica.Event) {})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	code, err := h.Allow(core.GrantTerms{Owner: c.User(), Quota: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	id, err := c.Create(core.Manifest{R: 1, W: 1}, nil, []string{code})
	if err != nil {
		t.Fatal(err)
	}
	text, err := c.Link(id)
	if err != nil {
		t.Fatal(err)
	}
	plan, _ := json.Marshal(node.Plan{Seed: hex.EncodeToString(bytes.Repeat([]byte{7}, ed25519.SeedSize)),
		Limit: 1 << 20, Spaces: []node.PlanSpace{{Link: text}}})
	// stdin лишається відкритим, як у застосунку.
	in, keep := io.Pipe()
	defer keep.Close()
	go keep.Write(append(plan, '\n'))
	var out, logs strings.Builder
	started := time.Now()
	if err := run(t.TempDir(), time.Minute, in, &out, &logs); err != nil {
		t.Fatal(err)
	}
	t.Logf("took %v\n%s%s", time.Since(started), &out, &logs)
	lines := strings.Split(strings.TrimSpace(out.String()), "\n")
	var last node.HelperStatus
	if err := json.Unmarshal([]byte(lines[len(lines)-1]), &last); err != nil {
		t.Fatal(err)
	}
	if len(last.Spaces) != 1 || last.Spaces[0].State != "full" {
		t.Fatalf("status %+v", last)
	}
}
