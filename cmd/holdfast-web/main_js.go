// Команда holdfast-web це ядро клієнта для браузера: ті самі replica, sync і core, що й
// у вузлі, скомпільовані у WebAssembly (LC-6, D-32). Мережу, сховище й запуск правил
// дає SDK (sdk/ts), а це лише міст до нього.
package main

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	gosync "sync"
	"syscall/js"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/link"
	"github.com/KolyaSotnichenko/holdfast/internal/net"
	"github.com/KolyaSotnichenko/holdfast/internal/replica"
	"github.com/KolyaSotnichenko/holdfast/internal/rules"
	"github.com/KolyaSotnichenko/holdfast/internal/site"
	"github.com/KolyaSotnichenko/holdfast/internal/store"
	"github.com/KolyaSotnichenko/holdfast/internal/sync"
	"github.com/KolyaSotnichenko/holdfast/internal/vault"
)

func main() {
	js.Global().Set("holdfastCore", js.ValueOf(map[string]any{
		"start":  export(start),
		"verify": export(verify),
		"judge":  export(judge),
	}))
	select {}
}

// app це запущений клієнт. Події приходять з таймерів і з JavaScript, mu ставить їх у
// чергу: логіка не має блокувань.
type app struct {
	mu     gosync.Mutex
	hooks  js.Value
	client *replica.Client
	author ed25519.PrivateKey
	user   core.PublicKey
	known  map[core.ID]map[core.ID]bool // записи, вміст яких уже віддано SDK
	ready  map[core.ID]bool             // початкова синхронізація завершилася
	sites  map[core.ID]shownSite
	guests map[core.ID]ed25519.PrivateKey // ключі запрошень, за якими зайшла людина (ACL-9)
}

// export робить із f функцію JavaScript, яка повертає {value} або {error, code}.
func export(f func(args []js.Value) (any, error)) js.Func {
	return js.FuncOf(func(_ js.Value, args []js.Value) any {
		v, err := f(args)
		if err != nil {
			return map[string]any{"error": err.Error(), "code": errorCode(err)}
		}
		return map[string]any{"value": v}
	})
}

// errorCode це сталі назви помилок для застосунку.
func errorCode(err error) string {
	for code, target := range map[string]error{
		"forbidden": core.ErrForbidden, "rejected": core.ErrRejected, "bad_rules": core.ErrBadRules,
		"bad_module": rules.ErrModule, "too_large": core.ErrPayloadTooLarge, "bad_code": link.ErrBadCode,
		"few_hosts": replica.ErrFewHosts, "foreign_grant": replica.ErrForeignGrant, "unknown_space": replica.ErrUnknownSpace,
		"bad_name": core.ErrBadJoin, "no_key": vault.ErrNoKey, "bad_site": site.ErrSite,
	} {
		if errors.Is(err, target) {
			return code
		}
	}
	return "error"
}

func toJS(b []byte) js.Value {
	v := js.Global().Get("Uint8Array").New(len(b))
	js.CopyBytesToJS(v, b)
	return v
}

func toGo(v js.Value) []byte {
	b := make([]byte, v.Length())
	js.CopyBytesToGo(b, v)
	return b
}

func list[T any](v js.Value, item func(js.Value) T) []T {
	out := make([]T, v.Length())
	for i := range out {
		out[i] = item(v.Index(i))
	}
	return out
}

func toList[T any](items []T, item func(T) any) []any {
	out := make([]any, len(items))
	for i, v := range items {
		out[i] = item(v)
	}
	return out
}

// start(config, hooks) відновлює клієнта. config: nodeSeed, userSeed, records, done.
func start(args []js.Value) (any, error) {
	cfg, hooks := args[0], args[1]
	node, user := toGo(cfg.Get("nodeSeed")), toGo(cfg.Get("userSeed"))
	if len(node) != ed25519.SeedSize || len(user) != ed25519.SeedSize {
		return nil, errors.New("web: bad key")
	}
	author := ed25519.NewKeyFromSeed(user)
	a := &app{hooks: hooks, author: author, user: core.PublicKeyOf(author), known: map[core.ID]map[core.ID]bool{}, ready: map[core.ID]bool{},
		sites: map[core.ID]shownSite{}, guests: map[core.ID]ed25519.PrivateKey{}}
	db := &memory{app: a}
	for _, r := range list(cfg.Get("records"), toGo) {
		// Перші 32 байти це простір, далі сама операція.
		db.records = append(db.records, store.Record{Space: core.ID(r[:32]), ID: core.IDOf(r[32:]), Raw: r[32:]})
	}
	for _, id := range list(cfg.Get("done"), toGo) {
		db.done = append(db.done, core.ID(id))
	}
	env := sync.Env{Net: a, Clock: a, Store: db, Rand: rand.Reader, Rules: engine{a}}
	client, err := replica.NewClient(ed25519.NewKeyFromSeed(node), author, replica.DefaultConfig, env, a.observe)
	if err != nil {
		return nil, err
	}
	a.client, db.records, db.done = client, nil, nil
	client.OnOffer = func(from net.NodeID, g *core.Grant) {
		code := ""
		if g != nil {
			code = link.EncodeGrant(g, nil) // адресу хоста SDK уже знає
		}
		hooks.Call("event", "offer", "", "", from.String(), code)
	}

	api := map[string]any{"user": a.user.String()}
	for name, f := range map[string]func([]js.Value) (any, error){
		"handle": a.handle, "resume": a.resume, "reconnected": a.reconnected, "spaces": a.spaces, "join": a.join, "create": a.create,
		"addHosts": a.addHosts, "dropHost": a.dropHost, "append": a.append, "setRole": a.setRole, "view": a.view,
		"invite": a.invite, "readCodes": a.readCodes, "site": a.site, "siteFile": a.siteFile,
		"inviteWriter": a.inviteWriter, "ask": a.ask, "askSpace": a.askSpace, "publish": a.publish, "access": a.access,
	} {
		api[name] = export(func(args []js.Value) (any, error) {
			a.mu.Lock()
			defer a.mu.Unlock()
			return f(args)
		})
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	client.Start()
	return api, nil
}

// verify перевіряє формат і підпис операції. Потрібна тестам SDK (T-ID-2).
func verify(args []js.Value) (any, error) {
	op, err := core.Decode(toGo(args[0]))
	if err != nil {
		return nil, err
	}
	return op.ID().String(), nil
}

// judge(module, input, hooks) перевіряє вхід модулем правил так само, як під час роботи.
// Потрібна тестам SDK (T-RULE-3). Відповідь: accept, bad, trap або reject N.
func judge(args []js.Value) (any, error) {
	module := toGo(args[0])
	err := engine{&app{hooks: args[2]}}.Validate(core.RulesID(module), module, toGo(args[1]))
	switch {
	case err == nil:
		return "accept", nil
	case errors.Is(err, rules.ErrModule):
		return "bad", nil
	case errors.Is(err, rules.ErrTrap):
		return "trap", nil
	}
	return strings.Replace(err.Error(), rules.ErrVerdict.Error(), "reject", 1), nil
}

// Send реалізує net.Transport.
func (a *app) Send(to net.NodeID, p net.Protocol, raw []byte) {
	a.hooks.Call("send", to.String(), string(p), toJS(raw))
}

// Now і After реалізують sync.Clock.
func (a *app) Now() time.Time { return time.Now() }

func (a *app) After(d time.Duration, f func()) {
	time.AfterFunc(d, func() {
		a.mu.Lock()
		defer a.mu.Unlock()
		f()
	})
}

func (a *app) observe(e replica.Event) {
	kind := map[replica.EventKind]string{replica.EventAccepted: "changed", replica.EventSaved: "saved",
		replica.EventRejected: "rejected", replica.EventDiskFailed: "disk", replica.EventUnreliable: "unreliable",
		replica.EventReliable: "reliable"}[e.Kind]
	reason := ""
	if e.Err != nil {
		reason = e.Err.Error()
	}
	a.hooks.Call("event", kind, e.Space.String(), e.Op.String(), e.Node.String(), reason)
}

// memory це store.Store поверх сховища SDK. Уміст читається один раз, під час запуску.
type memory struct {
	app     *app
	records []store.Record
	done    []core.ID
}

func (m *memory) Load() ([]store.Record, []core.ID, error) { return m.records, m.done, nil }

// Get потрібен лише хостам, для аудиту.
func (m *memory) Get(_, _ core.ID) ([]byte, bool) { return nil, false }

func (m *memory) Commit(b store.Batch, done func(error)) {
	var finish js.Func
	finish = js.FuncOf(func(_ js.Value, args []js.Value) any {
		finish.Release()
		m.app.mu.Lock()
		defer m.app.mu.Unlock()
		var err error
		if args[0].Type() == js.TypeString {
			err = errors.New(args[0].String())
		}
		done(err)
		return nil
	})
	m.app.hooks.Call("commit",
		toList(b.Put, func(r store.Record) any { return toJS(append(r.Space[:], r.Raw...)) }),
		toList(b.Done, func(id core.ID) any { return toJS(id[:]) }), finish)
}

// engine виконує правила рушієм браузера. Лічильники вставляє той самий rules.Meter, що
// й на хості.
type engine struct{ *app }

func (e engine) Check(module []byte) error {
	id := core.RulesID(module)
	if e.hooks.Call("hasRules", id.String()).Bool() {
		return nil
	}
	metered, err := rules.Meter(module)
	if err != nil {
		return err
	}
	if reason := e.hooks.Call("compileRules", id.String(), toJS(metered)).String(); reason != "" {
		return fmt.Errorf("%w: %s", rules.ErrModule, reason)
	}
	return nil
}

func (e engine) Validate(id core.ID, module, input []byte) error {
	if err := e.Check(module); err != nil {
		return err
	}
	// -1 це пастка. Коди модуля приходять як u32.
	switch code := e.hooks.Call("runRules", id.String(), toJS(input)).Float(); code {
	case 0:
		return nil
	case -1:
		return rules.ErrTrap
	default:
		return fmt.Errorf("%w %d", rules.ErrVerdict, uint32(code))
	}
}

func (a *app) handle(args []js.Value) (any, error) {
	from, err := link.ParseKey(args[0].String())
	if err != nil {
		return nil, err
	}
	raw := toGo(args[2])
	if string(net.ProtocolOf(raw)) != args[1].String() {
		return nil, net.ErrMessage // NET-2a
	}
	a.client.Handle(from, raw)
	return nil, nil
}

func (a *app) resume([]js.Value) (any, error) { a.client.Resume(); return nil, nil }

func (a *app) reconnected(args []js.Value) (any, error) {
	host, err := link.ParseKey(args[0].String())
	if err == nil {
		a.client.Reconnected(host)
	}
	return nil, err
}

func (a *app) spaces([]js.Value) (any, error) {
	return toList(a.client.Spaces(), func(id core.ID) any { return id.String() }), nil
}

// access(space, seed) підписує доведення доступу для іншого вузла цієї людини, помічника (LC-9b).
func (a *app) access(args []js.Value) (any, error) {
	space, err := link.ParseKey(args[0].String())
	if err != nil {
		return nil, err
	}
	seed := toGo(args[1])
	if len(seed) != ed25519.SeedSize {
		return nil, errors.New("web: bad key")
	}
	sig := core.SignAccess(a.author, space, core.PublicKeyOf(ed25519.NewKeyFromSeed(seed)))
	return map[string]any{"key": a.user.String(), "sig": hex.EncodeToString(sig[:])}, nil
}

// join(invite, hosts) відкриває простір. Без хостів лише розбирає посилання й повертає
// адреси, до яких треба з'єднатися: ключі хостів з них дістає SDK.
func (a *app) join(args []js.Value) (any, error) {
	var id core.ID
	var addrs []any
	var guest ed25519.PrivateKey
	if code := args[0].String(); link.IsInvite(code) {
		i, err := link.DecodeInvite(code)
		if err != nil {
			return nil, err
		}
		id, guest = i.Space, ed25519.NewKeyFromSeed(i.Seed[:])
		addrs = toList(i.Addrs, func(b []byte) any { return toJS(b) })
	} else {
		space, list, err := link.DecodeSpace(code)
		if err != nil {
			return nil, err
		}
		id, addrs = space, texts(list)
	}
	nodes, err := parseKeys(args[1])
	if err != nil {
		return nil, err
	}
	if len(nodes) == 0 {
		return map[string]any{"space": id.String(), "addrs": addrs}, nil
	}
	if guest != nil {
		a.guests[id] = guest
		a.client.SetGuest(id, guest)
	}
	a.client.Open(id, nodes)
	return map[string]any{"space": id.String()}, nil
}

func parseKeys(v js.Value) ([]net.NodeID, error) {
	out := make([]net.NodeID, v.Length())
	for i := range out {
		key, err := link.ParseKey(v.Index(i).String())
		if err != nil {
			return nil, err
		}
		out[i] = key
	}
	return out, nil
}

func texts(list []string) []any { return toList(list, func(s string) any { return s }) }

func grants(v js.Value) ([]*core.Grant, []string, error) {
	return link.DecodeGrants(list(v, func(v js.Value) string { return v.String() }))
}

// readCodes(codes) перевіряє коди згоди й повертає хости та їхні адреси, нічого не
// змінюючи.
func (a *app) readCodes(args []js.Value) (any, error) {
	given, addrs, err := grants(args[0])
	if err != nil {
		return nil, err
	}
	return map[string]any{"addrs": texts(addrs), "hosts": toList(given, func(g *core.Grant) any { return g.Host().String() })}, nil
}

// create({copies, receipts, open, private, module, hosts}).
func (a *app) create(args []js.Value) (any, error) {
	o := args[0]
	given, _, err := grants(o.Get("hosts"))
	if err != nil {
		return nil, err
	}
	m := core.Manifest{R: uint64(o.Get("copies").Int()), W: uint64(o.Get("receipts").Int()), Open: o.Get("open").Bool(),
		Private: o.Get("private").Bool()}
	if m.W < 1 || m.W > m.R || m.R > core.MaxPool {
		return nil, core.ErrBadManifest
	}
	id, err := a.client.CreateSpace(m, toGo(o.Get("module")), given)
	if err != nil {
		return nil, err
	}
	return id.String(), nil
}

func (a *app) addHosts(args []js.Value) (any, error) {
	id, err := link.ParseKey(args[0].String())
	if err != nil {
		return nil, err
	}
	given, _, err := grants(args[1])
	if err != nil {
		return nil, err
	}
	return nil, a.client.AddHosts(id, given)
}

func keys(args []js.Value) (a, b [32]byte, err error) {
	if a, err = link.ParseKey(args[0].String()); err == nil {
		b, err = link.ParseKey(args[1].String())
	}
	return a, b, err
}

func (a *app) dropHost(args []js.Value) (any, error) {
	space, host, err := keys(args)
	if err != nil {
		return nil, err
	}
	return nil, a.client.DropHost(space, host)
}

func (a *app) append(args []js.Value) (any, error) {
	space, err := link.ParseKey(args[0].String())
	if err != nil {
		return nil, err
	}
	op, err := a.client.Append(space, core.KindData, toGo(args[1]))
	if err != nil {
		return nil, err
	}
	return op.ID().String(), nil
}

// setRole(space, key, role): порожня роль відкликає.
func (a *app) setRole(args []js.Value) (any, error) {
	space, key, err := keys(args)
	if err != nil {
		return nil, err
	}
	change := core.ACLChange{Key: key, Role: core.Role(args[2].String())}
	change.Revoke = change.Role == core.RoleNone
	op, err := a.client.Append(space, core.KindACL, change.Encode())
	if err != nil {
		return nil, err
	}
	return op.ID().String(), nil
}

// invite(space, addrs) складає посилання.
func (a *app) invite(args []js.Value) (any, error) {
	space, err := link.ParseKey(args[0].String())
	if err != nil {
		return nil, err
	}
	var addrs []string
	hosts := list(args[1], func(v js.Value) []string { return list(v, func(v js.Value) string { return v.String() }) })
	for _, own := range hosts {
		addrs = append(addrs, link.Pick(own, func(s string) string { return s }, link.MaxAddrs/len(hosts))...)
	}
	return link.EncodeSpace(space, addrs), nil
}

// inviteWriter(space, addrs) складає запрошення (OPS-5a). addrs це адреси кожного хоста
// парами: рядок і той самий multiaddr байтами.
func (a *app) inviteWriter(args []js.Value) (any, error) {
	space, err := link.ParseKey(args[0].String())
	if err != nil {
		return nil, err
	}
	key, err := a.client.Invite(space)
	if err != nil {
		return nil, err
	}
	i := link.Invite{Space: space, Seed: [32]byte(key.Seed())}
	type address struct {
		text string
		raw  []byte
	}
	hosts := list(args[1], func(v js.Value) []address {
		return list(v, func(v js.Value) address { return address{v.Index(0).String(), toGo(v.Index(1))} })
	})
	for _, own := range hosts {
		for _, addr := range link.Pick(own, func(a address) string { return a.text }, max(1, link.MaxInviteAddrs/len(hosts))) {
			if len(i.Addrs) < link.MaxInviteAddrs {
				i.Addrs = append(i.Addrs, addr.raw)
			}
		}
	}
	return i.Encode(), nil
}

// ask(space, name) просить доступ за запрошенням, з яким відкрили простір (ACL-10).
func (a *app) ask(args []js.Value) (any, error) {
	space, err := link.ParseKey(args[0].String())
	if err != nil {
		return nil, err
	}
	guest := a.guests[space]
	if guest == nil {
		return nil, core.ErrForbidden
	}
	return nil, a.client.Ask(space, guest, args[1].String())
}

// maxAsked обмежує, у скількох знайомих хостів просимо місце.
const maxAsked = 16

// askSpace(hosts, except) просить місце у hosts і в хостів відкритих просторів, крім except
// (HOST-7a, HOST-7f). Повертає всіх, кого спитав. Кожна згода чи відмова це подія offer.
func (a *app) askSpace(args []js.Value) (any, error) {
	hosts, err := parseKeys(args[0])
	if err != nil {
		return nil, err
	}
	except, err := parseKeys(args[1])
	if err != nil {
		return nil, err
	}
	var ask []net.NodeID
	for _, h := range append(hosts, a.client.Acquaintances()...) {
		if len(ask) < maxAsked && !slices.Contains(except, h) && !slices.Contains(ask, h) {
			ask = append(ask, h)
		}
	}
	a.client.AskSpace(ask...)
	return toList(ask, func(h net.NodeID) any { return h.String() }), nil
}

// publish(space, files) дописує нову версію сайту. false означає, що змін немає.
func (a *app) publish(args []js.Value) (any, error) {
	space, err := link.ParseKey(args[0].String())
	if err != nil {
		return nil, err
	}
	sp := a.client.Space(space)
	if sp == nil || sp.Graph() == nil {
		return nil, replica.ErrUnknownSpace
	}
	files := list(args[1], func(v js.Value) site.Source {
		return site.Source{Path: v.Get("path").String(), Type: v.Get("type").String(), Data: toGo(v.Get("data"))}
	})
	return site.Publish(sp.Graph(), files, func(payload []byte) (core.ID, error) {
		op, err := a.client.Append(space, core.KindData, payload)
		if err != nil {
			return core.ID{}, err
		}
		return op.ID(), nil
	})
}

// spaceView це все, що SDK показує про простір.
type spaceView struct {
	Ready    bool     `json:"ready"` // є genesis і пул, початкова синхронізація завершилася
	Owner    string   `json:"owner"`
	Role     string   `json:"role"`
	CanWrite bool     `json:"canWrite"`
	Open     bool     `json:"open"`
	Private  bool     `json:"private"`
	HasKey   bool     `json:"hasKey"` // у приватному просторі: чи передали людині ключ
	Locked   int      `json:"locked"` // записів, які поки не розшифрувати
	Receipts uint64   `json:"receipts"`
	Rules    bool     `json:"rules"`
	Unsaved  []string `json:"unsaved"`
	Hosts    []host   `json:"hosts"`
	Active   []string `json:"active"`
	Behind   []string `json:"behind"`
	Degraded bool     `json:"degraded"`
	Copies   int      `json:"copies"`
	Want     int      `json:"want"`
	Online   bool     `json:"online"`
	Refused  string   `json:"refused"`
	Members  []member `json:"members"`
	Records  []record `json:"records"`
	// Asking: чи може людина просити доступ (ACL-11).
	Asking   asking    `json:"asking"`
	Requests []request `json:"requests"` // лише тим, хто може відповісти
}

type asking string

const (
	askNone     asking = ""         // немає запрошення або доступ уже є
	askWait     asking = "wait"     // запрошення ще не дійшло до хостів
	askCan      asking = "can"      // можна просити
	askSent     asking = "sent"     // чекає на відповідь
	askDeclined asking = "declined" // відмовили
	askOff      asking = "off"      // запрошення вимкнули
)

type request struct {
	Key  string `json:"key"`
	Name string `json:"name"`
}

type host struct {
	ID     string `json:"id"`
	Active bool   `json:"active"`
}

type member struct {
	Key  string `json:"key"`
	Role string `json:"role"`
	Name string `json:"name"` // з останнього прохання про доступ
}

type record struct {
	ID string `json:"id"`
	// Author і Payload передаються лише першого разу.
	Author    string `json:"author,omitempty"`
	Payload   string `json:"payload,omitempty"` // base64
	Effective bool   `json:"effective"`
}

func hexes[T fmt.Stringer](items []T) []string {
	out := make([]string, len(items))
	for i, v := range items {
		out[i] = v.String()
	}
	return out
}

func (a *app) view(args []js.Value) (any, error) {
	id, err := link.ParseKey(args[0].String())
	if err != nil {
		return nil, err
	}
	sp := a.client.Space(id)
	if sp == nil {
		return nil, replica.ErrUnknownSpace
	}
	v := spaceView{Records: []record{}, Hosts: []host{}, Members: []member{}, Unsaved: []string{}, Behind: []string{}, Active: []string{},
		Requests: []request{}}
	g := sp.Graph()
	st, refused := a.client.Status(id)
	v.Refused = string(refused)
	if g == nil {
		return encode(v)
	}
	m := g.Manifest()
	v.Ready = a.isReady(sp)
	v.Owner, v.Open, v.Receipts, v.Rules = m.Owner.String(), m.Open, m.W, len(g.Rules()) > 0
	v.Private, v.HasKey = m.Private, a.client.HasKey(id)
	v.Role, v.CanWrite = string(g.Role(a.user)), g.MayWrite(a.user)
	v.Unsaved, v.Active, v.Behind = hexes(a.client.Unsaved(id)), hexes(st.Active), hexes(st.Behind)
	v.Degraded, v.Copies, v.Want = st.Degraded, st.Copies, st.Want
	v.Online = a.client.Reachable(id)
	for _, grant := range g.Pool() {
		h := host{ID: grant.Host().String()}
		for _, n := range st.Active {
			h.Active = h.Active || n == grant.Host()
		}
		v.Hosts = append(v.Hosts, h)
	}

	effective, active := map[core.ID]bool{}, g.Effective()
	for _, id := range active {
		effective[id] = true
	}
	requests := g.Requests(active)
	if role := g.Role(a.user); role == core.RoleOwner || role == core.RoleAdmin {
		for _, r := range requests {
			v.Requests = append(v.Requests, request{r.Key.String(), a.client.Name(id, r.JoinRequest)})
		}
	}
	if guest := a.guests[id]; guest != nil {
		v.Asking = a.asking(g, core.PublicKeyOf(guest), requests)
	}
	names := map[string]string{}
	known := a.known[id]
	if known == nil {
		known = map[core.ID]bool{}
		a.known[id] = known
	}
	named := map[core.PublicKey]bool{}
	for _, opID := range g.Order() {
		op := g.Get(opID)
		if key, ok := op.Subject(); ok && !named[key] {
			named[key] = true
			if role := g.Role(key); role != core.RoleNone {
				v.Members = append(v.Members, member{Key: key.String(), Role: string(role)})
			}
		}
		if j, ok := op.Join(); ok && effective[opID] {
			if name := a.client.Name(id, j); name != "" {
				names[j.Key.String()] = name
			}
		}
		// Чужі нечинні записи не показуємо, а про свій автор має знати (ACL-8).
		if op.Kind() != core.KindData || !effective[opID] && op.Author() != a.user {
			continue
		}
		r := record{ID: opID.String(), Effective: effective[opID]}
		if !known[opID] {
			payload, err := a.client.Read(op)
			if errors.Is(err, vault.ErrNoKey) {
				v.Locked++
				continue
			}
			// Зіпсований шифротекст лишається порожнім записом: застосунок покаже, що він невідомого формату.
			known[opID] = true
			r.Author, r.Payload = op.Author().String(), base64.StdEncoding.EncodeToString(payload)
		}
		v.Records = append(v.Records, r)
	}
	for i := range v.Members {
		v.Members[i].Name = names[v.Members[i].Key]
	}
	return encode(v)
}

// asking каже, що людина може зробити із запрошенням guest.
func (a *app) asking(g *core.Graph, guest core.PublicKey, requests []core.Request) asking {
	switch {
	case g.Role(a.user) != core.RoleNone || g.MayWrite(a.user):
		return askNone
	case g.Revoked(guest):
		return askOff
	case g.Role(guest) != core.RoleGuest:
		return askWait
	}
	for _, r := range requests {
		if r.Key == a.user {
			return askSent
		}
	}
	for _, id := range g.Order() {
		if op := g.Get(id); op.Author() == guest {
			if j, ok := op.Join(); ok && j.Key == a.user {
				return askDeclined
			}
		}
	}
	return askCan
}

// isReady запам'ятовує, що початкова синхронізація завершилася.
func (a *app) isReady(sp *sync.Space) bool {
	if !sp.Syncing() && len(sp.Graph().Pool()) > 0 {
		a.ready[sp.ID()] = true
	}
	return a.ready[sp.ID()]
}

// shownSite це версія сайту, знайдена, коли в просторі було len операцій.
type shownSite struct {
	len     int
	version *site.Version
}

// siteView це все, що SDK показує про сайт (розділ 19 SPEC).
type siteView struct {
	Ready    bool       `json:"ready"`
	Received int        `json:"received"` // отримано байтів
	Version  string     `json:"version"`  // порожня, якщо сайту в просторі немає
	Files    []siteFile `json:"files"`
	Hosts    []string   `json:"hosts"`
	Copies   int        `json:"copies"`
	Want     int        `json:"want"`
	Online   bool       `json:"online"`
	Unsaved  int        `json:"unsaved"` // операцій, які ще не мають W квитанцій
	Refused  string     `json:"refused"`
}

type siteFile struct {
	Path string `json:"path"`
	Type string `json:"type"`
	Size int    `json:"size"`
}

func (a *app) site(args []js.Value) (any, error) {
	id, err := link.ParseKey(args[0].String())
	if err != nil {
		return nil, err
	}
	sp := a.client.Space(id)
	if sp == nil {
		return nil, replica.ErrUnknownSpace
	}
	v := siteView{Files: []siteFile{}, Hosts: []string{}, Received: sp.Bytes()}
	g := sp.Graph()
	if g == nil {
		return encode(v)
	}
	st, refused := a.client.Status(id)
	_, v.Unsaved = a.client.Queued(id)
	v.Refused = string(refused)
	v.Copies, v.Want, v.Online = st.Copies, st.Want, a.client.Reachable(id)
	for _, grant := range g.Pool() {
		v.Hosts = append(v.Hosts, grant.Host().String())
	}
	// Доки надходять частини, шукати версію після кожної з них дорого й марно.
	if v.Ready = a.isReady(sp); v.Ready && !sp.Syncing() && a.sites[id].len != g.Len() {
		a.sites[id] = shownSite{g.Len(), site.Latest(g)}
	}
	if s := a.sites[id].version; s != nil {
		v.Version = s.ID.String()
		for _, f := range s.Files {
			v.Files = append(v.Files, siteFile{f.Path, f.Type, f.Size})
		}
	}
	return encode(v)
}

// siteFile(space, version, path) повертає вміст файлу, null, якщо версія вже інша або
// файлу немає.
func (a *app) siteFile(args []js.Value) (any, error) {
	id, err := link.ParseKey(args[0].String())
	if err != nil {
		return nil, err
	}
	if s := a.sites[id].version; s != nil && s.ID.String() == args[1].String() {
		for _, f := range s.Files {
			if f.Path == args[2].String() {
				return toJS(site.Read(a.client.Space(id).Graph(), f)), nil
			}
		}
	}
	return nil, nil
}

func encode(v any) (any, error) {
	raw, err := json.Marshal(v)
	return string(raw), err
}
