package main

import (
	"bytes"
	"math/rand/v2"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/link"
	"github.com/KolyaSotnichenko/holdfast/internal/site"
)

func writeSite(t *testing.T, dir string, files map[string][]byte) {
	t.Helper()
	for name, data := range files {
		name = filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(name), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(name, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// siteFiles повертає файли останньої версії, як їх побачить читач.
func siteFiles(g *core.Graph) map[string]string {
	out := map[string]string{}
	if g != nil {
		if v := site.Latest(g); v != nil {
			for _, f := range v.Files {
				out[f.Path] = string(site.Read(g, f))
			}
		}
	}
	return out
}

// T-SITE-5: сайт із великим файлом публікується, оновлюється після втрати хоста й цілим
// лежить на кожному з решти хостів. Приховані файли не публікуються.
func TestSITEPublishSurvivesHostLoss(t *testing.T) {
	t.Parallel()
	hosts := []*testHost{startHost(t), startHost(t), startHost(t), startHost(t)}
	dir, content := t.TempDir(), t.TempDir()
	big := make([]byte, 12<<20)
	rand.NewChaCha8([32]byte{}).Read(big)
	writeSite(t, content, map[string][]byte{"index.html": []byte("перша"), "video/big.mp4": big, ".env": []byte("SECRET"),
		".git/config": []byte("SECRET")})

	key := call(t, "site", "key", "--dir", dir)
	args := []string{"site", "create", content, "--dir", dir}
	for _, h := range hosts {
		args = append(args, "--host", call(t, "allow", "--dir", h.dir, "--owner", key))
	}
	start := time.Now()
	url := call(t, args...)
	t.Logf("12 MiB saved in %s", time.Since(start))
	page, invite, _ := strings.Cut(url, "#")
	id, _, err := link.DecodeSpace(invite)
	if err != nil || page != viewer {
		t.Fatalf("link %q: %v", url, err)
	}

	victim := slices.IndexFunc(hosts, func(h *testHost) bool { return len(h.status(t).Spaces) > 0 })
	if victim < 0 {
		t.Fatal("no host holds the site")
	}
	hosts[victim].kill()
	if err := os.RemoveAll(hosts[victim].dir); err != nil {
		t.Fatal(err)
	}
	rest := slices.Delete(hosts, victim, victim+1)
	// Копію відновлюють самі хости: того, хто публікував, на зв'язку вже немає (NET-5a).
	until(t, 90*time.Second, "the spare host took over", func() bool {
		return !slices.ContainsFunc(rest, func(h *testHost) bool { return len(h.status(t).Spaces) == 0 })
	})
	writeSite(t, content, map[string][]byte{"index.html": []byte("друга")})
	call(t, "site", "update", id.String(), content, "--dir", dir)
	// Інший комп'ютер із тим самим ключем оновлює сайт за посиланням.
	other := t.TempDir()
	call(t, "site", "key", "--dir", other)
	raw, err := os.ReadFile(filepath.Join(siteDir(dir), "user.key"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(siteDir(other), "user.key"), raw, 0o600); err != nil {
		t.Fatal(err)
	}
	writeSite(t, content, map[string][]byte{"index.html": []byte("третя")})
	call(t, "site", "update", url, content, "--dir", other)

	until(t, 90*time.Second, "three hosts hold the site", func() bool {
		for _, h := range rest {
			if s := h.status(t).Spaces; len(s) != 1 || s[0].Copies < 3 {
				return false
			}
		}
		return true
	})
	for _, h := range rest {
		h.kill()
		got := siteFiles(h.graph(t, id.String()))
		if len(got) != 2 || got["index.html"] != "третя" || !bytes.Equal([]byte(got["video/big.mp4"]), big) {
			t.Errorf("host %s: %d files, index.html %q", h.dir, len(got), got["index.html"])
		}
	}
	if out := call(t, "site", "list", "--dir", other); !strings.Contains(out, "файлів: 2, 12.0 MiB") {
		t.Errorf("list: %s", out)
	}
}

func TestSiteNeedsIndex(t *testing.T) {
	t.Parallel()
	content := t.TempDir()
	writeSite(t, content, map[string][]byte{"about.html": nil})
	if _, _, err := readSite(content); err == nil {
		t.Error("a site without index.html was accepted")
	}
}
