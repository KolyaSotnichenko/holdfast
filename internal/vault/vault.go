package vault

import (
	"crypto/ed25519"
	"crypto/hpke"
	"errors"
	"io"
	"maps"
	"slices"

	"golang.org/x/crypto/chacha20poly1305"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
)

// ErrNoKey: ключа простору ще ніхто не передав.
var ErrNoKey = errors.New("vault: no space key yet")

// Vault знає ключі одного приватного простору, доступні одній людині. Усе виводиться з
// графа й ключа людини, тому окремо нічого не зберігається.
type Vault struct {
	self core.PublicKey
	key  hpke.PrivateKey
	rand io.Reader
	g    *core.Graph

	seen   int                // стільки операцій графа вже переглянуто
	epochs map[core.ID]*epoch // за ID операції keys, яка створила ключ
	order  []core.ID          // epochs у порядку надходження
	boxes  []box
}

// epoch це один ключ простору.
type epoch struct {
	check core.ID
	prev  []core.Envelope
	key   *core.SpaceKey          // nil, доки не розшифровано
	to    map[core.PublicKey]bool // кому передано
	has   map[core.PublicKey]bool // хто може його мати: to і всі, хто дістане його з новішого ключа
}

type box struct {
	core.Box
	done bool
}

// New створює Vault для графа приватного простору.
func New(user ed25519.PrivateKey, g *core.Graph, rand io.Reader) (*Vault, error) {
	key, err := agreementKey(user)
	if err != nil {
		return nil, err
	}
	return &Vault{self: core.PublicKeyOf(user), key: key, rand: rand, g: g, epochs: map[core.ID]*epoch{}}, nil
}

// update переглядає нові операції. Беремо й нечинні: ними теж могли зашифрувати записи, і
// їхні скриньки теж хтось отримав.
func (v *Vault) update() {
	fresh := false
	ids := v.g.Since(v.seen)
	v.seen += len(ids)
	for _, id := range ids {
		k, ok := v.g.Get(id).Keys()
		if !ok {
			continue
		}
		fresh = true
		if k.Check != nil {
			v.epochs[id] = &epoch{check: *k.Check, prev: k.Prev, to: map[core.PublicKey]bool{}, has: map[core.PublicKey]bool{}}
			v.order = append(v.order, id)
		}
		for _, b := range k.Boxes {
			if b.Of == (core.ID{}) {
				b.Of = id
			}
			v.boxes = append(v.boxes, box{Box: b})
		}
	}
	if !fresh {
		return
	}
	for i := range v.boxes {
		b := &v.boxes[i]
		e := v.epochs[b.Of]
		if e == nil || b.done {
			continue // операція з цим ключем може бути паралельною і ще надійти
		}
		b.done, e.to[b.To], e.has[b.To] = true, true, true
		if b.To == v.self && e.key == nil {
			if raw, err := openBox(v.key, context(domainBox, v.g.Space(), b.To), b.CT); err == nil {
				e.learn(raw)
			}
		}
	}
	for again := true; again; {
		again = false
		for _, id := range v.order {
			e := v.epochs[id]
			if e.key == nil {
				continue
			}
			for _, p := range e.prev {
				if old := v.epochs[p.Key]; old != nil && old.key == nil {
					if raw, err := open(*e.key, p, context(domainPrev, v.g.Space(), p.Key)); err == nil {
						again = old.learn(raw) || again
					}
				}
			}
		}
	}
	// Хто має новіший ключ, той дістане й попередні, навіть якщо скриньки з ними не отримував.
	for again := true; again; {
		again = false
		for _, id := range slices.Backward(v.order) {
			for _, p := range v.epochs[id].prev {
				if old := v.epochs[p.Key]; old != nil {
					before := len(old.has)
					maps.Copy(old.has, v.epochs[id].has)
					again = again || len(old.has) > before
				}
			}
		}
	}
}

// learn запам'ятовує ключ, якщо він справжній.
func (e *epoch) learn(raw []byte) bool {
	if len(raw) != len(core.SpaceKey{}) {
		return false
	}
	if k := core.SpaceKey(raw); k.Check() == e.check {
		e.key = &k
	}
	return e.key != nil
}

// current повертає ключ, яким шифрувати нові записи (PRIV-3): останній чинний у порядку
// OP-6, але за змоги такий, якого не має ніхто без ролі. clean каже, чи знайшовся такий.
func (v *Vault) current() (id core.ID, clean bool) {
	may := map[core.PublicKey]bool{}
	for _, m := range v.g.Members() {
		may[m.Key] = m.Role.MayRead()
	}
	for _, op := range v.g.Effective() {
		e := v.epochs[op]
		if e == nil || e.key == nil {
			continue
		}
		ok := true
		for to := range e.has {
			ok = ok && may[to]
		}
		if ok || !clean {
			id, clean = op, ok
		}
	}
	return id, clean
}

// Ready каже, чи є ключ для нових записів.
func (v *Vault) Ready() bool {
	v.update()
	return slices.ContainsFunc(v.order, func(id core.ID) bool { return v.epochs[id].key != nil })
}

func (v *Vault) seal(id core.ID, key core.SpaceKey, aad, text []byte) (core.Envelope, error) {
	e := core.Envelope{Key: id}
	if _, err := io.ReadFull(v.rand, e.Nonce[:]); err != nil {
		return e, err
	}
	a, err := chacha20poly1305.NewX(key[:])
	if err != nil {
		return e, err
	}
	e.CT = a.Seal(nil, e.Nonce[:], text, aad)
	return e, nil
}

// Seal шифрує вміст нової операції data (PRIV-1).
func (v *Vault) Seal(text []byte) ([]byte, error) {
	v.update()
	id, _ := v.current()
	if id == (core.ID{}) {
		return nil, ErrNoKey
	}
	e, err := v.seal(id, *v.epochs[id].key, context(domainData, v.g.Space(), v.self), text)
	if err != nil {
		return nil, err
	}
	return e.Encode(), nil
}

// Open розшифровує вміст операції data.
func (v *Vault) Open(op *core.Op) ([]byte, error) {
	v.update()
	e, err := core.DecodeEnvelope(op.Payload())
	if err != nil {
		return nil, err
	}
	k := v.epochs[e.Key]
	if k == nil || k.key == nil {
		return nil, ErrNoKey
	}
	text, err := open(*k.key, e, context(domainData, v.g.Space(), op.Author()))
	if err != nil {
		return nil, ErrSealed
	}
	return text, nil
}

// tips повертає ключі, які не можна дістати з інших відомих ключів. Зазвичай такий один.
// Кілька їх стає, коли два адміни змінили ключ паралельно.
func (v *Vault) tips() (ids []core.ID) {
	covered := map[core.ID]bool{}
	for _, e := range v.epochs {
		if e.key != nil {
			for _, p := range e.prev {
				covered[p.Key] = true
			}
		}
	}
	for _, id := range v.order {
		if v.epochs[id].key != nil && !covered[id] {
			ids = append(ids, id)
		}
	}
	return ids
}

// Plan каже, яку операцію keys тепер має створити власник чи адмін, або nil, якщо все
// гаразд (PRIV-2c, PRIV-3). Після неї варто спитати ще раз: за раз ключ дістають до
// MaxBoxes людей.
func (v *Vault) Plan() ([]byte, error) {
	v.update()
	var people []core.PublicKey
	for _, m := range v.g.Members() {
		if m.Role.MayRead() {
			people = append(people, m.Key)
		}
	}
	share := core.KeyShare{}
	give := func(to core.PublicKey, of core.ID, key core.SpaceKey) {
		if len(share.Boxes) == core.MaxBoxes {
			return
		}
		// Комусь могли дати роль за зіпсованим ключем. Решті це не має заважати.
		if ct, err := sealBox(to, context(domainBox, v.g.Space(), to), key[:]); err == nil {
			share.Boxes = append(share.Boxes, core.Box{To: to, Of: of, CT: ct})
		}
	}
	tips := v.tips()
	if _, clean := v.current(); !clean {
		if len(tips) == 0 && len(v.epochs) > 0 {
			return nil, nil // ключі є, але нам їх не передали: новий відрізав би нас від історії
		}
		var key core.SpaceKey
		if _, err := io.ReadFull(v.rand, key[:]); err != nil {
			return nil, err
		}
		check := key.Check()
		share.Check = &check
		for _, id := range tips[max(0, len(tips)-core.MaxPrev):] {
			e, err := v.seal(id, key, context(domainPrev, v.g.Space(), id), v.epochs[id].key[:])
			if err != nil {
				return nil, err
			}
			share.Prev = append(share.Prev, e)
		}
		for _, to := range people {
			give(to, core.ID{}, key)
		}
		return share.Encode(), nil
	}
	for _, id := range tips {
		for _, to := range people {
			if !v.epochs[id].to[to] {
				give(to, id, *v.epochs[id].key)
			}
		}
	}
	if len(share.Boxes) == 0 {
		return nil, nil
	}
	return share.Encode(), nil
}

// SealName кладе ім'я в прохання так, щоб його прочитали лише ті, хто може відповісти:
// власник і адміни (ACL-10a). person це ключ, для якого просять доступ.
func (v *Vault) SealName(person core.PublicKey, name string) (boxes []core.Box, err error) {
	if err := core.CheckJoinName(name); err != nil {
		return nil, err
	}
	for _, m := range v.g.Members() {
		if m.Role != core.RoleOwner && m.Role != core.RoleAdmin || len(boxes) == core.MaxJoinBoxes {
			continue
		}
		if ct, err := sealBox(m.Key, context(domainName, v.g.Space(), person), []byte(name)); err == nil {
			boxes = append(boxes, core.Box{To: m.Key, CT: ct})
		}
	}
	if len(boxes) == 0 {
		return nil, ErrSealed
	}
	return boxes, nil
}

// Name повертає ім'я з прохання або порожній рядок, якщо його писали не нам чи воно
// неправильне.
func (v *Vault) Name(r core.JoinRequest) string {
	for _, b := range r.Boxes {
		if b.To != v.self {
			continue
		}
		raw, err := openBox(v.key, context(domainName, v.g.Space(), r.Key), b.CT)
		if name := string(raw); err == nil && core.CheckJoinName(name) == nil {
			return name
		}
	}
	return ""
}
