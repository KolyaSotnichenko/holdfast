package main

import (
	"bufio"
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/chat"
	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/link"
	"github.com/KolyaSotnichenko/holdfast/internal/net"
	"github.com/KolyaSotnichenko/holdfast/internal/node"
	"github.com/KolyaSotnichenko/holdfast/internal/replica"
	"github.com/KolyaSotnichenko/holdfast/internal/vault"
)

const chatHelp = `Пишіть повідомлення й натискайте Enter. Команди:
  /invite            посилання, щоб запросити інших
  /key               мій ключ
  /allow КЛЮЧ        дозволити писати (власник або адмін)
  /revoke КЛЮЧ       заборонити писати або відхилити прохання
  /hosts             хости цього чату
  /add-host КОД      додати хост (власник)
  /drop-host КЛЮЧ    прибрати хост (власник)
  /history           усі повідомлення в остаточному порядку
  /quit              вийти
`

// slowSave це час, після якого чат каже, що запис ще не збережено.
const slowSave = 10 * time.Second

// slowCopy це час, після якого чат каже, що повних копій бракує.
const slowCopy = 30 * time.Second

func (a app) chat(ctx context.Context, args []string) error {
	if len(args) == 0 {
		fmt.Fprint(a.err, usage)
		return errUsage
	}
	sub, args := args[0], args[1:]
	fs, dir := a.flags("chat " + sub)
	switch sub {
	case "key":
		if err := parse(fs, args, 0); err != nil {
			return err
		}
		key, err := node.UserKey(chatDir(*dir))
		if err == nil {
			fmt.Fprintln(a.out, key)
		}
		return err
	case "list":
		return a.chatList(fs, dir, args)
	case "create", "join", "open":
	default:
		fmt.Fprintf(a.err, "невідома команда чату %q\n\n%s", sub, usage)
		return errUsage
	}

	name := fs.String("name", "", "ім'я, яке побачать інші")
	history := fs.Int("history", 50, "скільки старих повідомлень показати, -1 усі")
	var bootstrap, hosts list
	var rulesFile string
	var plain bool
	fs.Var(&bootstrap, "bootstrap", "адреса опорного вузла DHT із /p2p/ (можна повторювати)")
	m := core.Manifest{}
	nargs := 1
	if sub == "create" {
		nargs = 0
		fs.Var(&hosts, "host", "код згоди від хоста (повторіть для кожного)")
		fs.Uint64Var(&m.R, "copies", 3, "скільки копій тримати")
		fs.Uint64Var(&m.W, "receipts", 2, "скільки хостів мають підтвердити запис, щоб показати «збережено»")
		fs.StringVar(&rulesFile, "rules", "", "файл .wasm із правилами: які повідомлення хости приймають")
		fs.BoolVar(&m.Open, "open", false, "дозволити писати всім, хто має посилання. Такий чат не шифрується")
		fs.BoolVar(&plain, "plain", false, "не шифрувати: читати зможе кожен, хто має посилання, і власники хостів")
	}
	if err := parse(fs, args, nargs); err != nil {
		return err
	}
	if m.R > core.MaxPool || m.W > m.R || sub == "create" && m.W < 1 {
		return fmt.Errorf("need 1 <= receipts <= copies <= %d", core.MaxPool)
	}

	// Ключ відкритого чату не було б від кого отримати, а правила бачили б лише шифр.
	m.Private = sub == "create" && !m.Open && !plain && rulesFile == ""
	var module []byte
	if rulesFile != "" {
		var err error
		if module, err = os.ReadFile(rulesFile); err != nil {
			return err
		}
	}

	s := &session{app: a, name: *name, history: *history, changed: make(chan struct{}, 1), shown: map[core.ID]bool{},
		mine: map[core.ID]*own{}, asked: map[core.ID]bool{}}
	client, err := node.OpenClient(node.Options{Dir: chatDir(*dir), Replica: a.conf, Bootstrap: bootstrap,
		Logf: func(string, ...any) {}}, s.observe)
	if err != nil {
		return err
	}
	defer client.Close()
	s.client = client
	switch sub {
	case "create":
		s.space, err = client.Create(m, module, hosts)
		if err == nil && uint64(len(hosts)) < m.R {
			s.info("Хостів %d, а копій потрібно %d: чат працюватиме, але без запасу.", len(hosts), m.R)
		}
		if err == nil && !m.Private {
			s.info("Чат не зашифровано: його може прочитати кожен, хто має посилання, і власники хостів.")
		}
	case "join":
		s.space, err = client.Join(fs.Arg(0))
		if link.IsInvite(fs.Arg(0)) {
			s.invite = fs.Arg(0)
		}
	case "open":
		s.space, err = link.ParseKey(fs.Arg(0))
		if err == nil {
			err = client.Do(func(r *replica.Client) error {
				if r.Space(s.space) == nil {
					return fmt.Errorf("%w, join it by a link first", replica.ErrUnknownSpace)
				}
				return nil
			})
		}
	}
	if err != nil {
		return err
	}
	s.info("Чат %s. Допомога: /help", s.space)
	return s.run(ctx)
}

func (a app) chatList(fs *flag.FlagSet, dir *string, args []string) error {
	if err := parse(fs, args, 0); err != nil {
		return err
	}
	client, err := node.OpenClient(node.Options{Dir: chatDir(*dir), Replica: a.conf}, func(replica.Event) {})
	if err != nil {
		return err
	}
	defer client.Close()
	return client.Do(func(r *replica.Client) error {
		for _, id := range r.Spaces() {
			_, unsaved := r.Queued(id)
			fmt.Fprintf(a.out, "%s  операцій: %d, ще не збережено: %d\n", id, r.Space(id).Len(), unsaved)
		}
		return nil
	})
}

// own це власне повідомлення, надіслане в цьому сеансі.
type own struct {
	text   string
	sent   time.Time
	warned bool
	data   bool // повідомлення, а не зміна прав
}

// session це один відкритий чат.
type session struct {
	app
	client  *node.Client
	space   core.ID
	name    string
	history int
	changed chan struct{} // місткість 1: у просторі щось змінилося

	mu    sync.Mutex
	saved []core.ID // нові EventSaved

	invite string // запрошення, за яким ще треба попросити доступ

	// Далі лише для горутини run.
	loaded      bool
	shown       map[core.ID]bool
	mine        map[core.ID]*own // ще не збережені
	unsaved     int              // операцій у черзі без W квитанцій, зокрема створення чату
	degraded    bool
	behind      map[core.PublicKey]bool // про ці хости вже попередили (LC-3)
	lacking     time.Time               // відколи повних копій менше за R; нуль, якщо вистачає
	copying     bool                    // про брак копій уже сказано
	asked       map[core.ID]bool        // про ці прохання вже сказано
	locked      int                     // повідомлень, до яких немає ключа
	lockedShown bool
	refused     net.Code  // остання відмова хоста
	barred      time.Time // відколи хост не віддає чату
	barredShown bool
}

func (s *session) info(format string, args ...any) { fmt.Fprintf(s.out, "· "+format+"\n", args...) }

// observe викликається з циклу подій клієнта.
func (s *session) observe(e replica.Event) {
	switch e.Kind {
	case replica.EventSaved:
		s.mu.Lock()
		s.saved = append(s.saved, e.Op)
		s.mu.Unlock()
	case replica.EventAccepted:
	default:
		return
	}
	select {
	case s.changed <- struct{}{}:
	default:
	}
}

func (s *session) run(ctx context.Context) error {
	lines := make(chan string)
	go func() {
		defer close(lines)
		in := bufio.NewScanner(s.in)
		in.Buffer(nil, 1<<20)
		for in.Scan() {
			select {
			case lines <- in.Text():
			case <-ctx.Done():
				return
			}
		}
	}()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	leaving := false
	for {
		if err := s.refresh(); err != nil {
			return err
		}
		if leaving && s.loaded && s.unsaved == 0 && s.client.Introduced(s.space) {
			return nil
		}
		// Доки простір не завантажено, писати нікуди, тож рядки чекають.
		input := lines
		if !s.loaded {
			input = nil
		}
		select {
		case <-ctx.Done():
			return s.goodbye()
		case <-s.client.Failed():
			return fmt.Errorf("the disk is not reliable: %w", s.client.Err())
		case <-s.changed:
		case <-tick.C:
		case line, ok := <-input:
			if !ok {
				lines, leaving = nil, true // вхід скінчився: дочекаємося збереження
				continue
			}
			if quit := s.handle(strings.TrimSpace(line)); quit {
				return s.goodbye()
			}
		}
	}
}

func (s *session) goodbye() error {
	if n := s.unsaved; n > 0 {
		s.info("Ще не збережено записів: %d. Вони лежать у черзі й надішлються, коли ви знову відкриєте чат.", n)
	}
	return nil
}

// line це одне повідомлення для показу.
type line struct {
	id   core.ID
	text string
}

// refresh показує все, що змінилося.
func (s *session) refresh() error {
	var saved []core.ID
	var lines []line
	receipts := map[core.ID]int{}
	var status replica.SpaceStatus
	var need uint64
	var requests []core.Request
	loaded, mayWrite := false, false
	err := s.client.Do(func(r *replica.Client) error {
		sp := r.Space(s.space)
		_, s.refused = r.Status(s.space)
		if sp == nil || sp.Graph() == nil || !s.loaded && sp.Syncing() {
			return nil
		}
		loaded = true
		lines, s.locked = messages(r, sp.Graph())
		{
			g := sp.Graph()
			mayWrite = g.MayWrite(s.client.User())
			if role := g.Role(s.client.User()); role == core.RoleOwner || role == core.RoleAdmin {
				requests = g.Requests(g.Effective())
				for i := range requests {
					requests[i].Name = r.Name(s.space, requests[i].JoinRequest)
				}
			}
		}
		status, _ = r.Status(s.space)
		need = sp.Graph().Manifest().W
		_, s.unsaved = r.Queued(s.space)
		for id := range s.mine {
			receipts[id] = r.Receipts(s.space, id)
		}
		// Події беремо разом зі знімком, у циклі клієнта. Якби взяли раніше, збереження
		// могло б статися між ними: черга вже порожня, а «збережено» ще не показано.
		s.mu.Lock()
		saved, s.saved = s.saved, nil
		s.mu.Unlock()
		return nil
	})
	if err != nil || !loaded {
		s.reportLocked()
		return err
	}
	if !s.loaded {
		s.loaded = true
		if skip := len(lines) - s.history; s.history >= 0 && skip > 0 {
			s.info("Старіших повідомлень: %d. Показати все: /history", skip)
			for _, l := range lines[:skip] {
				s.shown[l.id] = true
			}
		}
	}
	effective := map[core.ID]bool{}
	for _, l := range lines {
		effective[l.id] = true
		if !s.shown[l.id] {
			s.shown[l.id] = true
			if s.mine[l.id] == nil { // своє вже видно: його щойно набрали
				fmt.Fprintln(s.out, l.text)
			}
		}
	}
	for _, id := range saved {
		if m := s.mine[id]; m != nil {
			delete(s.mine, id)
			s.info("✓ збережено, хостів: %d: %s", max(receipts[id], int(need)), shorten(m.text))
			if m.data && !effective[id] {
				s.info("✗ але воно не діє: вас паралельно позбавили права писати (ACL-8)")
			}
		}
	}
	for id, m := range s.mine {
		if !m.warned && time.Since(m.sent) > slowSave {
			m.warned = true
			s.info("… ще не збережено, підтвердили хостів: %d з %d: %s", receipts[id], need, shorten(m.text))
		}
	}
	if status.Degraded != s.degraded {
		if s.degraded = status.Degraded; s.degraded {
			s.info("Увага: живих хостів менше, ніж потрібно копій. Власник може додати хост: /add-host КОД")
		} else {
			s.info("Живих хостів знову вистачає.")
		}
	}
	for _, r := range requests {
		if !s.asked[r.Op] {
			s.asked[r.Op] = true
			s.info("%s·%s просить доступ. Дозволити: /allow %s  Відхилити: /revoke %s", chat.Printable(r.Name), r.Key.String()[:8], r.Key, r.Key)
		}
	}
	if s.invite != "" {
		s.ask(mayWrite)
	}
	s.reportLocked()
	s.reportCopies(status)
	s.reportBehind(status)
	return nil
}

// reportLocked каже, що є повідомлення, до яких немає ключа (PRIV-2).
func (s *session) reportLocked() {
	if s.locked > 0 && !s.lockedShown {
		s.info("Чат зашифровано. Повідомлень, які ви поки не можете прочитати: %d. Вони з'являться, щойно власник вас упустить.", s.locked)
	}
	s.lockedShown = s.locked > 0
	// Перша відмова звичайна: доки простір не відкрито, невідомо, що він приватний.
	if s.refused != net.CodeNoAccess {
		s.barred, s.barredShown = time.Time{}, false
	} else if s.barred.IsZero() {
		s.barred = time.Now()
	} else if !s.barredShown && time.Since(s.barred) > slowSave {
		s.barredShown = true
		s.info("Хост не віддає вам цей чат: вас ще не впустили, запрошення вимкнули або доступ забрали.")
	}
}

// ask просить доступ за запрошенням, з яким відкрили чат (ACL-10).
func (s *session) ask(mayWrite bool) {
	invite := s.invite
	s.invite = ""
	switch {
	case mayWrite:
	case strings.TrimSpace(s.name) == "":
		s.info("Щоб попросити доступ, відкрийте запрошення ще раз і назвіться: --name ІМ'Я")
	default:
		if err := s.client.Ask(invite, s.name); err != nil {
			s.info("Не вдалося попросити доступ: %v", err)
			return
		}
		s.info("Прохання надіслано. Писати можна буде, щойно власник дозволить.")
	}
}

// reportBehind попереджає про хости, які не показують усього, що відомо чату (LC-3).
func (s *session) reportBehind(st replica.SpaceStatus) {
	now := map[core.PublicKey]bool{}
	for _, h := range st.Behind {
		now[h] = true
		if !s.behind[h] {
			s.info("Увага: хост %s понад хвилину показує не всі записи. Він щось приховує або відстав. Якщо це не мине, власник може прибрати його: /drop-host %s", h.String()[:8], h)
		}
	}
	for h := range s.behind {
		if !now[h] && slices.Contains(st.Active, h) {
			s.info("Хост %s знову показує все.", h.String()[:8])
		}
	}
	s.behind = now
}

// reportCopies каже, коли копій менше, ніж потрібно, і коли їх знову вистачає
// (REP-9a). Про нові простори й короткі затримки мовчить.
func (s *session) reportCopies(st replica.SpaceStatus) {
	if st.Copies >= st.Want {
		if s.copying {
			s.info("Повних копій знову вистачає: %d.", st.Copies)
		}
		s.lacking, s.copying = time.Time{}, false
		return
	}
	if s.lacking.IsZero() {
		s.lacking = time.Now()
	}
	if !s.copying && !st.Degraded && time.Since(s.lacking) > slowCopy {
		s.copying = true
		s.info("Повних копій на зв'язку: %d з %d. Якщо хост не повернеться, його замінить запасний, а якщо такого немає, власник може додати: /add-host КОД. Поки не закривайте чат.", st.Copies, st.Want)
	}
}

func shorten(s string) string {
	r := []rune(chat.Printable(s))
	if len(r) > 40 {
		return string(r[:40]) + "…"
	}
	return string(r)
}

// messages повертає чинні повідомлення в канонічному порядку (OP-9) і скільки з них
// прочитати не можна, бо немає ключа.
func messages(r *replica.Client, g *core.Graph) (out []line, locked int) {
	for _, id := range g.Effective() {
		op := g.Get(id)
		if op.Kind() != core.KindData {
			continue
		}
		payload, err := r.Read(op)
		if errors.Is(err, vault.ErrNoKey) {
			locked++
			continue
		}
		m, err := chat.Decode(payload)
		if err != nil {
			m = chat.Message{Text: "[повідомлення невідомого формату]", Time: time.Unix(0, 0)}
		}
		// Ім'я може обрати хто завгодно, тому поруч завжди початок ключа.
		author := op.Author().String()[:8]
		if m.Name != "" {
			author = chat.Printable(m.Name) + "·" + author
		}
		out = append(out, line{id: id,
			text: fmt.Sprintf("%s [%s] %s", m.Time.Format("02.01 15:04"), author, chat.Printable(m.Text))})
	}
	return out, locked
}

// handle виконує введений рядок.
func (s *session) handle(input string) (quit bool) {
	cmd, arg, _ := strings.Cut(input, " ")
	arg = strings.TrimSpace(arg)
	var err error
	switch {
	case input == "":
	case !strings.HasPrefix(input, "/"):
		err = s.say(input)
	case cmd == "/quit":
		return true
	case cmd == "/help":
		fmt.Fprint(s.out, chatHelp)
	case cmd == "/key":
		s.info("%s", s.client.User())
	case cmd == "/invite":
		if s.private() {
			var invite string
			if invite, err = s.client.Invite(s.space); err == nil {
				s.info("Запрошення: %s", invite)
				s.info("За ним людина просить доступ, а ви відповідаєте /allow. Після цього вона прочитає всю історію. Публічно його не викладайте.")
			}
			break
		}
		var link string
		if link, err = s.client.Link(s.space); err == nil {
			s.info("Посилання: %s", link)
			s.info("Хто приєднається, зможе читати. Щоб дозволити писати, виконайте /allow з його ключем.")
			if invite, denied := s.client.Invite(s.space); denied == nil {
				s.info("Запрошення: %s", invite)
				s.info("За ним людина ще й просить доступ, а ви відповідаєте /allow. Публічно його не викладайте.")
			}
		}
	case cmd == "/allow", cmd == "/revoke":
		var key [32]byte
		if key, err = link.ParseKey(arg); err != nil {
			break
		}
		change := core.ACLChange{Key: key, Role: core.RoleWriter}
		if cmd == "/revoke" {
			change = core.ACLChange{Key: key, Revoke: true}
		}
		if err = s.append(core.KindACL, change.Encode(), input); err == nil {
			s.info("Гаразд, надсилаю хостам.")
		}
	case cmd == "/hosts":
		err = s.hosts()
	case cmd == "/add-host":
		err = s.client.AddHosts(s.space, strings.Fields(arg))
	case cmd == "/drop-host":
		var key [32]byte
		if key, err = link.ParseKey(arg); err == nil {
			err = s.client.DropHost(s.space, key)
		}
	case cmd == "/history":
		var lines []line
		err = s.client.Do(func(r *replica.Client) error { lines, _ = messages(r, r.Space(s.space).Graph()); return nil })
		for _, l := range lines {
			fmt.Fprintln(s.out, l.text)
		}
	default:
		s.info("Немає команди %s. Допомога: /help", cmd)
	}
	switch {
	case errors.Is(err, vault.ErrNoKey):
		s.info("Ключа до цього чату ще немає. Він надійде, щойно власник або адмін буде на зв'язку.")
	case errors.Is(err, core.ErrForbidden):
		s.info("У вас немає на це права. Попросіть власника виконати: /allow %s", s.client.User())
	case errors.Is(err, core.ErrRejected):
		s.info("Правила цього чату не приймають таке повідомлення: %v", err)
	case err != nil:
		s.info("Не вдалося: %v", err)
	}
	return false
}

// private каже, чи зашифровано чат.
func (s *session) private() (yes bool) {
	s.client.Do(func(r *replica.Client) error { yes = r.Space(s.space).Graph().Manifest().Private; return nil })
	return yes
}

func (s *session) say(text string) error {
	payload, err := chat.Message{Name: s.name, Text: text, Time: time.Now()}.Encode()
	if err != nil {
		return err
	}
	return s.append(core.KindData, payload, text)
}

func (s *session) append(kind core.Kind, payload []byte, text string) error {
	return s.client.Do(func(r *replica.Client) error {
		op, err := r.Append(s.space, kind, payload)
		if err == nil {
			// EventSaved прийде пізніше: квитанцій ще ні від кого немає.
			s.mine[op.ID()] = &own{text: text, sent: time.Now(), data: kind == core.KindData}
		}
		return err
	})
}

func (s *session) hosts() error {
	return s.client.Do(func(r *replica.Client) error {
		status, _ := r.Status(s.space)
		for _, g := range r.Space(s.space).Graph().Pool() {
			role := "запасний"
			if slices.Contains(status.Active, g.Host()) {
				role = "зберігає"
			}
			s.info("%s %s", g.Host(), role)
		}
		return nil
	})
}
