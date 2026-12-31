package core

import (
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/KolyaSotnichenko/holdfast/internal/cbor"
)

// MaxJoinName це найдовше ім'я в проханні, у байтах (ACL-10).
const MaxJoinName = 64

const domainInvite = "holdfast/invite/v1"

// JoinRequest це payload операції join: людина просить доступ (ACL-10). Ім'я вона
// назвала сама. У приватному просторі ім'я лежить у скриньках для тих, хто може
// відповісти, а Name порожнє (ACL-10a).
type JoinRequest struct {
	Key   PublicKey
	Name  string
	Boxes []Box
}

// Encode повертає детерміноване кодування r.
func (r JoinRequest) Encode() []byte {
	b := cbor.AppendHead(nil, cbor.MajorMap, 2)
	b = cbor.AppendBytes(cbor.AppendText(b, "key"), r.Key[:])
	if len(r.Boxes) > 0 {
		return appendBoxes(cbor.AppendText(b, "boxes"), r.Boxes)
	}
	return cbor.AppendText(cbor.AppendText(b, "name"), r.Name)
}

func decodeJoin(raw []byte) (*JoinRequest, error) {
	var j JoinRequest
	r := cbor.NewReader(raw)
	if n := r.Head(cbor.MajorMap); r.Err() == nil && n != 2 {
		r.Malformed("%d fields", n)
	}
	r.Key("key")
	r.Fixed(j.Key[:])
	switch field := r.Text(); field {
	case "name":
		j.Name = r.Text()
	case "boxes":
		j.Boxes = readBoxes(r, MaxJoinBoxes)
	default:
		r.Malformed("map key %q", field)
	}
	if err := r.Done(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBadJoin, err)
	}
	if len(j.Boxes) == 0 {
		return &j, CheckJoinName(j.Name)
	}
	for _, b := range j.Boxes {
		if b.Of != (ID{}) {
			return nil, fmt.Errorf("%w: a box names a key", ErrBadJoin)
		}
	}
	return &j, nil
}

// CheckJoinName перевіряє ім'я в проханні (ACL-10).
func CheckJoinName(name string) error {
	if len(name) > MaxJoinName || strings.TrimSpace(name) == "" || !utf8.ValidString(name) {
		return fmt.Errorf("%w: name %q", ErrBadJoin, name)
	}
	return nil
}

// InviteKey виводить n-й ключ запрошення людини до простору (ACL-9). Зберігати його не
// треба.
func InviteKey(user ed25519.PrivateKey, space ID, n uint32) ed25519.PrivateKey {
	info := binary.BigEndian.AppendUint32(signedMessage(domainInvite, space[:]), n)
	seed, err := hkdf.Key(sha256.New, user.Seed(), nil, string(info), ed25519.SeedSize)
	if err != nil {
		panic(err) // можливо лише для завеликої довжини
	}
	return ed25519.NewKeyFromSeed(seed)
}

// Joins повертає, скільки операцій join створив ключ запрошення, разом із тими, що ще
// чекають на батьків.
func (g *Graph) Joins(guest PublicKey) int { return g.joins[guest] }

// Request це прохання, яке чекає на відповідь (ACL-11).
type Request struct {
	JoinRequest
	Op    ID
	Guest PublicKey // ключ запрошення
}

// Requests повертає прохання, на які ще не відповіли, у канонічному порядку. effective
// це відповідь Effective.
func (g *Graph) Requests(effective []ID) []Request {
	if len(g.joins) == 0 {
		return nil
	}
	acl := g.allACL()
	role := func(key PublicKey) Role { return g.standingIn(acl, key).role }
	answers := map[PublicKey][]int{} // чинні acl-операції про ключ
	var out []Request
	for _, id := range effective {
		op := g.Get(id)
		if op.acl != nil {
			answers[op.acl.Key] = append(answers[op.acl.Key], g.index[id])
		}
		if op.join == nil || role(op.join.Key) != RoleNone || role(op.author) != RoleGuest {
			continue
		}
		out = slices.DeleteFunc(out, func(r Request) bool { return r.Key == op.join.Key })
		out = append(out, Request{*op.join, id, op.author})
	}
	return slices.DeleteFunc(out, func(r Request) bool { return g.answered(r.Op, answers[r.Key]) })
}

// Answered каже, що на прохання op уже відповіли: серед його нащадків є чинна
// acl-операція про цей ключ.
func (g *Graph) Answered(op ID, effective []ID) bool {
	var acl []int
	for _, id := range effective {
		if a := g.Get(id); a.acl != nil && a.acl.Key == g.Get(op).join.Key {
			acl = append(acl, g.index[id])
		}
	}
	return g.answered(op, acl)
}

func (g *Graph) answered(op ID, acl []int) bool {
	return slices.ContainsFunc(acl, func(i int) bool { return g.withAncestors([]int{i})[g.index[op]] })
}
