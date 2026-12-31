package core

import (
	"crypto/ed25519"
	"crypto/sha256"
	"errors"
	"fmt"

	"github.com/KolyaSotnichenko/holdfast/internal/cbor"
)

// Формати приватних просторів (розділ 13 SPEC). Тут лише кодування й перевірка форми:
// саме шифрування живе в пакеті vault, бо йому потрібна випадковість.

const (
	// MaxBoxes це найбільше скриньок в одній операції keys (PRIV-2).
	MaxBoxes = 1024
	// MaxPrev це найбільше попередніх ключів в одній операції keys (PRIV-2a).
	MaxPrev = 64
	// MaxJoinBoxes це найбільше скриньок в одному проханні (ACL-10a).
	MaxJoinBoxes = 16
	// NonceSize це розмір nonce для XChaCha20-Poly1305.
	NonceSize = 24

	maxBoxCT = 256 // байтів
	tagSize  = 16  // Poly1305

	domainKeyCheck = "holdfast/key-check/v1"
)

var (
	// ErrBadKeys: неправильний payload операції keys.
	ErrBadKeys = errors.New("core: bad keys payload")
	// ErrPlain: у приватному просторі вміст має бути зашифрований, а в неприватному ні
	// (PRIV-1, ACL-10a).
	ErrPlain = errors.New("core: wrong form for this kind of space")
)

// SpaceKey це ключ, яким зашифровано записи приватного простору.
type SpaceKey [32]byte

// Check повертає відбиток ключа. Він не дає підсунути під той самий ID інший ключ
// (PRIV-2). Ключ випадковий, тому відбиток нічого про нього не каже.
func (k SpaceKey) Check() ID { return sha256.Sum256(signedMessage(domainKeyCheck, k[:])) }

// Envelope це вміст, зашифрований ключем простору (PRIV-1). Key це ID операції keys, яка
// цей ключ створила.
type Envelope struct {
	Key   ID
	Nonce [NonceSize]byte
	CT    []byte
}

// Encode повертає детерміноване кодування e.
func (e Envelope) Encode() []byte { return e.append(nil) }

func (e Envelope) append(b []byte) []byte {
	b = cbor.AppendHead(b, cbor.MajorMap, 3)
	b = cbor.AppendBytes(cbor.AppendText(b, "ct"), e.CT)
	b = cbor.AppendBytes(cbor.AppendText(b, "key"), e.Key[:])
	return cbor.AppendBytes(cbor.AppendText(b, "nonce"), e.Nonce[:])
}

func (e *Envelope) read(r *cbor.Reader) {
	if n := r.Head(cbor.MajorMap); r.Err() == nil && n != 3 {
		r.Malformed("%d fields", n)
	}
	r.Key("ct")
	e.CT = r.Bytes()
	if r.Err() == nil && len(e.CT) < tagSize {
		r.Malformed("ciphertext of %d bytes", len(e.CT))
	}
	r.Key("key")
	r.Fixed(e.Key[:])
	r.Key("nonce")
	r.Fixed(e.Nonce[:])
}

// DecodeEnvelope розбирає payload операції data приватного простору.
func DecodeEnvelope(raw []byte) (e Envelope, err error) {
	r := cbor.NewReader(raw)
	e.read(r)
	if err := r.Done(); err != nil {
		return Envelope{}, fmt.Errorf("%w: %w", ErrPlain, err)
	}
	return e, nil
}

// Box це щось, зашифроване для однієї людини (HPKE). В операції keys це ключ простору:
// Of називає операцію, яка його створила, а нуль означає саме цю.
type Box struct {
	To PublicKey
	Of ID
	CT []byte
}

func appendBoxes(b []byte, boxes []Box) []byte {
	b = cbor.AppendHead(b, cbor.MajorArray, uint64(len(boxes)))
	for _, x := range boxes {
		fields := uint64(2)
		if x.Of != (ID{}) {
			fields++
		}
		b = cbor.AppendHead(b, cbor.MajorMap, fields)
		b = cbor.AppendBytes(cbor.AppendText(b, "ct"), x.CT)
		if x.Of != (ID{}) {
			b = cbor.AppendBytes(cbor.AppendText(b, "of"), x.Of[:])
		}
		b = cbor.AppendBytes(cbor.AppendText(b, "to"), x.To[:])
	}
	return b
}

func readBoxes(r *cbor.Reader, limit uint64) (boxes []Box) {
	n := r.Head(cbor.MajorArray)
	if r.Err() == nil && (n == 0 || n > limit) {
		r.Malformed("%d boxes", n)
	}
	for ; n > 0 && r.Err() == nil; n-- {
		var x Box
		fields := r.Head(cbor.MajorMap)
		if r.Err() == nil && fields != 2 && fields != 3 {
			r.Malformed("%d fields", fields)
		}
		r.Key("ct")
		x.CT = r.Bytes()
		if len(x.CT) > maxBoxCT {
			r.Malformed("box of %d bytes", len(x.CT))
		}
		if fields == 3 {
			r.Key("of")
			r.Fixed(x.Of[:])
			if r.Err() == nil && x.Of == (ID{}) {
				r.Malformed("zero key id")
			}
		}
		r.Key("to")
		r.Fixed(x.To[:])
		boxes = append(boxes, x)
	}
	return boxes
}

// KeyShare це payload операції keys (PRIV-2). Вона створює новий ключ простору, або роздає
// наявні, або робить і те й те.
type KeyShare struct {
	Check *ID        // відбиток нового ключа, nil, якщо нового немає
	Prev  []Envelope // попередні ключі, зашифровані новим
	Boxes []Box
}

// Encode повертає детерміноване кодування k.
func (k KeyShare) Encode() []byte {
	fields := uint64(1)
	if k.Check != nil {
		fields = 3
	}
	b := cbor.AppendHead(nil, cbor.MajorMap, fields)
	if k.Check != nil {
		b = cbor.AppendHead(cbor.AppendText(b, "prev"), cbor.MajorArray, uint64(len(k.Prev)))
		for _, e := range k.Prev {
			b = e.append(b)
		}
	}
	b = appendBoxes(cbor.AppendText(b, "boxes"), k.Boxes)
	if k.Check != nil {
		b = cbor.AppendBytes(cbor.AppendText(b, "check"), k.Check[:])
	}
	return b
}

func decodeKeys(raw []byte) (*KeyShare, error) {
	var k KeyShare
	r := cbor.NewReader(raw)
	fields := r.Head(cbor.MajorMap)
	if r.Err() == nil && fields != 1 && fields != 3 {
		r.Malformed("%d fields", fields)
	}
	if fields == 3 {
		r.Key("prev")
		n := r.Head(cbor.MajorArray)
		if r.Err() == nil && n > MaxPrev {
			r.Malformed("%d previous keys", n)
		}
		for ; n > 0 && r.Err() == nil; n-- {
			var e Envelope
			e.read(r)
			k.Prev = append(k.Prev, e)
		}
	}
	r.Key("boxes")
	k.Boxes = readBoxes(r, MaxBoxes)
	if fields == 3 {
		k.Check = new(ID)
		r.Key("check")
		r.Fixed(k.Check[:])
	}
	for _, x := range k.Boxes {
		if fields == 1 && x.Of == (ID{}) {
			r.Malformed("a box for a key that is not here")
		}
	}
	if err := r.Done(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBadKeys, err)
	}
	return &k, nil
}

// Keys повертає розібраний payload, якщо це операція keys. Змінювати його не можна.
func (o *Op) Keys() (k KeyShare, ok bool) {
	if o.keys == nil {
		return k, false
	}
	return *o.keys, true
}

// checkForm перевіряє, що вміст операції відповідає виду простору (PRIV-1, ACL-10a).
func (g *Graph) checkForm(op *Op) error {
	switch {
	case op.Kind() == KindData && g.manifest.Private:
		_, err := DecodeEnvelope(op.body.Payload)
		return err
	case op.join != nil && (len(op.join.Boxes) > 0) != g.manifest.Private:
		return fmt.Errorf("%w: join", ErrPlain)
	}
	return nil
}

// Member це ключ, який має роль.
type Member struct {
	Key  PublicKey
	Role Role
}

// Members повертає всі ключі з ролями: спершу власника, далі в порядку OP-6 першої згадки.
func (g *Graph) Members() []Member {
	all := g.allACL()
	out := []Member{{g.manifest.Owner, RoleOwner}}
	seen := map[PublicKey]bool{g.manifest.Owner: true}
	if len(all.ops) == 0 {
		return out
	}
	set := make([]int, 0, len(g.nodes))
	for i := range g.withAncestors(all.ops) {
		set = append(set, i)
	}
	for _, i := range g.canonical(set) {
		op := g.nodes[i].op
		if op.acl == nil || seen[op.acl.Key] {
			continue
		}
		seen[op.acl.Key] = true
		if role := g.standingIn(all, op.acl.Key).role; role != RoleNone {
			out = append(out, Member{op.acl.Key, role})
		}
	}
	return out
}

// MayRead каже, чи дає роль ключ простору (PRIV-2). Ключ запрошення його не має.
func (r Role) MayRead() bool { return r.rank() >= RoleReader.rank() }

const domainAccess = "holdfast/access/v1"

func accessMessage(space ID, node PublicKey) []byte {
	return signedMessage(domainAccess, append(space[:], node[:]...))
}

// SignAccess підписує дозвіл вузлу node читати простір від імені ключа key (PRIV-5a). Чужий
// підпис нікому не допоможе: NodeID співрозмовника доводить сам канал (NET-1).
func SignAccess(key ed25519.PrivateKey, space ID, node PublicKey) [ed25519.SignatureSize]byte {
	return [ed25519.SignatureSize]byte(ed25519.Sign(key, accessMessage(space, node)))
}

// VerifyAccess перевіряє підпис із SignAccess.
func VerifyAccess(key PublicKey, space ID, node PublicKey, sig [ed25519.SignatureSize]byte) bool {
	return verify(key, accessMessage(space, node), sig[:])
}
