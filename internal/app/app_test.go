package app

import (
	"bytes"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/node"
	"github.com/KolyaSotnichenko/holdfast/internal/replica"
)

type memVault struct {
	data []byte
	err  error
}

func (v *memVault) Load() ([]byte, error) {
	if v.err == nil && v.data == nil {
		return nil, ErrNoSecret
	}
	return v.data, v.err
}

func (v *memVault) Save(b []byte) error { v.data = bytes.Clone(b); return nil }

type fixture struct {
	t     *testing.T
	opts  Options
	vault *memVault
	free  uint64
	login bool
	app   *App
}

func start(t *testing.T) *fixture {
	f := &fixture{t: t, vault: &memVault{}, free: 100e9}
	f.opts = Options{Dir: filepath.Join(t.TempDir(), "Holdfast"), Vault: f.vault, Replica: replica.DefaultConfig.Faster(20),
		Listen: func(port int) []string { return []string{fmt.Sprintf("/ip4/127.0.0.1/udp/%d/quic-v1", port)} },
		Free:   func(string) (uint64, error) { return f.free, nil }, Sharing: func(on bool) { f.login = on },
		Logf: func(s string, a ...any) { t.Logf(s, a...) }}
	f.open()
	return f
}

func (f *fixture) open() {
	f.t.Helper()
	a, err := Open(f.opts)
	if err != nil {
		f.t.Fatal(err)
	}
	f.app = a
	f.t.Cleanup(func() { a.Close() })
}

func (f *fixture) restart() {
	f.t.Helper()
	if err := f.app.Close(); err != nil {
		f.t.Fatal(err)
	}
	f.open()
}

func (f *fixture) call(method, args string) (any, error) {
	return f.app.Call(method, json.RawMessage(args))
}

func (f *fixture) status(method, args string) Status {
	f.t.Helper()
	v, err := f.call(method, args)
	if err != nil {
		f.t.Fatalf("%s: %v", method, err)
	}
	return v.(Status)
}

func (f *fixture) files() (list []string) {
	filepath.WalkDir(f.opts.Dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			list = append(list, p)
		}
		return nil
	})
	return list
}

func until(t *testing.T, what string, done func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if done() {
			return
		}
	}
	t.Fatalf("%s: not in 20 s", what)
}

// person запускає клієнта іншої людини, яка знає цей комп'ютер.
func (f *fixture) person(offers chan *core.Grant, known ...string) *node.Client {
	f.t.Helper()
	c, err := node.OpenClient(node.Options{Dir: f.t.TempDir(), Replica: f.opts.Replica, Bootstrap: known}, func(replica.Event) {})
	if err != nil {
		f.t.Fatal(err)
	}
	f.t.Cleanup(func() { c.Close() })
	c.Do(func(r *replica.Client) error {
		r.OnOffer = func(_ core.PublicKey, g *core.Grant) { offers <- g }
		return nil
	})
	return c
}

// T-GUI-2, T-GUI-3.
func TestGUI2Keys(t *testing.T) {
	f := start(t)
	first, err := f.call("seeds", "")
	if err != nil {
		t.Fatal(err)
	}
	keys := first.(map[string]string)
	if len(keys) != 2 || !isSeed(keys["user"]) || !isSeed(keys["node"]) || keys["user"] == keys["node"] {
		t.Fatal("bad keys")
	}
	f.status("share.on", `{"total":2000000000}`)
	f.restart()
	if again, err := f.call("seeds", ""); err != nil || fmt.Sprint(again) != fmt.Sprint(first) {
		t.Fatalf("keys changed after a restart: %v", err)
	}
	var saved struct{ Host string }
	json.Unmarshal(f.vault.data, &saved)
	f.app.Close()
	secrets := append([]string{}, keys["user"], keys["node"], saved.Host)
	for _, p := range f.files() {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		for _, s := range secrets {
			seed, _ := hex.DecodeString(s)
			if len(seed) != 32 || bytes.Contains(raw, seed) || bytes.Contains(raw, []byte(s)) {
				t.Errorf("%s holds a secret key", p)
			}
		}
	}
}

func TestGUI3NoNewKeysWhenTheVaultFails(t *testing.T) {
	for name, v := range map[string]*memVault{"refused": {err: errors.New("denied")}, "damaged": {data: []byte("{")},
		"short": {data: []byte(`{"user":"00","node":"00"}`)}} {
		f := start(t)
		*f.vault = *v
		_, err := f.call("seeds", "")
		var e *Error
		if !errors.As(err, &e) || e.Code != "keys" {
			t.Errorf("%s: want a keys error, got %v", name, err)
		}
		if !bytes.Equal(f.vault.data, v.data) {
			t.Errorf("%s: the vault was overwritten", name)
		}
	}
}

// T-GUI-5.
func TestGUI5NothingBeforeConsent(t *testing.T) {
	f := start(t)
	if s := f.status("share.status", ""); s.On || s.Ending || f.login {
		t.Fatalf("sharing without consent: %+v", s)
	}
	if _, err := f.call("share.code", `{"owner":"`+strings.Repeat("11", 32)+`"}`); err == nil {
		t.Error("gave a consent while sharing is off")
	}
	if got := f.files(); len(got) != 0 {
		t.Errorf("files before consent: %v", got)
	}
}

// T-GUI-9.
func TestGUI9NoDisk(t *testing.T) {
	f := start(t)
	f.free = 11e9
	var e *Error
	if _, err := f.call("share.on", `{"total":10000000000}`); !errors.As(err, &e) || e.Code != "no_disk" {
		t.Fatalf("want no_disk, got %v", err)
	}
	if s := f.status("share.status", ""); s.On || len(f.files()) != 0 {
		t.Error("the refusal left something on")
	}
	for _, total := range []string{"0", "1", "1e15", "-5"} {
		if _, err := f.call("share.on", `{"total":`+total+`}`); err == nil {
			t.Errorf("total %s accepted", total)
		}
	}
}

// T-GUI-6, T-GUI-7: інша людина дістає місце й тримає тут простір, роздача переживає
// перезапуск, а після вимкнення копія ще віддається і за добу (тут стиснуту) зникає.
func TestGUI6ShareAndStop(t *testing.T) {
	f := start(t)
	s := f.status("share.on", `{"total":2000000000}`)
	if !s.On || !f.login || s.Total != 2e9 {
		t.Fatalf("not on: %+v", s)
	}
	id, port := f.app.host.ID(), f.app.share.Port
	f.restart()
	if s := f.status("share.status", ""); !s.On || !f.login || f.app.host.ID() != id || f.app.share.Port != port {
		t.Fatalf("a different host after the restart: %+v, port %d, was %d", s, f.app.share.Port, port)
	}

	offers := make(chan *core.Grant, 100) // відповідей може бути кілька
	c := f.person(offers)
	code, err := f.app.code(c.User()) // звідси клієнт знає адресу
	if err != nil {
		t.Fatal(err)
	}
	if again, err := f.app.code(c.User()); err != nil || again != code {
		t.Errorf("a second consent for the same person: %v", err)
	}
	stranger := f.person(offers, f.app.host.Addrs()...)
	var got *core.Grant
	until(t, "an offer", func() bool {
		stranger.Do(func(r *replica.Client) error { r.AskSpace(id); return nil })
		select {
		case got = <-offers:
			return true
		case <-time.After(200 * time.Millisecond):
			return false
		}
	})
	if got == nil || got.Quota != 200e6 {
		t.Fatalf("bad offer: %+v", got)
	}
	if s := f.status("share.status", ""); s.People != 1 || s.Promised != 200e6 {
		t.Errorf("the own consent must not count: %+v", s)
	}

	space, err := c.Create(core.Manifest{R: 1, W: 1}, nil, []string{code})
	if err != nil {
		t.Fatal(err)
	}
	until(t, "saved here", func() bool { return f.status("share.status", "").Spaces == 1 })

	// Доба тут довга, щоб копія точно ще була.
	s = f.status("share.off", "{}")
	if s.On || !s.Ending || s.Spaces != 1 || f.login {
		t.Fatalf("after turning off: %+v", s)
	}
	hs, _ := f.app.host.Status()
	for _, g := range hs.Grants {
		if !g.Withdrawn {
			t.Errorf("consent %s still works", g.ID)
		}
	}
	if hs.Offer != nil || hs.Spaces[0].Space != space.String() {
		t.Error("still offers space or lost the copy")
	}
	f.restart()
	if s := f.status("share.status", ""); s.On || !s.Ending || f.login {
		t.Fatalf("sharing came back after a restart: %+v", s)
	}
	f.app.Close()
	f.opts.Replica.LeaveGrace = time.Millisecond
	f.open()
	until(t, "everything removed", func() bool { return !f.status("share.status", "").Ending })
	f.gone()
}

func (f *fixture) gone() {
	f.t.Helper()
	if got := f.files(); len(got) != 1 || filepath.Base(got[0]) != fileShare {
		f.t.Errorf("files left: %v", got)
	}
	if bytes.Contains(f.vault.data, []byte("host")) {
		f.t.Error("the host key is still stored")
	}
}

// T-GUI-8.
func TestGUI8Erase(t *testing.T) {
	f := start(t)
	f.status("share.on", `{"total":2000000000}`)
	c := f.person(make(chan *core.Grant, 1))
	code, err := f.app.code(c.User())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Create(core.Manifest{R: 1, W: 1}, nil, []string{code}); err != nil {
		t.Fatal(err)
	}
	until(t, "saved here", func() bool { return f.status("share.status", "").Spaces == 1 })
	before, _ := f.call("seeds", "")
	if s := f.status("share.off", `{"erase":true}`); s.On || s.Ending {
		t.Errorf("after erasing: %+v", s)
	}
	f.gone()
	if after, _ := f.call("seeds", ""); fmt.Sprint(before) != fmt.Sprint(after) {
		t.Error("the user key changed")
	}
	// Можна передумати ще раз.
	if s := f.status("share.on", `{"total":1000000000}`); !s.On {
		t.Error("cannot share again")
	}
}

// Зіпсований хост видно людині, застосунок відкривається, а «стерти» прибирає уламки.
func TestBrokenHost(t *testing.T) {
	f := start(t)
	f.status("share.on", `{"total":1000000000}`)
	f.app.Close()
	if err := os.Remove(filepath.Join(f.opts.Dir, dirHost, "consents")); err != nil {
		t.Fatal(err)
	}
	f.open()
	if s := f.status("share.status", ""); !s.On || s.Error == "" {
		t.Errorf("the failure is hidden: %+v", s)
	}
	f.status("share.off", `{"erase":true}`)
	f.gone()
}

func TestCallJSON(t *testing.T) {
	f := start(t)
	for in, want := range map[string]string{"share.status": `"value"`, "nope": `"code":"bad_request"`} {
		if got := string(f.app.CallJSON(in, nil)); !strings.Contains(got, want) {
			t.Errorf("%s: %s", in, got)
		}
	}
}
