package core

import (
	"fmt"
	"slices"
)

// MaxPool це найбільша кількість хостів у пулі простору (HOST-3).
const MaxPool = 16

// Manifest це payload операції genesis (OP-3).
type Manifest struct {
	Owner    PublicKey
	R        uint64 // потрібна кількість копій
	W        uint64 // скільки квитанцій треба для «збережено»
	MaxBytes uint64 // ліміт розміру; core його лише зберігає, але не перевіряє
	Rules    *ID    // необов'язковий хеш модуля правил
	Private  bool
	Open     bool // писати дані може будь-хто (ACL-4)
	Nonce    [32]byte
}

// Role це рівень доступу ключа в просторі.
type Role string

const (
	RoleNone   Role = ""
	RoleReader Role = "reader"
	RoleWriter Role = "writer"
	RoleAdmin  Role = "admin"
	RoleOwner  Role = "owner"
)

// rank упорядковує ролі за правами, щоб видача не могла понизити роль (ACL-2).
func (r Role) rank() int {
	return slices.Index([]Role{RoleNone, RoleReader, RoleWriter, RoleAdmin, RoleOwner}, r)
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
	b := appendHead(nil, majorMap, fields)
	b = appendHead(appendText(b, "r"), majorUint, m.R)
	b = appendHead(appendText(b, "w"), majorUint, m.W)
	b = appendBool(appendText(b, "open"), m.Open)
	b = appendBytes(appendText(b, "nonce"), m.Nonce[:])
	b = appendBytes(appendText(b, "owner"), m.Owner[:])
	if m.Rules != nil {
		b = appendBytes(appendText(b, "rules"), m.Rules[:])
	}
	b = appendBool(appendText(b, "private"), m.Private)
	return appendHead(appendText(b, "max_bytes"), majorUint, m.MaxBytes)
}

func decodeManifest(raw []byte) (*Manifest, error) {
	var m Manifest
	r := reader{data: raw}
	fields := r.head(majorMap)
	if r.err == nil && fields != 7 && fields != 8 {
		r.malformed("%d fields", fields)
	}
	r.key("r")
	m.R = r.head(majorUint)
	r.key("w")
	m.W = r.head(majorUint)
	r.key("open")
	m.Open = r.bool()
	r.key("nonce")
	r.fixed(m.Nonce[:])
	r.key("owner")
	r.fixed(m.Owner[:])
	if fields == 8 {
		m.Rules = new(ID)
		r.key("rules")
		r.fixed(m.Rules[:])
	}
	r.key("private")
	m.Private = r.bool()
	r.key("max_bytes")
	m.MaxBytes = r.head(majorUint)
	if err := r.done(); err != nil {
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
		b := appendHead(nil, majorMap, 2)
		b = appendBytes(appendText(b, "key"), c.Key[:])
		return appendText(appendText(b, "action"), actionRevoke)
	}
	b := appendHead(nil, majorMap, 3)
	b = appendBytes(appendText(b, "key"), c.Key[:])
	b = appendText(appendText(b, "role"), string(c.Role))
	return appendText(appendText(b, "action"), actionGrant)
}

func decodeACLChange(raw []byte) (*ACLChange, error) {
	var c ACLChange
	r := reader{data: raw}
	fields := r.head(majorMap)
	action := actionGrant
	switch {
	case fields == 2:
		c.Revoke, action = true, actionRevoke
	case r.err == nil && fields != 3:
		r.malformed("%d fields", fields)
	}
	r.key("key")
	r.fixed(c.Key[:])
	if !c.Revoke {
		r.key("role")
		c.Role = Role(r.text())
	}
	r.key("action")
	if got := r.text(); r.err == nil && got != action {
		r.malformed("action %q, want %q", got, action)
	}
	if err := r.done(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBadACL, err)
	}
	// Власника задає маніфест, видати цю роль не можна (ACL-1).
	if !c.Revoke && c.Role != RoleReader && c.Role != RoleWriter && c.Role != RoleAdmin {
		return nil, fmt.Errorf("%w: cannot grant role %q", ErrBadACL, c.Role)
	}
	return &c, nil
}
