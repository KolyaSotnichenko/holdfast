package node

import (
	"bytes"
	"crypto/ed25519"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
)

var helperSeed = bytes.Repeat([]byte{7}, ed25519.SeedSize)

// planFor складає те, що застосунок дає помічникові.
func planFor(t *testing.T, c *Client, limit int, spaces ...core.ID) Plan {
	t.Helper()
	self := core.PublicKeyOf(ed25519.NewKeyFromSeed(helperSeed))
	p := Plan{Seed: hex.EncodeToString(helperSeed), Limit: limit}
	for _, id := range spaces {
		text, err := c.Link(id)
		if err != nil {
			t.Fatal(err)
		}
		sig := core.SignAccess(c.user, id, self)
		p.Spaces = append(p.Spaces, PlanSpace{Link: text, Proofs: []Proof{{c.User().String(), hex.EncodeToString(sig[:])}}})
	}
	return p
}

// runHelper запускає помічника один раз, як це робить планувальник Android.
func runHelper(t *testing.T, dir string, plan Plan) (last HelperStatus) {
	t.Helper()
	h, err := OpenHelper(options(t, dir, nil), plan)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Run(time.Minute, nil, func(s HelperStatus) { last = s }); err != nil {
		t.Fatal(err)
	}
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	return last
}

func states(s HelperStatus) (out string) {
	for _, sp := range s.Spaces {
		out += sp.State + " "
	}
	return strings.TrimSpace(out)
}

// T-HELP-1, T-HELP-4 на справжніх вузлах: хост утратив диск, автора немає, копію повертає
// помічник, а в його теці немає нічого відкритого.
func TestHELP1RealHostGetsTheCopyBack(t *testing.T) {
	dir := t.TempDir()
	h := startHost(t, dir, nil)
	c := startClient(t, t.TempDir(), nil)
	code, err := h.Allow(core.GrantTerms{Owner: c.User(), Quota: 1 << 30})
	if err != nil {
		t.Fatal(err)
	}
	id, err := c.Create(core.Manifest{R: 1, W: 1, Private: true}, nil, []string{code})
	if err != nil {
		t.Fatal(err)
	}
	op := c.write(t, id, "таємна розмова")
	until(t, "saved", func() bool { return c.saved(id) })

	phone := t.TempDir()
	plan := planFor(t, c, 1<<20, id)
	if s := runHelper(t, phone, plan); states(s) != "full" {
		t.Fatalf("the first run: %+v", s)
	}
	filepath.WalkDir(phone, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for what, secret := range map[string][]byte{"message": []byte("таємна розмова"), "user key": c.user.Seed(),
			"user key in hex": []byte(hex.EncodeToString(c.user.Seed()))} {
			if bytes.Contains(raw, secret) {
				t.Errorf("%s holds the %s", d.Name(), what)
			}
		}
		return nil
	})

	c.Close()
	listen := h.Addrs()
	if err := h.Close(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, fileData)); err != nil {
		t.Fatal(err)
	}
	opts := options(t, dir, nil)
	opts.Listen = nil
	for _, a := range listen {
		own, _, _ := strings.Cut(a, "/p2p/")
		opts.Listen = append(opts.Listen, own)
	}
	again, err := openHost(opts, systemClocks)
	if err != nil {
		t.Fatalf("the host cannot start over an empty disk: %v", err)
	}
	t.Cleanup(func() { again.Close() })
	if s := runHelper(t, phone, plan); states(s) != "full" {
		t.Fatalf("the second run: %+v", s)
	}
	until(t, "the copy is back", func() bool {
		ok := false
		again.call(func() error {
			sp := again.host.Space(id)
			ok = sp != nil && sp.Graph() != nil && sp.Graph().Has(op)
			return nil
		})
		return ok
	})
}

// T-HELP-6: потрібніше лишається, зайве пропущено й не завантажується щоразу, прибране зникає.
func TestHELP6LimitAndRemoval(t *testing.T) {
	h := startHost(t, t.TempDir(), nil)
	c := startClient(t, t.TempDir(), nil)
	var ids []core.ID
	for range 3 {
		id := newSpace(t, c, 1, 1, h)
		for range 4 {
			c.write(t, id, strings.Repeat("x", 50_000))
		}
		until(t, "saved", func() bool { return c.saved(id) })
		ids = append(ids, id)
	}
	phone := t.TempDir()
	plan := planFor(t, c, 500_000, ids...)
	s := runHelper(t, phone, plan)
	if states(s) != "full full skip" || s.Bytes > 500_000 {
		t.Fatalf("over the limit: %+v", s)
	}
	o, err := OpenHelper(options(t, phone, nil), plan)
	if err != nil {
		t.Fatal(err)
	}
	opened := 0
	o.do(func() { opened = len(o.client.Spaces()) })
	o.Close()
	if opened != 2 {
		t.Errorf("the next run opens %d spaces", opened)
	}
	// Людина прибрала перший простір: третій тепер вміщується.
	if s = runHelper(t, phone, planFor(t, c, 500_000, ids[1], ids[2])); states(s) != "full full" {
		t.Fatalf("after removal: %+v", s)
	}
	o, err = OpenHelper(options(t, phone, nil), planFor(t, c, 500_000, ids[1]))
	if err != nil {
		t.Fatal(err)
	}
	defer o.Close()
	o.do(func() {
		if got := o.client.Spaces(); len(got) != 1 || got[0] != ids[1] {
			t.Errorf("spaces left: %v", got)
		}
	})
}
