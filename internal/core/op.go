// Package core holds the pure logic of Holdfast: operations, the operation
// graph, canonical order and access rights. It has no network, disk, clock or
// randomness; callers pass in everything that varies.
package core

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
)

const (
	// Version is the operation format version.
	Version = 1
	// MaxPayload is the largest payload in bytes (OP-1).
	MaxPayload = 256 << 10
	// MaxParents is the largest number of parents (OP-1).
	MaxParents = 16

	// maxOpSize bounds the full encoding. The fields other than the payload
	// always fit in 1 KiB.
	maxOpSize = MaxPayload + 1<<10
)

// ID is a SHA-256 identifier of an operation. A space is identified by the ID
// of its genesis operation.
type ID [sha256.Size]byte

func (id ID) String() string { return hex.EncodeToString(id[:]) }

// Compare orders IDs bytewise.
func (id ID) Compare(other ID) int { return slices.Compare(id[:], other[:]) }

// PublicKey is an Ed25519 public key.
type PublicKey [ed25519.PublicKeySize]byte

func (k PublicKey) String() string { return hex.EncodeToString(k[:]) }

// PublicKeyOf returns the public half of key.
func PublicKeyOf(key ed25519.PrivateKey) PublicKey {
	return PublicKey(key.Public().(ed25519.PublicKey))
}

// Kind is the type of an operation.
type Kind string

const (
	KindGenesis Kind = "genesis"
	KindData    Kind = "data"
	KindACL     Kind = "acl"
	KindHosts   Kind = "hosts"
	KindRules   Kind = "rules"
)

// Body is the part of an operation that its author chooses.
type Body struct {
	Space   ID
	Parents []ID // strictly ascending
	Kind    Kind
	Payload []byte
}

// Op is a signed, immutable operation. An Op can only be obtained from Sign or
// Decode, so holding one means its format and signature have been checked.
// Whether its author had the right to create it is decided by Graph.
type Op struct {
	body   Body
	author PublicKey
	sig    [ed25519.SignatureSize]byte

	raw []byte
	id  ID

	manifest *Manifest  // set when kind is genesis
	acl      *ACLChange // set when kind is acl
}

func (o *Op) ID() ID            { return o.id }
func (o *Op) Space() ID         { return o.body.Space }
func (o *Op) Author() PublicKey { return o.author }
func (o *Op) Kind() Kind        { return o.body.Kind }

// Parents returns a copy of the parent IDs.
func (o *Op) Parents() []ID { return slices.Clone(o.body.Parents) }

// Payload returns a copy of the payload.
func (o *Op) Payload() []byte { return slices.Clone(o.body.Payload) }

// Encode returns a copy of the deterministic encoding, signature included.
func (o *Op) Encode() []byte { return slices.Clone(o.raw) }

// Sign builds an operation and signs it with key.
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

// Decode parses an operation and checks its format and signature. It accepts
// only the deterministic encoding.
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
	if !ed25519.Verify(o.author[:], signedMessage(domainOp, encodeBody(o)), o.sig[:]) {
		return nil, ErrBadSignature
	}
	o.seal(raw)
	return o, nil
}

// seal stores the final encoding and the ID derived from it.
func (o *Op) seal(raw []byte) {
	o.raw = raw
	o.id = sha256.Sum256(raw)
}

// check verifies everything that can be judged from the operation alone,
// except the signature, and parses the payloads core understands.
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
	case KindData, KindHosts, KindRules:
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
	// Otherwise anyone could create a space in someone else's name.
	if m.Owner != o.author {
		return fmt.Errorf("%w: not signed by the owner", ErrBadManifest)
	}
	o.manifest = m
	return nil
}
