package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"path"
	"strings"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/link"
	"github.com/KolyaSotnichenko/holdfast/internal/net"
	"github.com/KolyaSotnichenko/holdfast/internal/node"
	"github.com/KolyaSotnichenko/holdfast/internal/replica"
	"github.com/KolyaSotnichenko/holdfast/internal/site"
)

// viewer це сторінка, яка показує сайти з мережі Holdfast.
const viewer = "https://kolyasotnichenko.github.io/holdfast/site.html"

// siteTypes: таблиця своя, бо таблиця ОС на різних комп'ютерах різна.
var siteTypes = map[string]string{
	".html": "text/html", ".htm": "text/html", ".css": "text/css", ".js": "text/javascript", ".mjs": "text/javascript",
	".json": "application/json", ".map": "application/json", ".webmanifest": "application/manifest+json",
	".txt": "text/plain", ".md": "text/plain", ".xml": "application/xml", ".csv": "text/csv", ".pdf": "application/pdf",
	".svg": "image/svg+xml", ".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif",
	".webp": "image/webp", ".avif": "image/avif", ".ico": "image/x-icon", ".wasm": "application/wasm",
	".woff": "font/woff", ".woff2": "font/woff2", ".ttf": "font/ttf", ".otf": "font/otf",
	".mp3": "audio/mpeg", ".ogg": "audio/ogg", ".wav": "audio/wav", ".mp4": "video/mp4", ".webm": "video/webm",
}

// readSite читає теку сайту. Приховані файли, наприклад .env і .git, не публікує ніколи:
// сайт бачать усі, а видалити з нього нічого не можна (OP-7).
func readSite(dir string) (files []site.Source, skipped []string, err error) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, nil, err
	}
	defer root.Close()
	total := int64(0)
	err = fs.WalkDir(root.FS(), ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || name == "." {
			return err
		}
		if strings.HasPrefix(d.Name(), ".") {
			skipped = append(skipped, name)
			if d.IsDir() {
				return fs.SkipDir
			}
			return nil
		}
		if d.IsDir() {
			return nil
		}
		if !d.Type().IsRegular() {
			skipped = append(skipped, name)
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		if total += info.Size(); total > site.MaxBytes || len(files) == site.MaxFiles {
			return fmt.Errorf("сайт завеликий: межа %s і %d файлів", formatSize(site.MaxBytes), site.MaxFiles)
		}
		data, err := root.ReadFile(name)
		if err != nil {
			return err
		}
		kind := siteTypes[strings.ToLower(path.Ext(name))]
		if kind == "" {
			kind = "application/octet-stream"
		}
		files = append(files, site.Source{Path: name, Type: kind, Data: data})
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	for _, f := range files {
		if f.Path == "index.html" {
			return files, skipped, nil
		}
	}
	return nil, nil, fmt.Errorf("у теці %s немає index.html, з якого відкривається сайт", dir)
}

func (a app) site(ctx context.Context, args []string) error {
	if len(args) == 0 {
		fmt.Fprint(a.err, usage)
		return errUsage
	}
	sub, args := args[0], args[1:]
	fs, dir := a.flags("site " + sub)
	switch sub {
	case "key":
		if err := parse(fs, args, 0); err != nil {
			return err
		}
		key, err := node.UserKey(siteDir(*dir))
		if err == nil {
			fmt.Fprintln(a.out, key)
		}
		return err
	case "create", "update", "add-host", "list":
	default:
		fmt.Fprintf(a.err, "невідома команда сайту %q\n\n%s", sub, usage)
		return errUsage
	}

	var hosts, bootstrap list
	m := core.Manifest{}
	page := fs.String("viewer", viewer, "адреса сторінки, яка показує сайти")
	fs.Var(&bootstrap, "bootstrap", "адреса опорного вузла DHT із /p2p/ (можна повторювати)")
	if sub == "create" {
		fs.Var(&hosts, "host", "код згоди від хоста (повторіть для кожного)")
		fs.Uint64Var(&m.R, "copies", 3, "скільки копій тримати")
		fs.Uint64Var(&m.W, "receipts", 2, "скільки хостів мають підтвердити запис, щоб сайт вважався збереженим")
	}
	// Теку зручно назвати першою, а прапорці після неї.
	names, err := interleaved(fs, args)
	if err != nil {
		return err
	}
	if want := map[string]int{"create": 1, "update": 2, "add-host": 2, "list": 0}[sub]; len(names) != want {
		fmt.Fprintf(a.err, "%s: потрібно аргументів, крім прапорців: %d, а отримано: %d\n", fs.Name(), want, len(names))
		return errUsage
	}
	if sub == "create" && (m.R > core.MaxPool || m.W > m.R || m.W < 1) {
		return fmt.Errorf("need 1 <= receipts <= copies <= %d", core.MaxPool)
	}
	var files []site.Source
	if sub == "create" || sub == "update" {
		var skipped []string
		if files, skipped, err = readSite(names[len(names)-1]); err != nil {
			return err
		}
		if len(skipped) > 0 {
			fmt.Fprintf(a.err, "Не публікую приховане й посилання: %s\n", strings.Join(skipped, ", "))
		}
	}

	client, err := node.OpenClient(node.Options{Dir: siteDir(*dir), Replica: a.conf, Bootstrap: bootstrap,
		Logf: func(string, ...any) {}}, func(replica.Event) {})
	if err != nil {
		return err
	}
	defer client.Close()
	p := publisher{app: a, client: client}
	switch sub {
	case "list":
		return p.list()
	case "create":
		if p.space, err = client.Create(m, nil, hosts); err != nil {
			return err
		}
		if uint64(len(hosts)) < m.R {
			fmt.Fprintf(a.err, "Хостів %d, а копій потрібно %d: сайт працюватиме, але без запасу.\n", len(hosts), m.R)
		}
	default:
		if err := p.open(ctx, names[0]); err != nil {
			return err
		}
	}
	if sub == "add-host" {
		if err := client.AddHosts(p.space, []string{names[1]}); err != nil {
			return err
		}
	} else if err := p.publish(files); err != nil {
		return err
	}
	if err := p.wait(ctx); err != nil {
		return err
	}
	invite, err := client.Link(p.space)
	if err != nil {
		return err
	}
	fmt.Fprintf(a.err, "Сайт %s\nПосилання, за яким його відкриє кожен:\n", p.space)
	fmt.Fprintf(a.out, "%s#%s\n", *page, invite)
	return nil
}

// interleaved розбирає аргументи, серед яких прапорці можуть іти після імен.
func interleaved(fs *flag.FlagSet, args []string) (names []string, err error) {
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return nil, err
			}
			return nil, errUsage
		}
		if fs.NArg() == 0 {
			return names, nil
		}
		names, args = append(names, fs.Arg(0)), fs.Args()[1:]
	}
}

// publisher це одна публікація.
type publisher struct {
	app
	client *node.Client
	space  core.ID
}

func (p *publisher) list() error {
	return p.client.Do(func(r *replica.Client) error {
		for _, id := range r.Spaces() {
			sp := r.Space(id)
			_, unsaved := r.Queued(id)
			files, size := 0, 0
			if sp.Graph() != nil {
				if v := site.Latest(sp.Graph()); v != nil {
					files = len(v.Files)
					for _, f := range v.Files {
						size += f.Size
					}
				}
			}
			fmt.Fprintf(p.out, "%s  файлів: %d, %s, з усіма версіями: %s, ще не збережено записів: %d\n", id, files,
				formatSize(uint64(size)), formatSize(uint64(sp.Bytes())), unsaved)
		}
		return nil
	})
}

// open відкриває свій сайт за ідентифікатором або посиланням. За посиланням спершу
// отримує всі його операції: нова версія має бути поверх них.
func (p *publisher) open(ctx context.Context, name string) (err error) {
	if _, after, ok := strings.Cut(name, "#"); ok {
		name = after
	}
	known := func() (ok bool) {
		p.client.Do(func(r *replica.Client) error {
			sp := r.Space(p.space)
			ok = sp != nil && sp.Graph() != nil && !sp.Syncing()
			return nil
		})
		return ok
	}
	if p.space, err = link.ParseKey(name); err == nil {
		if !known() {
			return fmt.Errorf("%w, name it by its link", replica.ErrUnknownSpace)
		}
		return nil
	}
	if p.space, err = p.client.Join(name); err != nil {
		return err
	}
	for start := time.Now(); !known(); {
		if time.Since(start) > 30*time.Second {
			return errors.New("жоден хост сайту не відповідає, спробуйте пізніше")
		}
		if err := p.pause(ctx); err != nil {
			return err
		}
	}
	return nil
}

func (p *publisher) publish(files []site.Source) error {
	changed := false
	err := p.client.Do(func(r *replica.Client) (err error) {
		changed, err = site.Publish(r.Space(p.space).Graph(), files, func(payload []byte) (core.ID, error) {
			op, err := r.Append(p.space, core.KindData, payload)
			if err != nil {
				return core.ID{}, err
			}
			return op.ID(), nil
		})
		return err
	})
	if err == nil && !changed {
		fmt.Fprintln(p.err, "Змін немає, ця версія вже опублікована.")
	}
	return err
}

func (p *publisher) pause(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return errors.New("перервано; що не збережено, чекає в черзі й надішлеться під час наступного site update")
	case <-p.client.Failed():
		return fmt.Errorf("the disk is not reliable: %w", p.client.Err())
	case <-time.After(50 * time.Millisecond):
		return nil
	}
}

// wait чекає, доки всі записи отримають W квитанцій (REP-6).
func (p *publisher) wait(ctx context.Context) error {
	start, told, refused, saved := time.Now(), time.Now(), net.Code(""), false
	for {
		left := 0
		var status replica.SpaceStatus
		p.client.Do(func(r *replica.Client) error {
			_, left = r.Queued(p.space)
			status, refused = r.Status(p.space)
			return nil
		})
		if left == 0 {
			if !saved {
				saved = true
				fmt.Fprintf(p.err, "Збережено за %.1f с.\n", time.Since(start).Seconds())
			}
			if p.client.Introduced(p.space) {
				return nil
			}
			if time.Since(told) > time.Second && status.Want > 1 {
				told = time.Now().Add(time.Hour)
				fmt.Fprintln(p.err, "Знайомлю хости між собою, це кілька секунд.")
			}
		} else if refused == net.CodeQuota && time.Since(start) > slowSave {
			return errors.New("на хості закінчилося місце для цього сайту: попросіть нову згоду з більшою квотою")
		}
		if left > 0 && time.Since(told) > slowSave {
			told = time.Now()
			fmt.Fprintf(p.err, "Ще не збережено записів: %d. Чекаю на хости. Перервати можна через Ctrl+C.\n", left)
		}
		if err := p.pause(ctx); err != nil {
			return err
		}
	}
}
