package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/chat"
	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/node"
	"github.com/KolyaSotnichenko/holdfast/internal/replica"
	"github.com/KolyaSotnichenko/holdfast/internal/store"
)

// Тести запускають справжні процеси: цей самий тестовий файл, який із такою змінною
// середовища працює як holdfastd зі стиснутим часом (D-29).
const asDaemon = "HOLDFAST_TEST_DAEMON"

// speedup каже, у скільки разів стиснуто час. HOLDFAST_TEST_SPEEDUP=1 запускає тести
// зі справжніми строками, тоді T-NET-1 триває понад 10 хвилин.
var speedup = func() time.Duration {
	if n, err := strconv.Atoi(os.Getenv("HOLDFAST_TEST_SPEEDUP")); err == nil && n > 0 {
		return time.Duration(n)
	}
	return 20
}()

func TestMain(m *testing.M) {
	if os.Getenv(asDaemon) != "" {
		conf := replica.DefaultConfig.Faster(speedup)
		// Браузер нагадує про себе раз на справжні 60 с. Стиснута підписка закінчувалася б
		// раніше, і про нову операцію він дізнавався б лише під час наступної звірки.
		conf.Subscribed = replica.DefaultConfig.Subscribed
		a := app{os.Stdin, os.Stdout, os.Stderr, conf}
		os.Exit(a.main(os.Args[1:]))
	}
	os.Exit(m.Run())
}

func command(args ...string) *exec.Cmd {
	cmd := exec.Command(os.Args[0], args...)
	cmd.Env = append(os.Environ(), asDaemon+"=1")
	return cmd
}

// call виконує коротку команду й повертає її stdout.
func call(t *testing.T, args ...string) string {
	t.Helper()
	cmd := command(args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("holdfastd %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

// proc це запущений процес, вивід якого запам'ятовується.
type proc struct {
	*exec.Cmd
	in   io.WriteCloser
	done chan struct{}

	mu    sync.Mutex
	lines []string
}

func launch(t *testing.T, args ...string) *proc {
	t.Helper()
	p := &proc{Cmd: command(args...), done: make(chan struct{})}
	var err error
	if p.in, err = p.StdinPipe(); err != nil {
		t.Fatal(err)
	}
	out, err := p.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	p.Stderr = p.Stdout
	if err := p.Start(); err != nil {
		t.Fatal(err)
	}
	go func() {
		defer close(p.done)
		for s := bufio.NewScanner(out); s.Scan(); {
			p.mu.Lock()
			p.lines = append(p.lines, s.Text())
			p.mu.Unlock()
		}
		p.Wait()
	}()
	t.Cleanup(func() {
		p.kill()
		if t.Failed() {
			t.Logf("holdfastd %s:\n%s", strings.Join(args, " "), strings.Join(tail(p.output(), 30), "\n"))
		}
	})
	return p
}

func tail(lines []string, n int) []string { return lines[max(0, len(lines)-n):] }

// kill це kill -9.
func (p *proc) kill() {
	p.Process.Kill()
	<-p.done
}

func (p *proc) output() []string {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.lines)
}

// find повертає перші групи всіх рядків, які відповідають виразу.
func (p *proc) find(re *regexp.Regexp) (out []string) {
	for _, l := range p.output() {
		if m := re.FindStringSubmatch(l); m != nil {
			out = append(out, m[1])
		}
	}
	return out
}

func (p *proc) say(t *testing.T, lines ...string) {
	t.Helper()
	if _, err := io.WriteString(p.in, strings.Join(lines, "\n")+"\n"); err != nil {
		t.Fatal(err)
	}
}

func until(t *testing.T, limit time.Duration, what string, done func() bool) {
	t.Helper()
	for end := time.Now().Add(limit); time.Now().Before(end); time.Sleep(30 * time.Millisecond) {
		if done() {
			return
		}
	}
	t.Fatalf("%s: not in %s", what, limit)
}

var (
	reSpace  = regexp.MustCompile(`^· Чат ([0-9a-f]{64})\.`)
	reSaved  = regexp.MustCompile(`^· ✓ збережено, хостів: \d+: (.*)$`)
	reInvite = regexp.MustCompile(`^· Посилання: (hfspace1\..*)$`)
	reText   = regexp.MustCompile(`^\d\d\.\d\d \d\d:\d\d \[[^\]]+\] (.*)$`)
)

// testHost це хост, який можна вбивати й запускати знову на тому самому порту.
type testHost struct {
	*proc
	dir    string
	listen []string
}

func startHost(t *testing.T) *testHost {
	t.Helper()
	h := &testHost{dir: t.TempDir(), listen: []string{"/ip4/127.0.0.1/udp/0/quic-v1", "/ip4/127.0.0.1/tcp/0"}}
	h.start(t)
	h.listen = nil
	for _, a := range h.status(t).Addrs {
		base, _, _ := strings.Cut(a, "/p2p/")
		h.listen = append(h.listen, base)
	}
	return h
}

func (h *testHost) start(t *testing.T) {
	t.Helper()
	args := []string{"run", "--dir", h.dir}
	for _, l := range h.listen {
		args = append(args, "--listen", l)
	}
	h.proc = launch(t, args...)
	until(t, 30*time.Second, "host started", func() bool {
		_, err := node.Call(hostDir(h.dir), node.Request{Cmd: "status"})
		return err == nil
	})
}

func (h *testHost) status(t *testing.T) (s node.HostStatus) {
	t.Helper()
	if err := json.Unmarshal([]byte(call(t, "status", "--json", "--dir", h.dir)), &s); err != nil {
		t.Fatal(err)
	}
	return s
}

// graph читає простір просто з файлу бази. Хост має бути зупинено.
func (h *testHost) graph(t *testing.T, space string) *core.Graph {
	t.Helper()
	b, err := store.OpenBolt(filepath.Join(hostDir(h.dir), "data.db"), func(f func()) { f() })
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	if err := b.Check(); err != nil {
		t.Fatal(err)
	}
	records, _, err := b.Load()
	if err != nil {
		t.Fatal(err)
	}
	var g *core.Graph
	for _, r := range records {
		if r.Space.String() != space {
			continue
		}
		op, err := core.Decode(r.Raw)
		if err != nil {
			t.Fatal(err)
		}
		if g == nil {
			g, err = core.NewGraph(op, core.Limits{}, nil)
		} else {
			_, err = g.Add(op)
		}
		if err != nil {
			t.Fatal(err)
		}
	}
	return g
}

// texts повертає повідомлення чату в канонічному порядку.
func texts(g *core.Graph) (out []string) {
	if g == nil {
		return nil
	}
	for _, id := range g.Effective() {
		if op := g.Get(id); op.Kind() == core.KindData {
			m, err := chat.Decode(op.Payload())
			if err != nil {
				panic(err)
			}
			out = append(out, m.Text)
		}
	}
	return out
}

// createChat створює незашифрований чат: його можна читати за самим посиланням.
func createChat(t *testing.T, hosts []*testHost, args ...string) (owner *proc, dir, space string) {
	t.Helper()
	return createPrivateChat(t, hosts, append(args, "--plain")...)
}

// createPrivateChat створює чат власника на хостах і чекає, доки він відкриється.
func createPrivateChat(t *testing.T, hosts []*testHost, args ...string) (owner *proc, dir, space string) {
	t.Helper()
	dir = t.TempDir()
	key := call(t, "chat", "key", "--dir", dir)
	args = append([]string{"chat", "create", "--dir", dir, "--name", "Власник"}, args...)
	for _, h := range hosts {
		args = append(args, "--host", call(t, "allow", "--dir", h.dir, "--owner", key, "--quota", "100MiB"))
	}
	owner = launch(t, args...)
	until(t, 30*time.Second, "chat created", func() bool { return len(owner.find(reSpace)) == 1 })
	return owner, dir, owner.find(reSpace)[0]
}

func (p *proc) invite(t *testing.T) string {
	t.Helper()
	n := len(p.find(reInvite))
	p.say(t, "/invite")
	until(t, 30*time.Second, "invite", func() bool { return len(p.find(reInvite)) > n })
	return p.find(reInvite)[n]
}

// T-NET-1 (NET-1, NET-4): приймальний тест M1 на п'яти справжніх процесах. R = 3,
// W = 2, 100 повідомлень. Одразу після останнього «збережено» два активні хости
// вбито, а їхні диски стерто.
func TestNET1Acceptance(t *testing.T) {
	t.Parallel()
	const n = 100
	started := time.Now()
	phase := func(what string) { t.Logf("%6.1f s: %s", time.Since(started).Seconds(), what) }
	var hosts []*testHost
	byID := map[string]*testHost{}
	for range 5 {
		h := startHost(t)
		hosts = append(hosts, h)
		byID[h.status(t).Node] = h
	}
	owner, _, space := createChat(t, hosts)
	find := func(h *testHost) *node.SpaceStatus {
		for _, s := range h.status(t).Spaces {
			if s.Space == space {
				return &s
			}
		}
		return nil
	}
	holders := func(alive []*testHost) (out []*testHost) {
		for _, h := range alive {
			if s := find(h); s != nil && s.Ops == n+3 { // разом із genesis, hosts і ключем запрошення
				out = append(out, h)
			}
		}
		return out
	}
	until(t, 30*time.Second, "space on the hosts", func() bool {
		return slices.ContainsFunc(hosts, func(h *testHost) bool { return find(h) != nil })
	})
	phase("space is on the hosts")
	link := owner.invite(t)
	var want []string
	for i := range n {
		want = append(want, fmt.Sprintf("повідомлення %d", i))
	}
	owner.say(t, want...)
	until(t, 60*time.Second, "all messages saved", func() bool { return len(owner.find(reSaved)) == n })
	phase("all messages saved")

	var active []string
	for _, h := range hosts {
		if s := find(h); s != nil {
			active = s.Active
		}
	}
	if len(active) != 3 {
		t.Fatalf("active set is %v", active)
	}
	for _, id := range active[:2] {
		byID[id].kill()
	}
	killed := time.Now()
	for _, id := range active[:2] {
		if err := os.RemoveAll(hostDir(byID[id].dir)); err != nil {
			t.Fatal(err)
		}
	}
	alive := slices.DeleteFunc(slices.Clone(hosts), func(h *testHost) bool {
		return h == byID[active[0]] || h == byID[active[1]]
	})
	down := replica.DefaultConfig.Down / speedup
	copies := 0
	until(t, down+time.Minute, "three full copies", func() bool {
		if n := len(holders(alive)); n != copies {
			copies = n
			t.Logf("full copies: %d, %s after the loss (T_down is %s)", n, time.Since(killed).Round(time.Millisecond), down)
		}
		return copies == 3
	})

	phase("repaired")

	// Новий читач знає лише старе посилання, де дві адреси з трьох уже мертві.
	reader := launch(t, "chat", "join", "--dir", t.TempDir(), "--history", "-1", link)
	until(t, 60*time.Second, "reader got everything", func() bool { return len(reader.find(reText)) >= n })
	phase("reader got everything")
	got := reader.find(reText)
	if !slices.Equal(slices.Sorted(slices.Values(got)), slices.Sorted(slices.Values(want))) {
		t.Errorf("reader sees %d messages, not the %d written", len(got), n)
	}
	owner.say(t, "/history")
	until(t, 30*time.Second, "history of the owner", func() bool { return len(owner.find(reText)) == n })
	if !slices.Equal(owner.find(reText), got) {
		t.Error("owner and reader show different order")
	}

	// Те саме на дисках, без посередництва процесів.
	for _, h := range alive {
		h.kill()
	}
	for _, h := range alive {
		if on := texts(h.graph(t, space)); !slices.Equal(on, got) {
			t.Errorf("disk of a host has %d messages or another order", len(on))
		}
	}
}

// T-STORE-2 (STORE-2, INV-2): хост убивають посеред запису. Усе, про що чат сказав
// «збережено», є в його базі одразу після кожного вбивства.
func TestSTORE2KillHostDuringWrites(t *testing.T) {
	t.Parallel()
	host := startHost(t)
	owner, _, space := createChat(t, []*testHost{host}, "--copies", "1", "--receipts", "1")
	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			case <-time.After(time.Millisecond):
				if _, err := fmt.Fprintf(owner.in, "запис %d\n", i); err != nil {
					return
				}
			}
		}
	})
	defer wg.Wait()
	defer close(stop)
	const kills = 30
	saved := 0
	for i := range kills {
		until(t, 60*time.Second, "new writes saved", func() bool { return len(owner.find(reSaved)) > saved })
		time.Sleep(time.Duration(i*5) * time.Millisecond)
		host.kill()
		time.Sleep(100 * time.Millisecond) // квитанції, які вже в дорозі, теж рахуються
		confirmed := owner.find(reSaved)
		saved = len(confirmed)
		on := map[string]bool{}
		for _, text := range texts(host.graph(t, space)) {
			on[text] = true
		}
		for _, text := range confirmed {
			if !on[text] {
				t.Fatalf("kill %d: %q was reported as saved, but it is not on the disk", i, text)
			}
		}
		host.start(t)
	}
	t.Logf("%d writes confirmed over %d kills", saved, kills)
}

// Запрошений бачить чат, але пише лише з дозволу власника. Після відкликання знову
// не може.
func TestChatPermissions(t *testing.T) {
	t.Parallel()
	hosts := []*testHost{startHost(t), startHost(t)}
	owner, _, _ := createChat(t, hosts, "--copies", "2")
	owner.say(t, "перше")
	until(t, 30*time.Second, "saved", func() bool { return len(owner.find(reSaved)) == 1 })

	dir := t.TempDir()
	key := call(t, "chat", "key", "--dir", dir)
	guest := launch(t, "chat", "join", "--dir", dir, "--name", "Гість", owner.invite(t))
	sees := func(p *proc, text string) func() bool {
		return func() bool { return slices.Contains(p.find(reText), text) }
	}
	until(t, 30*time.Second, "guest sees the chat", sees(guest, "перше"))
	denied := regexp.MustCompile(`^· (У вас немає на це права).*` + key)
	guest.say(t, "без дозволу")
	until(t, 30*time.Second, "refusal", func() bool { return len(guest.find(denied)) == 1 })

	owner.say(t, "/allow "+key)
	until(t, 60*time.Second, "guest may write", func() bool {
		guest.say(t, "з дозволом")
		time.Sleep(200 * time.Millisecond)
		return sees(owner, "з дозволом")()
	})
	owner.say(t, "/revoke "+key)
	n := len(guest.find(denied))
	until(t, 60*time.Second, "guest is revoked", func() bool {
		guest.say(t, "після відкликання")
		time.Sleep(200 * time.Millisecond)
		return len(guest.find(denied)) > n
	})

	// Кінець вводу: процес дочікується збереження й завершується сам.
	owner.say(t, "останнє")
	owner.in.Close()
	select {
	case <-owner.done:
	case <-time.After(30 * time.Second):
		t.Fatal("chat did not exit at the end of input")
	}
	if !owner.ProcessState.Success() || !slices.Contains(owner.find(reSaved), "останнє") {
		t.Errorf("exit %v, saved %v", owner.ProcessState, owner.find(reSaved))
	}
}

// ACL-9…ACL-11, PRIV-1, PRIV-5: гість просить доступ до зашифрованого чату за запрошенням,
// власник бачить ім'я й дозволяє. Гість читає історію, а в базі хостів її тексту немає.
func TestChatInvite(t *testing.T) {
	t.Parallel()
	hosts := []*testHost{startHost(t), startHost(t)}
	owner, _, _ := createPrivateChat(t, hosts, "--copies", "2")
	owner.say(t, "таємниця-до")
	owner.say(t, "/invite")
	invite := regexp.MustCompile(`Запрошення: (hfinvite1\.\S+)`)
	until(t, 30*time.Second, "invite", func() bool { return len(owner.find(invite)) == 1 })
	guest := launch(t, "chat", "join", "--dir", t.TempDir(), "--name", "Гість", owner.find(invite)[0])
	asks := regexp.MustCompile(`^· Гість·[0-9a-f]{8} просить доступ\. Дозволити: /allow ([0-9a-f]{64})`)
	until(t, 60*time.Second, "request", func() bool { return len(owner.find(asks)) == 1 })
	if slices.Contains(guest.find(reText), "таємниця-до") {
		t.Error("the guest reads before being let in")
	}
	owner.say(t, "/allow "+owner.find(asks)[0])
	until(t, 60*time.Second, "guest may write", func() bool {
		guest.say(t, "дякую")
		time.Sleep(200 * time.Millisecond)
		return slices.Contains(owner.find(reText), "дякую")
	})
	until(t, 60*time.Second, "guest reads the history", func() bool { return slices.Contains(guest.find(reText), "таємниця-до") })
	until(t, 60*time.Second, "saved", func() bool { return slices.Contains(owner.find(reSaved), "таємниця-до") })
	for _, h := range hosts {
		raw, err := os.ReadFile(filepath.Join(h.dir, "host", "data.db"))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(raw, []byte("payload")) {
			t.Error("the host has no operations")
		}
		for _, secret := range []string{"таємниця-до", "дякую", "Гість"} {
			if bytes.Contains(raw, []byte(secret)) {
				t.Errorf("the database of a host contains %q", secret)
			}
		}
	}
}

// HOST-7: команда offer вмикає й вимикає роздачу місця.
func TestOfferCommand(t *testing.T) {
	t.Parallel()
	h := startHost(t)
	call(t, "offer", "--dir", h.dir, "--quota", "1MiB", "--total", "10MiB")
	if s := call(t, "status", "--dir", h.dir); !strings.Contains(s, "Роздаю місце: до 1.0 MiB людині, обіцяно 0 B з 10.0 MiB, людей: 0") {
		t.Errorf("status:\n%s", s)
	}
	call(t, "offer", "--dir", h.dir, "--off")
	if s := call(t, "status", "--dir", h.dir); strings.Contains(s, "Роздаю") {
		t.Errorf("status:\n%s", s)
	}
}

// files повертає всі файли й посилання під теками.
func files(t *testing.T, roots ...string) (out []string) {
	t.Helper()
	for _, root := range roots {
		if err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() {
				out = append(out, path)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	return out
}

// fakeSystemctl робить те, що для нас робить systemd: запускає ExecStart і тримає
// посилання в default.target.wants. Справжньої користувацької сесії systemd у CI
// немає.
const fakeSystemctl = `#!/bin/sh
echo "$@" >> "$FAKE_STATE/log"
dir="$HOME/.config/systemd/user"
case "$2 $3" in
"enable --now")
  mkdir -p "$dir/default.target.wants"
  ln -s "$dir/$4" "$dir/default.target.wants/$4"
  eval "exec $(sed -n 's/^ExecStart=//p' "$dir/$4")" > "$FAKE_STATE/out" 2>&1 &
  echo $! > "$FAKE_STATE/pid" ;;
"disable --now")
  kill "$(cat "$FAKE_STATE/pid")"
  rm "$dir/default.target.wants/$4" ;;
esac
`

// T-OPS-1 (OPS-3): після uninstall не лишається жодного файлу ні в домівці, ні в
// тимчасовій теці.
func TestOPS1UninstallLeavesNothing(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("the fake service manager imitates systemd")
	}
	home, tmp, state := t.TempDir(), t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(state, "systemctl"), []byte(fakeSystemctl), 0o755); err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{"HOME": home, "XDG_CONFIG_HOME": "", "TMPDIR": tmp, "FAKE_STATE": state,
		"PATH": state + ":" + os.Getenv("PATH")} {
		t.Setenv(k, v)
	}
	own := filepath.Join(home, ".bashrc")
	if err := os.WriteFile(own, []byte("# own file"), 0o600); err != nil {
		t.Fatal(err)
	}
	call(t, "install", "--listen", "/ip4/127.0.0.1/udp/0/quic-v1")
	dir := filepath.Join(home, ".holdfast")
	until(t, 30*time.Second, "service started", func() bool {
		_, err := node.Call(hostDir(dir), node.Request{Cmd: "status"})
		return err == nil
	})
	if out, err := command("install").CombinedOutput(); err == nil {
		t.Errorf("second install succeeded: %s", out)
	}
	code := call(t, "allow", "--owner", call(t, "chat", "key"))
	create := command("chat", "create", "--copies", "1", "--receipts", "1", "--host", code)
	create.Stdin = strings.NewReader("привіт\n")
	if out, err := create.CombinedOutput(); err != nil || !strings.Contains(string(out), "збережено") {
		t.Fatalf("chat: %v\n%s", err, out)
	}
	if out := call(t, "status"); !strings.Contains(out, "Простори на диску: 1") {
		t.Errorf("status: %s", out)
	}
	if n := len(files(t, dir)); n < 8 {
		t.Errorf("only %d files in the data directory", n)
	}

	refused := command("uninstall")
	refused.Stdin = strings.NewReader("no\n")
	if err := refused.Run(); err != nil || len(files(t, dir)) == 0 {
		t.Errorf("uninstall ignored the answer: %v", err)
	}
	call(t, "uninstall", "--yes")
	if left := files(t, home, tmp); !slices.Equal(left, []string{own}) {
		t.Errorf("left after uninstall: %v", left)
	}
	if _, err := os.Stat(dir); !os.IsNotExist(err) {
		t.Errorf("data directory still exists: %v", err)
	}
	log, _ := os.ReadFile(filepath.Join(state, "log"))
	if !strings.Contains(string(log), "disable --now "+unitName) {
		t.Errorf("service was not disabled: %s", log)
	}
}

// T-OPS-3 (OPS-3): хост запущено без служби, а в теці є чужий файл.
func TestOPS3UninstallKeepsForeignFiles(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", "")
	h := startHost(t)
	foreign := filepath.Join(h.dir, "diary.txt")
	if err := os.WriteFile(foreign, []byte("text"), 0o600); err != nil {
		t.Fatal(err)
	}
	if out := call(t, "uninstall", "--yes", "--dir", h.dir); !strings.Contains(out, foreign) {
		t.Errorf("uninstall does not mention the file: %s", out)
	}
	select {
	case <-h.done:
	case <-time.After(10 * time.Second):
		t.Error("host is still running")
	}
	if left := files(t, h.dir); !slices.Equal(left, []string{foreign}) {
		t.Errorf("left: %v", left)
	}
}

// Звичайна зупинка за сигналом і командою.
func TestHostStops(t *testing.T) {
	t.Parallel()
	for name, stop := range map[string]func(h *testHost){
		"SIGTERM": func(h *testHost) { h.Process.Signal(syscall.SIGTERM) },
		"command": func(h *testHost) { call(t, "stop", "--dir", h.dir) },
	} {
		h := startHost(t)
		stop(h)
		select {
		case <-h.done:
			if !h.ProcessState.Success() {
				t.Errorf("%s: %v", name, h.ProcessState)
			}
		case <-time.After(15 * time.Second):
			t.Errorf("%s: still running", name)
		}
	}
}

func TestParseSize(t *testing.T) {
	for in, want := range map[string]uint64{"1GiB": 1 << 30, "1.5 KiB": 1536, "500MB": 5e8, "10": 10, "7B": 7} {
		if got, err := parseSize(in); err != nil || got != want {
			t.Errorf("parseSize(%q) = %d, %v", in, got, err)
		}
	}
	for _, in := range []string{"", "GiB", "-1GiB", "0", "NaN", "1e30TiB", "1XB"} {
		if got, err := parseSize(in); err == nil {
			t.Errorf("parseSize(%q) = %d", in, got)
		}
	}
}

func TestSystemdQuoting(t *testing.T) {
	unit := systemdUnit([]string{`/home/a b/50%/$x"y\z`})
	if want := `ExecStart="/home/a b/50%%/$$x\"y\\z"`; !strings.Contains(unit, want) {
		t.Errorf("unit has no %s:\n%s", want, unit)
	}
}
