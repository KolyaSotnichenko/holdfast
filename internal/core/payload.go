package core

import (
	"fmt"
	"slices"

	"github.com/KolyaSotnichenko/holdfast/internal/cbor"
)

// MaxPool це найбільша кількість хостів у пулі простору (HOST-3).
const MaxPool = 16

// Manifest це payload операції genesis (OP-3).
type Manifest struct {
	Owner    PublicKey
	R        uint64 // потрібна кількість копій
	W        uint64 // скільки квитанцій треба для «збережено»
	MaxBytes uint64 // квота простору, 0 без ліміту; її перевіряє хост (HOST-6)
	Rules    *ID    // необов'язковий хеш модуля правил
	Private  bool
	Open     bool // писати дані може будь-хто (ACL-4)
	Nonce    [32]byte
}

// Role це рівень доступу ключа в просторі.
type Role string

const (
	RoleNone   Role = ""
	RoleGuest  Role = "guest" // ключ запрошення (ACL-9)
	RoleReader Role = "reader"
	RoleWriter Role = "writer"
	RoleAdmin  Role = "admin"
	RoleOwner  Role = "owner"
)

// rank упорядковує ролі за правами, щоб видача не могла понизити роль (ACL-2).
func (r Role) rank() int {
	return slices.Index([]Role{RoleNone, RoleGuest, RoleReader, RoleWriter, RoleAdmin, RoleOwner}, r)
}

// ACLChange це payload acl-операції. Вона видає ключу Key роль Role або, якщо
// задано Revoke, забирає в нього будь-яку роль.
type ACLChange struct {
	Key    PublicKey
	Revoke bool
	Role   Role // порожня, якщо задано Revoke
}

// Encode повертає детерміноване кодування m.
func (m Manifest) Encode() []byte {
	fields := uint64(7)
	if m.Rules != nil {
		fields++
	}
	b := cbor.AppendHead(nil, cbor.MajorMap, fields)
	b = cbor.AppendHead(cbor.AppendText(b, "r"), cbor.MajorUint, m.R)
	b = cbor.AppendHead(cbor.AppendText(b, "w"), cbor.MajorUint, m.W)
	b = cbor.AppendBool(cbor.AppendText(b, "open"), m.Open)
	b = cbor.AppendBytes(cbor.AppendText(b, "nonce"), m.Nonce[:])
	b = cbor.AppendBytes(cbor.AppendText(b, "owner"), m.Owner[:])
	if m.Rules != nil {
		b = cbor.AppendBytes(cbor.AppendText(b, "rules"), m.Rules[:])
	}
	b = cbor.AppendBool(cbor.AppendText(b, "private"), m.Private)
	return cbor.AppendHead(cbor.AppendText(b, "max_bytes"), cbor.MajorUint, m.MaxBytes)
}

func decodeManifest(raw []byte) (*Manifest, error) {
	var m Manifest
	r := cbor.NewReader(raw)
	fields := r.Head(cbor.MajorMap)
	if r.Err() == nil && fields != 7 && fields != 8 {
		r.Malformed("%d fields", fields)
	}
	r.Key("r")
	m.R = r.Head(cbor.MajorUint)
	r.Key("w")
	m.W = r.Head(cbor.MajorUint)
	r.Key("open")
	m.Open = r.Bool()
	r.Key("nonce")
	r.Fixed(m.Nonce[:])
	r.Key("owner")
	r.Fixed(m.Owner[:])
	if fields == 8 {
		m.Rules = new(ID)
		r.Key("rules")
		r.Fixed(m.Rules[:])
	}
	r.Key("private")
	m.Private = r.Bool()
	r.Key("max_bytes")
	m.MaxBytes = r.Head(cbor.MajorUint)
	if err := r.Done(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBadManifest, err)
	}
	if m.W < 1 || m.W > m.R || m.R > MaxPool {
		return nil, fmt.Errorf("%w: need 1 <= W <= R <= %d, got W=%d R=%d", ErrBadManifest, MaxPool, m.W, m.R)
	}
	return &m, nil
}

const (
	actionGrant  = "grant"
	actionRevoke = "revoke"
)

// Encode повертає детерміноване кодування c.
func (c ACLChange) Encode() []byte {
	if c.Revoke {
		b := cbor.AppendHead(nil, cbor.MajorMap, 2)
		b = cbor.AppendBytes(cbor.AppendText(b, "key"), c.Key[:])
		return cbor.AppendText(cbor.AppendText(b, "action"), actionRevoke)
	}
	b := cbor.AppendHead(nil, cbor.MajorMap, 3)
	b = cbor.AppendBytes(cbor.AppendText(b, "key"), c.Key[:])
	b = cbor.AppendText(cbor.AppendText(b, "role"), string(c.Role))
	return cbor.AppendText(cbor.AppendText(b, "action"), actionGrant)
}

func decodeACLChange(raw []byte) (*ACLChange, error) {
	var c ACLChange
	r := cbor.NewReader(raw)
	fields := r.Head(cbor.MajorMap)
	action := actionGrant
	switch {
	case fields == 2:
		c.Revoke, action = true, actionRevoke
	case r.Err() == nil && fields != 3:
		r.Malformed("%d fields", fields)
	}
	r.Key("key")
	r.Fixed(c.Key[:])
	if !c.Revoke {
		r.Key("role")
		c.Role = Role(r.Text())
	}
	r.Key("action")
	if got := r.Text(); r.Err() == nil && got != action {
		r.Malformed("action %q, want %q", got, action)
	}
	if err := r.Done(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBadACL, err)
	}
	// Власника задає маніфест, видати цю роль не можна (ACL-1).
	if !c.Revoke && c.Role != RoleGuest && c.Role != RoleReader && c.Role != RoleWriter && c.Role != RoleAdmin {
		return nil, fmt.Errorf("%w: cannot grant role %q", ErrBadACL, c.Role)
	}
	return &c, nil
}
