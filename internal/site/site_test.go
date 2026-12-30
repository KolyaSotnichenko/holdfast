package site

import (
	"bytes"
	"crypto/ed25519"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
)

// space це простір з одним автором, у якому операції йдуть ланцюжком.
type space struct {
	t   *testing.T
	key ed25519.PrivateKey
	ops []*core.Op
	g   *core.Graph
}

func newSpace(t *testing.T) *space {
	s := &space{t: t, key: ed25519.NewKeyFromSeed(make([]byte, ed25519.SeedSize))}
	m := core.Manifest{Owner: core.PublicKeyOf(s.key), R: 1, W: 1}
	genesis, err := core.Sign(s.key, core.Body{Kind: core.KindGenesis, Payload: m.Encode()})
	if err != nil {
		t.Fatal(err)
	}
	s.ops = []*core.Op{genesis}
	s.g = s.replay(1)
	return s
}

// replay повертає граф із перших n операцій.
func (s *space) replay(n int) *core.Graph {
	s.t.Helper()
	g, err := core.NewGraph(s.ops[0], core.Limits{}, nil)
	for _, op := range s.ops[1:n] {
		if err == nil {
			_, err = g.Add(op)
		}
	}
	if err != nil {
		s.t.Fatal(err)
	}
	return g
}

func (s *space) append(payload []byte) (core.ID, error) {
	op, err := core.Sign(s.key, core.Body{Space: s.g.Space(), Parents: s.g.Heads(), Kind: core.KindData, Payload: payload})
	if err != nil {
		return core.ID{}, err
	}
	s.ops = append(s.ops, op)
	_, err = s.g.Add(op)
	return op.ID(), err
}

func (s *space) publish(files ...Source) bool {
	s.t.Helper()
	changed, err := Publish(s.g, files, s.append)
	if err != nil {
		s.t.Fatal(err)
	}
	return changed
}

func text(path, body string) Source {
	return Source{Path: path, Type: "text/plain", Data: []byte(body)}
}

func read(t *testing.T, g *core.Graph, path string) string {
	t.Helper()
	v := Latest(g)
	if v == nil {
		return "(немає сайту)"
	}
	for _, f := range v.Files {
		if f.Path == path {
			return string(Read(g, f))
		}
	}
	return "(немає файлу)"
}

// T-SITE-1: файл із кількох частин збирається байт у байт, порожній теж.
func TestSITE1RoundTrip(t *testing.T) {
	s := newSpace(t)
	big := bytes.Repeat([]byte("holdfast"), PartSize/4) // рівно дві частини
	big = append(big, 'x')
	s.publish(Source{"img/big.bin", "application/octet-stream", big}, text("index.html", "привіт"), text("empty", ""))
	v := Latest(s.g)
	if v == nil || len(v.Files) != 3 {
		t.Fatalf("site: %+v", v)
	}
	if f := v.Files[1]; f.Path != "img/big.bin" || len(f.Parts) != 3 || f.Size != len(big) || !bytes.Equal(Read(s.g, f), big) {
		t.Errorf("big file: %s, %d parts, %d bytes", f.Path, len(f.Parts), f.Size)
	}
	if got := read(t, s.g, "index.html"); got != "привіт" {
		t.Errorf("index.html: %q", got)
	}
	if got := read(t, s.g, "empty"); got != "" {
		t.Errorf("empty: %q", got)
	}
}

// T-SITE-2: доки нова версія не надійшла вся, видно попередню.
func TestSITE3VersionsAreAtomic(t *testing.T) {
	s := newSpace(t)
	s.publish(text("index.html", "a1"), text("style.css", "b1"))
	first := len(s.ops)
	s.publish(text("index.html", "a2"), text("style.css", "b2"))
	for n := 1; n <= len(s.ops); n++ {
		want := "a2 b2"
		if n < first {
			want = "(немає сайту) (немає сайту)"
		} else if n < len(s.ops) {
			want = "a1 b1"
		}
		g := s.replay(n)
		if got := read(t, g, "index.html") + " " + read(t, g, "style.css"); got != want {
			t.Errorf("after %d of %d operations: %s, want %s", n, len(s.ops), got, want)
		}
	}
}

// T-SITE-3: незмінені файли вдруге не надсилаються, а сайт без змін не публікується.
func TestSITE4ReusesParts(t *testing.T) {
	s := newSpace(t)
	s.publish(text("a", "однакове"), text("b", "однакове"), text("c", "старе"))
	if len(s.ops) != 1+2+1 {
		t.Errorf("%d operations, want 2 parts and a version", len(s.ops)-1)
	}
	n := len(s.ops)
	s.publish(text("a", "однакове"), text("c", "нове"))
	if len(s.ops) != n+2 {
		t.Errorf("update took %d operations, want 2", len(s.ops)-n)
	}
	if n = len(s.ops); s.publish(text("c", "нове"), text("a", "однакове")) || len(s.ops) != n {
		t.Error("the same site was published again")
	}
	if read(t, s.g, "b") != "(немає файлу)" {
		t.Error("removed file is still in the site")
	}
}

// T-SITE-4: неправильні версії й чужі формати не заважають останній правильній.
func TestSITE3IgnoresBadVersions(t *testing.T) {
	s := newSpace(t)
	s.publish(text("index.html", "добре"))
	part := Latest(s.g).Files[0].Parts[0]
	version := s.ops[len(s.ops)-1].ID()
	good := File{Path: "a", Type: "text/plain", Parts: []core.ID{part}}
	with := func(change func(*File)) []File { f := good; change(&f); return []File{f} }
	for name, files := range map[string][]File{
		"missing part":  with(func(f *File) { f.Parts = []core.ID{{1}} }),
		"not a part":    with(func(f *File) { f.Parts = []core.ID{version} }),
		"genesis":       with(func(f *File) { f.Parts = []core.ID{s.g.Space()} }),
		"parent path":   with(func(f *File) { f.Path = "../a" }),
		"absolute path": with(func(f *File) { f.Path = "/a" }),
		"empty path":    with(func(f *File) { f.Path = "" }),
		"unsorted":      {with(func(f *File) { f.Path = "b" })[0], good},
		"duplicate":     {good, good},
		"no files":      {},
	} {
		if _, err := s.append(encodeVersion(files)); err != nil {
			t.Fatal(err)
		}
		if got := read(t, s.g, "index.html"); got != "добре" {
			t.Errorf("%s: %s", name, got)
		}
	}
	for _, raw := range [][]byte{nil, []byte("чат"), {0xa1}, encodeVersion([]File{good})[:20]} {
		s.append(raw)
	}
	if got := read(t, s.g, "index.html"); got != "добре" {
		t.Errorf("after garbage: %s", got)
	}
}

// Одну частину можна назвати багато разів, тому межа рахується за сумою, а не за графом.
func TestSITE5Limits(t *testing.T) {
	s := newSpace(t)
	id, err := s.append(encodePart(make([]byte, PartSize)))
	if err != nil {
		t.Fatal(err)
	}
	n := MaxBytes / PartSize
	for _, c := range []struct {
		parts int
		ok    bool
	}{{n, true}, {n + 1, false}} {
		s := &space{t: t, key: s.key, ops: slices.Clone(s.ops)}
		s.g = s.replay(len(s.ops))
		s.append(encodeVersion([]File{{Path: "a", Parts: slices.Repeat([]core.ID{id}, c.parts)}}))
		if got := Latest(s.g) != nil; got != c.ok {
			t.Errorf("%d parts: accepted %v", c.parts, got)
		}
	}
	for path, ok := range map[string]bool{
		"index.html": true, "фото/я.jpg": true, "a b/c%20d": true, ".well-known/x": true, "a..b": true,
		"": false, "/a": false, "a/": false, "a//b": false, ".": false, "a/../b": false, "a/./b": false,
		`a\b`: false, "a\nb": false, "a\x7f": false, "\xff": false, strings.Repeat("a", 513): false,
	} {
		_, err := Publish(s.g, []Source{text(path, "x")}, s.append)
		if (err == nil) != ok {
			t.Errorf("path %q: %v", path, err)
		}
	}
	if _, err := Publish(s.g, []Source{text("a", "1"), text("a", "2")}, s.append); !errors.Is(err, ErrSite) {
		t.Errorf("duplicate path: %v", err)
	}
	if _, err := Publish(s.g, []Source{{"a", "", make([]byte, MaxBytes+1)}}, s.append); !errors.Is(err, ErrSite) {
		t.Errorf("too big: %v", err)
	}
}

func FuzzDecodeVersion(f *testing.F) {
	f.Add(encodeVersion([]File{{Path: "a", Type: "b", Parts: []core.ID{{1}, {2}}}, {Path: "c"}}))
	f.Fuzz(func(t *testing.T, raw []byte) {
		if files, err := decodeVersion(raw); err == nil && !bytes.Equal(encodeVersion(files), raw) {
			t.Errorf("%x decodes, but encodes to %x", raw, encodeVersion(files))
		}
	})
}
