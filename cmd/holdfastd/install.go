package main

import (
	"bufio"
	"context"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/node"
	"github.com/KolyaSotnichenko/holdfast/internal/store"
)

// service це користувацька служба ОС. root не потрібен (OPS-1, OPS-3a).
type service struct {
	path     string // файл опису служби
	content  func(argv []string) string
	start    [][]string // команди після створення файлу
	stop     [][]string // команди перед видаленням
	after    [][]string // команди після видалення
	empty    []string   // теки, які лишаються порожніми, від внутрішньої до зовнішньої
	leftover []string   // файли, які створює сама ОС
	hint     string
}

const (
	unitName    = "holdfastd.service"
	launchLabel = "com.github.kolyasotnichenko.holdfast"
)

func userService() (*service, error) {
	switch runtime.GOOS {
	case "linux":
		config, err := os.UserConfigDir()
		if err != nil {
			return nil, err
		}
		dir := filepath.Join(config, "systemd", "user")
		wants := filepath.Join(dir, "default.target.wants")
		return &service{
			path: filepath.Join(dir, unitName), content: systemdUnit,
			start: [][]string{{"systemctl", "--user", "daemon-reload"}, {"systemctl", "--user", "enable", "--now", unitName}},
			stop:  [][]string{{"systemctl", "--user", "disable", "--now", unitName}},
			after: [][]string{{"systemctl", "--user", "daemon-reload"}},
			empty: []string{wants, dir, filepath.Dir(dir)}, leftover: []string{filepath.Join(wants, unitName)},
			hint: "Щоб хост працював і тоді, коли ви не ввійшли в систему, виконайте: loginctl enable-linger",
		}, nil
	case "darwin":
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, err
		}
		path := filepath.Join(home, "Library", "LaunchAgents", launchLabel+".plist")
		domain := fmt.Sprintf("gui/%d", os.Getuid())
		return &service{
			path: path, content: launchdPlist,
			start: [][]string{{"launchctl", "bootstrap", domain, path}},
			stop:  [][]string{{"launchctl", "bootout", domain + "/" + launchLabel}},
		}, nil
	}
	return nil, fmt.Errorf("services on %s are not supported yet, use: holdfastd run", runtime.GOOS)
}

func systemdUnit(argv []string) string {
	quoted := make([]string, len(argv))
	for i, a := range argv {
		quoted[i] = `"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`, `%`, `%%`, `$`, `$$`).Replace(a) + `"`
	}
	return `[Unit]
Description=Holdfast host

[Service]
ExecStart=` + strings.Join(quoted, " ") + `
Restart=on-failure
RestartSec=5

[Install]
WantedBy=default.target
`
}

func launchdPlist(argv []string) string {
	var args strings.Builder
	for _, a := range argv {
		args.WriteString("    <string>")
		xml.EscapeText(&args, []byte(a))
		args.WriteString("</string>\n")
	}
	return `<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key>
  <string>` + launchLabel + `</string>
  <key>ProgramArguments</key>
  <array>
` + args.String() + `  </array>
  <key>RunAtLoad</key>
  <true/>
  <key>KeepAlive</key>
  <dict>
    <key>SuccessfulExit</key>
    <false/>
  </dict>
</dict>
</plist>
`
}

func execAll(commands [][]string) error {
	for _, c := range commands {
		if out, err := exec.Command(c[0], c[1:]...).CombinedOutput(); err != nil {
			return fmt.Errorf("%s: %w: %s", strings.Join(c, " "), err, strings.TrimSpace(string(out)))
		}
	}
	return nil
}

func binPath(dir string) string { return filepath.Join(dir, "bin", "holdfastd") }

func (a app) install(_ context.Context, args []string) error {
	fs, dir := a.flags("install")
	var n netFlags
	n.register(fs)
	if err := parse(fs, args, 0); err != nil {
		return err
	}
	svc, err := userService()
	if err != nil {
		return err
	}
	root, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	if _, err := os.Stat(svc.path); err == nil {
		return fmt.Errorf("%s already exists, run holdfastd uninstall or remove it first", svc.path)
	}
	if used, err := node.InUse(hostDir(root)); err != nil || used {
		return errors.Join(errors.New("the host is already running, stop it first: holdfastd stop"), err)
	}
	self, err := os.Executable()
	if err != nil {
		return err
	}
	program := binPath(root)
	if self != program {
		data, err := os.ReadFile(self)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(program), 0o700); err != nil {
			return err
		}
		if err := store.WriteFile(program, data); err != nil {
			return err
		}
		if err := os.Chmod(program, 0o700); err != nil {
			return err
		}
	}
	argv := []string{program, "run", "--dir", root}
	for _, f := range []struct {
		name   string
		values list
	}{{"--listen", n.listen}, {"--announce", n.announce}, {"--bootstrap", n.bootstrap}} {
		for _, v := range f.values {
			argv = append(argv, f.name, v)
		}
	}
	if err := os.MkdirAll(filepath.Dir(svc.path), 0o755); err != nil {
		return err
	}
	if err := store.WriteFile(svc.path, []byte(svc.content(argv))); err != nil {
		return err
	}
	if err := execAll(svc.start); err != nil {
		// Не лишаємо по собі половину служби.
		return errors.Join(err, svc.remove(), errors.New("the service was not installed, use: holdfastd run"))
	}
	fmt.Fprintf(a.out, "Хост запущено як службу. Дані: %s\n", root)
	if svc.hint != "" {
		fmt.Fprintln(a.out, svc.hint)
	}
	return nil
}

// remove зупиняє службу й видаляє її файли.
func (s *service) remove() error {
	stopErr := execAll(s.stop)
	var errs []error
	for _, f := range append([]string{s.path, s.path + store.TempSuffix}, s.leftover...) {
		if err := os.Remove(f); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	for _, d := range s.empty {
		os.Remove(d) // непорожню теку ОС не видалить
	}
	if err := errors.Join(errs...); err != nil {
		return errors.Join(err, stopErr)
	}
	execAll(s.after) // файлів уже немає, решта не важлива
	return nil
}

func (a app) uninstall(_ context.Context, args []string) error {
	fs, dir := a.flags("uninstall")
	yes := fs.Bool("yes", false, "не питати підтвердження")
	if err := parse(fs, args, 0); err != nil {
		return err
	}
	root, err := filepath.Abs(*dir)
	if err != nil {
		return err
	}
	if !*yes {
		fmt.Fprintf(a.out, "Буде видалено службу і все в %s: ключі, чати, сайти й копії чужих даних, які зберігає хост.\n"+
			"Без ключів повернути доступ до своїх просторів неможливо.\nВведіть yes, щоб видалити: ", root)
		answer, _ := bufio.NewReader(io.LimitReader(a.in, 100)).ReadString('\n')
		if strings.TrimSpace(answer) != "yes" {
			fmt.Fprintln(a.out, "Нічого не видалено.")
			return nil
		}
	}
	for _, dir := range []string{chatDir(root), siteDir(root)} {
		if used, err := node.InUse(dir); err == nil && used {
			return errors.New("a chat or a site is still open, close it first")
		}
	}
	if svc, err := userService(); err == nil {
		switch unit, err := os.ReadFile(svc.path); {
		case errors.Is(err, os.ErrNotExist):
		case err != nil:
			return err
		case !strings.Contains(string(unit), svc.program(root)):
			fmt.Fprintf(a.out, "Служба %s належить іншій теці, її не чіпаю.\n", svc.path)
		default:
			if err := svc.remove(); err != nil {
				return err
			}
		}
	}
	// Хост могли запустити й без служби.
	if _, err := node.Call(hostDir(root), node.Request{Cmd: "stop"}); err != nil && !errors.Is(err, node.ErrNotRunning) {
		return err
	}
	for deadline := time.Now().Add(15 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		// Пошкоджена база теж дає помилку, але видалити її можна.
		if used, _ := node.InUse(hostDir(root)); !used {
			break
		}
		if time.Now().After(deadline) {
			return errors.New("the host does not stop, nothing in the data directory was removed")
		}
	}
	left, err := removeData(root)
	if err != nil {
		return err
	}
	if len(left) > 0 {
		fmt.Fprintf(a.out, "Файли, які створив не Holdfast, лишилися:\n  %s\n", strings.Join(left, "\n  "))
	}
	fmt.Fprintln(a.out, "Holdfast видалено.")
	if self, err := os.Executable(); err == nil && self != binPath(root) {
		fmt.Fprintf(a.out, "Лишився тільки файл програми, який ви завантажили: %s\n", self)
	}
	return nil
}

// program повертає рядок, за яким видно, що службу створено для теки root.
func (s *service) program(root string) string {
	line := s.content([]string{binPath(root)})
	for l := range strings.Lines(line) {
		if strings.Contains(l, "bin") {
			return strings.TrimSpace(l)
		}
	}
	return line
}

// removeData видаляє лише відомі файли Holdfast і порожні теки. Повертає те, що
// лишилося (OPS-3).
func removeData(root string) (left []string, err error) {
	files := []string{binPath(root), binPath(root) + store.TempSuffix}
	for _, dir := range []string{hostDir(root), chatDir(root), siteDir(root)} {
		for _, f := range node.Files() {
			files = append(files, filepath.Join(dir, f))
		}
	}
	for _, f := range files {
		if err := os.Remove(f); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
	}
	for _, dir := range []string{filepath.Dir(binPath(root)), hostDir(root), chatDir(root), siteDir(root), root} {
		os.Remove(dir) // непорожню теку ОС не видалить
	}
	err = filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			left = append(left, path)
		}
		return err
	})
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	return left, err
}
