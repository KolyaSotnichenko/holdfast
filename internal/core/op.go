// Package core містить чисту логіку Holdfast: операції, їхній граф, канонічний
// порядок і права. Тут немає мережі, диска, годинника чи випадковості: усе змінне
// передає той, хто викликає.
package core

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
)

const (
	// Version це версія формату операції.
	Version = 1
	// MaxPayload це найбільший payload у байтах (OP-1).
	MaxPayload = 256 << 10
	// MaxParents це найбільша кількість батьків (OP-1).
	MaxParents = 16

	// maxOpSize обмежує повне кодування. Усі поля, крім payload, завжди
	// вміщуються в 1 КіБ.
	maxOpSize = MaxPayload + 1<<10
)

// ID це SHA-256-ідентифікатор операції. Простір позначаємо ID його операції
// genesis.
type ID [sha256.Size]byte

func (id ID) String() string { return hex.EncodeToString(id[:]) }

// Compare порівнює ID побайтово.
func (id ID) Compare(other ID) int { return slices.Compare(id[:], other[:]) }

// PublicKey це публічний ключ Ed25519.
type PublicKey [ed25519.PublicKeySize]byte

func (k PublicKey) String() string { return hex.EncodeToString(k[:]) }

// PublicKeyOf повертає публічну половину ключа.
func PublicKeyOf(key ed25519.PrivateKey) PublicKey {
	return PublicKey(key.Public().(ed25519.PublicKey))
}

// Kind це тип операції.
type Kind string

const (
	KindGenesis Kind = "genesis"
	KindData    Kind = "data"
	KindACL     Kind = "acl"
	KindHosts   Kind = "hosts"
	KindRules   Kind = "rules"
	KindJoin    Kind = "join"
	KindKeys    Kind = "keys"
)

// Body це частина операції, яку обирає автор.
type Body struct {
	Space   ID
	Parents []ID // строго за зростанням
	Kind    Kind
	Payload []byte
}

// Op це підписана незмінна операція. Отримати її можна лише із Sign або Decode,
// тому її формат і підпис уже перевірено. Чи мав автор право її створити, вирішує
// Graph.
type Op struct {
	body   Body
	author PublicKey
	sig    [ed25519.SignatureSize]byte

	raw []byte
	id  ID

	manifest *Manifest    // є, коли kind дорівнює genesis
	acl      *ACLChange   // є, коли kind дорівнює acl
	grants   []*Grant     // є, коли kind дорівнює hosts
	rules    *ruleModule  // є, коли kind дорівнює rules
	join     *JoinRequest // є, коли kind дорівнює join
	keys     *KeyShare    // є, коли kind дорівнює keys
}

func (o *Op) ID() ID            { return o.id }
func (o *Op) Space() ID         { return o.body.Space }
func (o *Op) Author() PublicKey { return o.author }
func (o *Op) Kind() Kind        { return o.body.Kind }

// Subject повертає ключ, роль якого змінює acl-операція.
func (o *Op) Subject() (key PublicKey, ok bool) {
	if o.acl == nil {
		return key, false
	}
	return o.acl.Key, true
}

// Join повертає прохання про доступ, якщо це операція join.
func (o *Op) Join() (r JoinRequest, ok bool) {
	if o.join == nil {
		return r, false
	}
	return *o.join, true
}

// Parents повертає копію списку батьків.
func (o *Op) Parents() []ID { return slices.Clone(o.body.Parents) }

// Payload повертає копію payload.
func (o *Op) Payload() []byte { return slices.Clone(o.body.Payload) }

// Encode повертає копію детермінованого кодування разом із підписом.
func (o *Op) Encode() []byte { return slices.Clone(o.raw) }

// Sign створює операцію й підписує її ключем key.
func Sign(key ed25519.PrivateKey, body Body) (*Op, error) {
	body.Parents = slices.Clone(body.Parents)
	body.Payload = slices.Clone(body.Payload)
	o := &Op{body: body, author: PublicKeyOf(key)}
	if err := o.check(); err != nil {
		return nil, err
	}
	o.sig = [ed25519.SignatureSize]byte(ed25519.Sign(key, signedMessage(domainOp, encodeBody(o))))
	o.seal(encodeOp(o))
	return o, nil
}

// Decode розбирає операцію й перевіряє її формат і підпис. Приймає лише
// детерміноване кодування.
func Decode(raw []byte) (*Op, error) {
	if len(raw) > maxOpSize {
		return nil, ErrPayloadTooLarge
	}
	raw = slices.Clone(raw)
	o, err := decodeOp(raw)
	if err != nil {
		return nil, err
	}
	if err := o.check(); err != nil {
		return nil, err
	}
	if !verify(o.author, signedMessage(domainOp, encodeBody(o)), o.sig[:]) {
		return nil, ErrBadSignature
	}
	o.seal(raw)
	return o, nil
}

// seal зберігає остаточне кодування та обчислений із нього ID.
func (o *Op) seal(raw []byte) {
	o.raw = raw
	o.id = sha256.Sum256(raw)
}

// check перевіряє все, що видно із самої операції, крім підпису, і розбирає ті
// payload, які розуміє core.
func (o *Op) check() error {
	b := &o.body
	if len(b.Payload) > MaxPayload {
		return ErrPayloadTooLarge
	}
	if len(b.Parents) > MaxParents {
		return fmt.Errorf("%w: %d parents", ErrBadParents, len(b.Parents))
	}
	for i := 1; i < len(b.Parents); i++ {
		if b.Parents[i-1].Compare(b.Parents[i]) >= 0 {
			return fmt.Errorf("%w: not strictly ascending", ErrBadParents)
		}
	}
	switch b.Kind {
	case KindGenesis:
		return o.checkGenesis()
	case KindACL:
		change, err := decodeACLChange(b.Payload)
		if err != nil {
			return err
		}
		o.acl = change
	case KindHosts:
		grants, err := decodeHosts(b.Payload, b.Space, o.author)
		if err != nil {
			return err
		}
		o.grants = grants
	case KindRules:
		rules, err := decodeRules(b.Payload)
		if err != nil {
			return err
		}
		o.rules = rules
	case KindJoin:
		join, err := decodeJoin(b.Payload)
		if err != nil {
			return err
		}
		o.join = join
	case KindKeys:
		keys, err := decodeKeys(b.Payload)
		if err != nil {
			return err
		}
		o.keys = keys
	case KindData:
	default:
		return fmt.Errorf("%w: %q", ErrBadKind, b.Kind)
	}
	if len(b.Parents) == 0 {
		return fmt.Errorf("%w: %s needs at least one", ErrBadParents, b.Kind)
	}
	return nil
}

func (o *Op) checkGenesis() error {
	if len(o.body.Parents) != 0 {
		return fmt.Errorf("%w: genesis has parents", ErrBadParents)
	}
	if o.body.Space != (ID{}) {
		return fmt.Errorf("%w: genesis names a space", ErrBadManifest)
	}
	m, err := decodeManifest(o.body.Payload)
	if err != nil {
		return err
	}
	// Інакше будь-хто міг би створити простір від чужого імені.
	if m.Owner != o.author {
		return fmt.Errorf("%w: not signed by the owner", ErrBadManifest)
	}
	o.manifest = m
	return nil
}
