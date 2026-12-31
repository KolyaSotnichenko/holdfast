// Команда holdfastd це вузол Holdfast: хост, який зберігає простори за згодою свого
// оператора, і чат у терміналі.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"math"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/node"
	"github.com/KolyaSotnichenko/holdfast/internal/replica"
)

const usage = `holdfastd: вузол Holdfast

Хост:
  holdfastd run                          запустити хост
  holdfastd allow --owner КЛЮЧ --quota 1GiB
                                         погодитися зберігати простори власника
  holdfastd allow --space ПРОСТІР --quota 1GiB
                                         погодитися зберігати один простір
  holdfastd offer --total 5GiB [--quota 64MiB]
                                         самому давати місце кожному, хто попросить
  holdfastd offer --off                  більше не давати
  holdfastd status                       що хост зберігає і на що погодився
  holdfastd leave ЗГОДА                  скасувати згоду
  holdfastd block [--owner] КЛЮЧ         заборонити простір або власника
  holdfastd unblock КЛЮЧ                 зняти заборону
  holdfastd stop                         зупинити хост

Чат:
  holdfastd chat key                     показати свій ключ
  holdfastd chat create --host КОД ...   створити чат на хостах
  holdfastd chat join ПОСИЛАННЯ          приєднатися до чату
  holdfastd chat open ПРОСТІР            відкрити чат, до якого вже приєдналися
  holdfastd chat list                    показати свої чати

Сайт:
  holdfastd site key                     показати ключ, яким підписуються ваші сайти
  holdfastd site create ТЕКА --host КОД ...
                                         опублікувати теку як новий сайт
  holdfastd site update САЙТ ТЕКА        опублікувати нову версію
  holdfastd site add-host САЙТ КОД       додати хост
  holdfastd site list                    показати свої сайти

Система:
  holdfastd install                      запускати хост під час входу в систему
  holdfastd uninstall                    видалити хост, чат і всі їхні дані
  holdfastd version

Усі команди приймають --dir ТЕКА, типово ~/.holdfast.
Параметри команди: holdfastd КОМАНДА -h
`

// app це одне виконання команди.
type app struct {
	in       io.Reader
	out, err io.Writer
	conf     replica.Config
}

func main() {
	a := app{os.Stdin, os.Stdout, os.Stderr, replica.DefaultConfig}
	os.Exit(a.main(os.Args[1:]))
}

// errUsage: команду викликано неправильно, пояснення вже показано.
var errUsage = errors.New("usage")

func (a app) main(args []string) int {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	commands := map[string]func(context.Context, []string) error{
		"run": a.run, "allow": a.allow, "offer": a.offer, "status": a.status, "leave": a.leave, "block": a.block, "unblock": a.unblock,
		"stop": a.stop, "chat": a.chat, "site": a.site, "install": a.install, "uninstall": a.uninstall, "version": a.version,
	}
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		fmt.Fprint(a.out, usage)
		return 0
	}
	cmd := commands[args[0]]
	if cmd == nil {
		fmt.Fprintf(a.err, "невідома команда %q\n\n%s", args[0], usage)
		return 2
	}
	switch err := cmd(ctx, args[1:]); {
	case err == nil || errors.Is(err, flag.ErrHelp):
		return 0
	case errors.Is(err, errUsage):
		return 2
	case errors.Is(err, node.ErrNotRunning):
		fmt.Fprintf(a.err, "хост не запущено: %v\nЗапустіть його: holdfastd run\n", err)
		return 1
	default:
		fmt.Fprintf(a.err, "помилка: %v\n", err)
		return 1
	}
}

// flags створює набір прапорців команди з --dir.
func (a app) flags(name string) (*flag.FlagSet, *string) {
	fs := flag.NewFlagSet("holdfastd "+name, flag.ContinueOnError)
	fs.SetOutput(a.err)
	return fs, fs.String("dir", defaultDir(), "тека з усіма даними")
}

// parse розбирає аргументи й перевіряє, що після прапорців лишилося рівно n.
func parse(fs *flag.FlagSet, args []string, n int) error {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return errUsage
	}
	if fs.NArg() != n {
		fmt.Fprintf(fs.Output(), "%s: потрібно аргументів після прапорців: %d, а отримано: %d\n", fs.Name(), n, fs.NArg())
		return errUsage
	}
	return nil
}

func defaultDir() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ".holdfast"
	}
	return filepath.Join(home, ".holdfast")
}

func hostDir(dir string) string { return filepath.Join(dir, "host") }
func chatDir(dir string) string { return filepath.Join(dir, "chat") }
func siteDir(dir string) string { return filepath.Join(dir, "site") }

// list це прапорець, який можна повторювати.
type list []string

func (l *list) String() string     { return strings.Join(*l, " ") }
func (l *list) Set(s string) error { *l = append(*l, s); return nil }

// netFlags це мережеві налаштування хоста.
type netFlags struct{ listen, announce, bootstrap list }

func (n *netFlags) register(fs *flag.FlagSet) {
	fs.Var(&n.listen, "listen", "адреса, на якій слухати (можна повторювати), типово порт 4717 для QUIC, WebRTC (браузери) і TCP")
	fs.Var(&n.announce, "announce", "зовнішня адреса, якщо хост за NAT, наприклад /ip4/203.0.113.5/udp/4717/quic-v1")
	fs.Var(&n.bootstrap, "bootstrap", "адреса опорного вузла DHT із /p2p/ (можна повторювати)")
}

var defaultListen = list{
	"/ip4/0.0.0.0/udp/4717/quic-v1", "/ip4/0.0.0.0/udp/4717/webrtc-direct", "/ip4/0.0.0.0/tcp/4717",
	"/ip6/::/udp/4717/quic-v1", "/ip6/::/udp/4717/webrtc-direct", "/ip6/::/tcp/4717",
}

func (a app) run(ctx context.Context, args []string) error {
	fs, dir := a.flags("run")
	var n netFlags
	n.register(fs)
	if err := parse(fs, args, 0); err != nil {
		return err
	}
	if len(n.listen) == 0 {
		n.listen = defaultListen
	}
	logger := log.New(a.err, "", log.LstdFlags)
	h, err := node.OpenHost(node.Options{Dir: hostDir(*dir), Replica: a.conf, Listen: n.listen, Announce: n.announce,
		Bootstrap: n.bootstrap, Logf: logger.Printf})
	if err != nil {
		return err
	}
	defer h.Close()
	fmt.Fprintf(a.out, "Хост працює. Ключ: %s\n", h.ID())
	for _, addr := range h.Addrs() {
		fmt.Fprintf(a.out, "  %s\n", addr)
	}
	select {
	case <-ctx.Done():
	case <-h.StopRequested():
	case <-h.Failed():
		return fmt.Errorf("host stopped, the disk is not reliable: %w", h.Err())
	}
	fmt.Fprintln(a.out, "Зупиняюся.")
	return h.Close()
}

func (a app) allow(_ context.Context, args []string) error {
	fs, dir := a.flags("allow")
	owner := fs.String("owner", "", "ключ власника (holdfastd chat key на його комп'ютері)")
	space := fs.String("space", "", "ідентифікатор одного простору")
	quota := fs.String("quota", "1GiB", "скільки місця дозволити")
	days := fs.Uint("days", 0, "на скільки днів, 0 без обмеження")
	if err := parse(fs, args, 0); err != nil {
		return err
	}
	if (*owner == "") == (*space == "") {
		fmt.Fprintln(a.err, "вкажіть або --owner, або --space")
		return errUsage
	}
	bytes, err := parseSize(*quota)
	if err != nil {
		return err
	}
	req := node.Request{Cmd: "allow", Key: *owner + *space, Owner: *owner != "", Quota: bytes}
	if *days > 0 {
		req.Expires = uint64(time.Now().Add(time.Duration(*days) * 24 * time.Hour).Unix())
	}
	resp, err := node.Call(hostDir(*dir), req)
	if err != nil {
		return err
	}
	fmt.Fprintf(a.err, "Передайте цей код власнику простору:\n")
	fmt.Fprintln(a.out, resp.Code)
	return nil
}

// offer дозволяє хосту самому давати місце тим, хто попросить (HOST-7).
func (a app) offer(_ context.Context, args []string) error {
	fs, dir := a.flags("offer")
	quota := fs.String("quota", "64MiB", "скільки місця дістане одна людина")
	total := fs.String("total", "", "скільки роздати всім разом")
	off := fs.Bool("off", false, "більше не роздавати; вже дані згоди лишаються")
	if err := parse(fs, args, 0); err != nil {
		return err
	}
	if *off == (*total != "") {
		fmt.Fprintln(a.err, "вкажіть або --total, або --off")
		return errUsage
	}
	req := node.Request{Cmd: "offer"}
	if !*off {
		var err error
		if req.Quota, err = parseSize(*quota); err != nil {
			return err
		}
		if req.Total, err = parseSize(*total); err != nil {
			return err
		}
	}
	if _, err := node.Call(hostDir(*dir), req); err != nil {
		return err
	}
	if *off {
		fmt.Fprintln(a.out, "Хост більше не роздає місце. Дані тих, хто вже має згоду, лишаються.")
	} else {
		fmt.Fprintf(a.out, "Хост сам даватиме до %s кожному, хто попросить, разом не більше %s.\nВи зберігатимете дані незнайомців. Подивитися: holdfastd status. Заборонити й видалити: holdfastd block --owner КЛЮЧ\n",
			formatSize(req.Quota), formatSize(req.Total))
	}
	return nil
}

func (a app) status(_ context.Context, args []string) error {
	fs, dir := a.flags("status")
	asJSON := fs.Bool("json", false, "вивести JSON")
	if err := parse(fs, args, 0); err != nil {
		return err
	}
	resp, err := node.Call(hostDir(*dir), node.Request{Cmd: "status"})
	if err != nil {
		return err
	}
	s := resp.Status
	if *asJSON {
		enc := json.NewEncoder(a.out)
		enc.SetIndent("", "  ")
		return enc.Encode(s)
	}
	fmt.Fprintf(a.out, "Ключ хоста: %s\n", s.Node)
	if o := s.Offer; o != nil {
		fmt.Fprintf(a.out, "Роздаю місце: до %s людині, обіцяно %s з %s, людей: %d\n", formatSize(o.Quota),
			formatSize(o.Promised), formatSize(o.Total), o.People)
	}
	fmt.Fprintf(a.out, "\nЗгоди: %d\n", len(s.Grants))
	for _, g := range s.Grants {
		what := "простір " + g.Space
		if g.Owner != "" {
			what = "власник " + g.Owner
		}
		fmt.Fprintf(a.out, "  %s\n    %s, до %s", g.ID, what, formatSize(g.Quota))
		if g.Expires != 0 {
			fmt.Fprintf(a.out, ", діє до %s", time.Unix(int64(g.Expires), 0).Format(time.DateTime))
		}
		if g.Offered {
			fmt.Fprint(a.out, ", хост дав сам")
		}
		if g.Withdrawn {
			fmt.Fprint(a.out, ", скасовано")
		}
		fmt.Fprintln(a.out)
	}
	fmt.Fprintf(a.out, "\nПростори на диску: %d\n", len(s.Spaces))
	for _, sp := range s.Spaces {
		state := fmt.Sprintf("повних копій на зв'язку: %d з %d", sp.Copies, sp.Want)
		if sp.Degraded {
			state += ", бракує живих хостів"
		}
		fmt.Fprintf(a.out, "  %s\n    операцій: %d, %s, активних хостів: %d, %s\n", sp.Space, sp.Ops,
			formatSize(uint64(sp.Bytes)), len(sp.Active), state)
	}
	return nil
}

// simple виконує команду, якій потрібен лише один ключ.
func (a app) simple(cmd string, args []string, done string) error {
	fs, dir := a.flags(cmd)
	owner := new(bool)
	if cmd == "block" {
		owner = fs.Bool("owner", false, "КЛЮЧ це власник, а не простір")
	}
	if err := parse(fs, args, 1); err != nil {
		return err
	}
	if _, err := node.Call(hostDir(*dir), node.Request{Cmd: cmd, Key: fs.Arg(0), Owner: *owner}); err != nil {
		return err
	}
	fmt.Fprintln(a.out, done)
	return nil
}

func (a app) leave(_ context.Context, args []string) error {
	return a.simple("leave", args, "Згоду скасовано. Ще добу хост віддаватиме дані іншим, а потім видалить їх.")
}

func (a app) block(_ context.Context, args []string) error {
	return a.simple("block", args, "Заборонено. Дані видалено.")
}

func (a app) unblock(_ context.Context, args []string) error {
	return a.simple("unblock", args, "Заборону знято. Щоб зберігати знову, потрібна нова згода.")
}

func (a app) stop(_ context.Context, args []string) error {
	fs, dir := a.flags("stop")
	if err := parse(fs, args, 0); err != nil {
		return err
	}
	_, err := node.Call(hostDir(*dir), node.Request{Cmd: "stop"})
	return err
}

func (a app) version(context.Context, []string) error {
	version := "невідома"
	if info, ok := debug.ReadBuildInfo(); ok {
		version = info.Main.Version
	}
	fmt.Fprintf(a.out, "holdfastd %s\n", version)
	return nil
}

var sizeUnits = []struct {
	name string
	size uint64
}{{"TiB", 1 << 40}, {"GiB", 1 << 30}, {"MiB", 1 << 20}, {"KiB", 1 << 10},
	{"TB", 1e12}, {"GB", 1e9}, {"MB", 1e6}, {"KB", 1e3}, {"B", 1}}

// parseSize розбирає розмір на зразок 500MB, 1.5GiB або 1024.
func parseSize(s string) (uint64, error) {
	number, unit := strings.TrimSpace(s), uint64(1)
	for _, u := range sizeUnits {
		if n, ok := strings.CutSuffix(number, u.name); ok {
			number, unit = strings.TrimSpace(n), u.size
			break
		}
	}
	v, err := strconv.ParseFloat(number, 64)
	if v *= float64(unit); err != nil || !(v >= 1 && v < math.MaxInt64) {
		return 0, fmt.Errorf("bad size %q, want something like 1GiB", s)
	}
	return uint64(v), nil
}

func formatSize(n uint64) string {
	for _, u := range sizeUnits[:4] {
		if n >= u.size {
			return fmt.Sprintf("%.1f %s", float64(n)/float64(u.size), u.name)
		}
	}
	return fmt.Sprintf("%d B", n)
}
