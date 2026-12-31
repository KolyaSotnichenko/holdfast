// Package app це застосунок для людей без вікна: ключі у сховищі ОС і місце, яким людина
// ділиться (розділ 20 SPEC). Вікно й сторінки додає оболонка своєї ОС.
package app

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/link"
	"github.com/KolyaSotnichenko/holdfast/internal/node"
	"github.com/KolyaSotnichenko/holdfast/internal/replica"
	"github.com/KolyaSotnichenko/holdfast/internal/store"
)

// ErrNoSecret: у сховищі ОС ще нічого немає. Будь-яка інша помилка сховища означає, що ключі
// можуть бути, але дістати їх не вдалося, і створювати нових не можна (GUI-2).
var ErrNoSecret = errors.New("app: nothing is stored")

// Vault це сховище ОС. Уміє зберегти один таємний запис.
type Vault interface {
	Load() ([]byte, error)
	Save([]byte) error
}

// Options це все, що застосунок бере від оболонки.
type Options struct {
	Dir     string // тека хоста й налаштувань
	Vault   Vault
	Replica replica.Config
	Listen  func(port int) []string          // типово node.ListenOn
	Free    func(dir string) (uint64, error) // вільне місце на диску
	// Sharing отримує кожну зміну: true, доки місцем діляться. Оболонка вмикає запуск разом із
	// комп'ютером і не дає системі приспати застосунок.
	Sharing func(on bool)
	Logf    func(format string, args ...any)
}

const (
	fileShare = "share.json"
	dirHost   = "host"

	minTotal   = 1e9
	maxTotal   = 1e12
	minQuota   = 64e6
	maxQuota   = 1e9
	reserve    = 2e9 // стільки лишаємо вільним (GUI-7)
	checkEvery = time.Minute
	eraseWait  = 2 * time.Second // щоб інші хости почули про відмову
)

// Error це помилка з кодом, який сторінка перекладає людині.
type Error struct{ Code, Message string }

func (e *Error) Error() string { return "app: " + e.Message }

var (
	errDisk    = &Error{"no_disk", "not enough free disk space"}
	errKeys    = &Error{"keys", "the system key store does not give the keys"}
	errRequest = &Error{"bad_request", "bad request"}
	errOff     = &Error{"off", "sharing is off"}
)

// keys це вміст таємного запису. Host порожній, доки місцем не ділилися.
type keys struct {
	User string `json:"user"`
	Node string `json:"node"`
	Host string `json:"host,omitempty"`
}

// share це вибір людини. Файл пишемо до того, як вибір подіє.
type share struct {
	On    bool   `json:"on"`
	Total uint64 `json:"total"`
	Port  int    `json:"port"`
}

// App це запущений застосунок.
type App struct {
	opts Options

	mu     sync.Mutex
	keys   *keys
	share  share
	host   *node.Host
	broken string // чому хост не працює, хоча мав би
	closed bool
	quit   chan struct{}
	wg     sync.WaitGroup
}

// Open читає налаштування й, якщо людина ділилася місцем, знову запускає хост. Помилка хоста не
// заважає відкрити застосунок: її покаже стан.
func Open(opts Options) (*App, error) {
	if opts.Listen == nil {
		opts.Listen = node.ListenOn
	}
	if opts.Logf == nil {
		opts.Logf = func(string, ...any) {}
	}
	if opts.Sharing == nil {
		opts.Sharing = func(bool) {}
	}
	a := &App{opts: opts, quit: make(chan struct{})}
	raw, err := os.ReadFile(a.path(fileShare))
	if err == nil {
		err = json.Unmarshal(raw, &a.share)
	}
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, fmt.Errorf("app: %s: %w", fileShare, err)
	}
	// Після вимкнення хост ще добу віддає копії (GUI-8).
	if _, err := os.Stat(a.path(dirHost)); err == nil || a.share.On {
		if err := a.startHost(); err != nil {
			a.fail(err)
		}
	}
	opts.Sharing(a.share.On)
	a.wg.Go(a.watch)
	return a, nil
}

func (a *App) path(name string) string { return filepath.Join(a.opts.Dir, name) }

// Close зупиняє хост.
func (a *App) Close() error {
	a.mu.Lock()
	if !a.closed {
		a.closed = true
		close(a.quit)
	}
	a.mu.Unlock()
	a.wg.Wait()
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.stopHost()
}

func (a *App) stopHost() error {
	if a.host == nil {
		return nil
	}
	h := a.host
	a.host = nil
	return h.Close()
}

func (a *App) fail(err error) {
	a.broken = err.Error()
	a.opts.Logf("host: %v", err)
}

// watch чекає на кінець доби після вимкнення й на збій диска.
func (a *App) watch() {
	tick := time.NewTicker(max(checkEvery*time.Duration(a.opts.Replica.Heartbeat)/time.Duration(replica.DefaultConfig.Heartbeat), 10*time.Millisecond))
	defer tick.Stop()
	for {
		select {
		case <-a.quit:
			return
		case <-tick.C:
		}
		a.mu.Lock()
		a.check()
		a.mu.Unlock()
	}
}

func (a *App) check() {
	if a.host == nil || a.closed {
		return
	}
	select {
	case <-a.host.Failed():
		a.fail(a.host.Err()) // STORE-4
		a.stopHost()
		return
	default:
	}
	if a.share.On {
		return
	}
	if s, err := a.host.Status(); err == nil && len(s.Spaces) == 0 {
		if err := a.removeHost(); err != nil {
			a.fail(err)
		}
	}
}

// loadKeys віддає ключі зі сховища, а першого разу створює їх.
func (a *App) loadKeys() (*keys, error) {
	if a.keys != nil {
		return a.keys, nil
	}
	raw, err := a.opts.Vault.Load()
	if errors.Is(err, ErrNoSecret) {
		k := &keys{User: newSeed(), Node: newSeed()}
		return k, a.saveKeys(k)
	}
	k := &keys{}
	if err == nil {
		err = json.Unmarshal(raw, k)
	}
	if err == nil && (!isSeed(k.User) || !isSeed(k.Node) || k.Host != "" && !isSeed(k.Host)) {
		err = errors.New("the record is damaged")
	}
	if err != nil {
		return nil, &Error{errKeys.Code, fmt.Sprintf("%s: %v", errKeys.Message, err)}
	}
	a.keys = k
	return k, nil
}

func (a *App) saveKeys(k *keys) error {
	raw, err := json.Marshal(k)
	if err != nil {
		return err
	}
	if err := a.opts.Vault.Save(raw); err != nil {
		return &Error{errKeys.Code, fmt.Sprintf("%s: %v", errKeys.Message, err)}
	}
	a.keys = k
	return nil
}

func newSeed() string {
	seed := make([]byte, ed25519.SeedSize)
	rand.Read(seed)
	return hex.EncodeToString(seed)
}

func isSeed(s string) bool {
	raw, err := hex.DecodeString(s)
	return err == nil && len(raw) == ed25519.SeedSize
}

func (a *App) saveShare(s share) error {
	raw, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(a.opts.Dir, 0o700); err != nil {
		return err
	}
	if err := store.WriteFile(a.path(fileShare), raw); err != nil {
		return err
	}
	a.share = s
	return nil
}

// startHost запускає хост із ключем зі сховища. Порт лишається тим самим після перезапуску.
func (a *App) startHost() error {
	k, err := a.loadKeys()
	if err != nil {
		return err
	}
	if k.Host == "" {
		// Ключа немає, а база є: згоди в ній підписано іншим ключем.
		if used, err := os.ReadDir(a.path(dirHost)); err == nil && len(used) > 0 {
			return &Error{errKeys.Code, "the host key is missing"}
		}
		next := *k
		next.Host = newSeed()
		if err := a.saveKeys(&next); err != nil {
			return err
		}
		k = &next
	}
	seed, _ := hex.DecodeString(k.Host)
	port := freePort(a.share.Port)
	if port != a.share.Port {
		s := a.share
		s.Port = port
		if err := a.saveShare(s); err != nil {
			return err
		}
	}
	h, err := node.OpenHost(node.Options{Dir: a.path(dirHost), Replica: a.opts.Replica, Listen: a.opts.Listen(port),
		Key: ed25519.NewKeyFromSeed(seed), Embedded: true, PortMap: true, Logf: a.opts.Logf})
	if err != nil {
		return err
	}
	a.host, a.broken = h, ""
	return nil
}

// freePort повертає бажаний порт, а якщо він зайнятий, то типовий або будь-який вільний.
func freePort(want int) int {
	if want == 0 {
		want = node.DefaultPort
	}
	// Щойно зупинений хост віддає порт не одразу.
	for range 20 {
		if port, ok := tryPort(want); ok {
			return port
		}
		time.Sleep(50 * time.Millisecond)
	}
	for _, port := range []int{node.DefaultPort, 0, 0, 0} {
		if port, ok := tryPort(port); ok {
			return port
		}
	}
	return want // хост сам скаже, чому не вийшло
}

// tryPort перевіряє, чи вільний порт для UDP і TCP водночас. Нуль означає будь-який.
func tryPort(port int) (int, bool) {
	u, err := net.ListenUDP("udp", &net.UDPAddr{Port: port})
	if err != nil {
		return 0, false
	}
	defer u.Close()
	port = u.LocalAddr().(*net.UDPAddr).Port
	t, err := net.ListenTCP("tcp", &net.TCPAddr{Port: port})
	if err != nil {
		return 0, false
	}
	t.Close()
	return port, true
}

// Status це те, що бачить людина.
type Status struct {
	On       bool   `json:"on"`
	Ending   bool   `json:"ending"` // вимкнено, але копії ще віддаємо
	Total    uint64 `json:"total"`
	Promised uint64 `json:"promised"`
	People   int    `json:"people"`
	Used     uint64 `json:"used"`
	Spaces   int    `json:"spaces"`
	Public   bool   `json:"public"` // видно з інтернету
	Free     uint64 `json:"free"`
	Error    string `json:"error,omitempty"`
}

func (a *App) status() (Status, error) {
	a.check()
	s := Status{On: a.share.On, Total: a.share.Total, Error: a.broken}
	if a.opts.Free != nil {
		free, err := a.opts.Free(a.opts.Dir)
		if err != nil {
			return s, err
		}
		s.Free = free
	}
	if a.host == nil {
		return s, nil
	}
	hs, err := a.host.Status()
	if err != nil {
		return s, err
	}
	if hs.Offer != nil {
		s.Promised, s.People = hs.Offer.Promised, hs.Offer.People
	}
	for _, sp := range hs.Spaces {
		s.Used += uint64(sp.Bytes)
	}
	s.Spaces, s.Public, s.Ending = len(hs.Spaces), a.host.Public(), !a.share.On
	return s, nil
}

// quotaFor це місце для однієї людини (GUI-7).
func quotaFor(total uint64) uint64 { return min(max(total/10, minQuota), maxQuota) }

func (a *App) turnOn(total uint64) error {
	if total < minTotal || total > maxTotal {
		return errRequest
	}
	s, err := a.status()
	if err != nil {
		return err
	}
	if a.opts.Free != nil && s.Free+s.Used < total+reserve {
		return errDisk
	}
	if a.host == nil {
		if err := a.startHost(); err != nil {
			return err
		}
	}
	if err := a.host.SetOffer(replica.Offer{Quota: quotaFor(total), Total: total}); err != nil {
		return err
	}
	if err := a.saveShare(share{On: true, Total: total, Port: a.share.Port}); err != nil {
		return err
	}
	a.opts.Sharing(true)
	return nil
}

func (a *App) turnOff(erase bool) error {
	// Спершу вибір людини: навіть після збою застосунок не почне ділитися знову.
	if err := a.saveShare(share{Total: a.share.Total, Port: a.share.Port}); err != nil {
		return err
	}
	a.opts.Sharing(false)
	if a.host != nil {
		if err := a.withdraw(); err != nil && !erase {
			return err
		}
	}
	if !erase {
		a.check()
		return nil
	}
	if a.host != nil {
		time.Sleep(eraseWait)
	}
	return a.removeHost()
}

// withdraw припиняє роздачу й скасовує всі згоди.
func (a *App) withdraw() error {
	if err := a.host.SetOffer(replica.Offer{}); err != nil {
		return err
	}
	s, err := a.host.Status()
	if err != nil {
		return err
	}
	for _, g := range s.Grants {
		if g.Withdrawn {
			continue
		}
		id, err := link.ParseKey(g.ID)
		if err != nil {
			return err
		}
		if err := a.host.Leave(id); err != nil {
			return err
		}
	}
	return nil
}

// removeHost зупиняє хост і видаляє все, що він створив, разом із ключем.
func (a *App) removeHost() error {
	err := a.stopHost()
	for _, f := range node.Files() {
		if e := os.Remove(filepath.Join(a.path(dirHost), f)); e != nil && !errors.Is(e, fs.ErrNotExist) {
			err = errors.Join(err, e)
		}
	}
	if e := os.Remove(a.path(dirHost)); e != nil && !errors.Is(e, fs.ErrNotExist) {
		err = errors.Join(err, e)
	}
	if err != nil {
		return err
	}
	a.broken = ""
	k, err := a.loadKeys()
	if err != nil {
		return err
	}
	if k.Host == "" {
		return nil
	}
	next := *k
	next.Host = ""
	return a.saveKeys(&next)
}

// code дає власникові згоду тримати його простори тут (GUI-9).
func (a *App) code(owner core.PublicKey) (string, error) {
	if !a.share.On || a.host == nil {
		return "", errOff
	}
	s, err := a.host.Status()
	if err != nil {
		return "", err
	}
	want := a.share.Total
	for _, g := range s.Grants {
		if g.Owner == owner.String() && !g.Withdrawn && !g.Offered && g.Quota == want {
			id, err := link.ParseKey(g.ID)
			if err != nil {
				return "", err
			}
			return a.host.Code(id)
		}
	}
	return a.host.Allow(core.GrantTerms{Owner: owner, Quota: want})
}

// Call виконує прохання сторінки. Хто саме просить, перевіряє оболонка (GUI-3).
func (a *App) Call(method string, args json.RawMessage) (any, error) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.closed {
		return nil, node.ErrClosed
	}
	var p struct {
		Total uint64 `json:"total"`
		Erase bool   `json:"erase"`
		Owner string `json:"owner"`
	}
	if len(args) > 0 {
		if err := json.Unmarshal(args, &p); err != nil {
			return nil, errRequest
		}
	}
	switch method {
	case "seeds":
		k, err := a.loadKeys()
		if err != nil {
			return nil, err
		}
		return map[string]string{"user": k.User, "node": k.Node}, nil
	case "share.status":
		return a.status()
	case "share.on":
		if err := a.turnOn(p.Total); err != nil {
			return nil, err
		}
		return a.status()
	case "share.off":
		if err := a.turnOff(p.Erase); err != nil {
			return nil, err
		}
		return a.status()
	case "share.code":
		owner, err := link.ParseKey(p.Owner)
		if err != nil {
			return nil, errRequest
		}
		return a.code(owner)
	}
	return nil, errRequest
}

// CallJSON це Call для оболонки: відповідь {"value": …} або {"error": …, "code": …}.
func (a *App) CallJSON(method string, args []byte) []byte {
	value, err := a.Call(method, args)
	out := map[string]any{"value": value}
	if err != nil {
		code := "error"
		if e := (*Error)(nil); errors.As(err, &e) {
			code = e.Code
		}
		out = map[string]any{"error": err.Error(), "code": code}
	}
	raw, err := json.Marshal(out)
	if err != nil {
		return []byte(`{"error":"bad answer","code":"error"}`)
	}
	return raw
}
