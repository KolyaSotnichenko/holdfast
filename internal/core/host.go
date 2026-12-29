package core

import (
	"crypto/ed25519"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"

	"github.com/KolyaSotnichenko/holdfast/internal/cbor"
)

const (
	domainGrant   = "holdfast/host-grant/v1"
	domainLeave   = "holdfast/host-leave/v1"
	domainReceipt = "holdfast/receipt/v1"
)

var (
	// ErrBadGrant: HostGrant порушує HOST-2.
	ErrBadGrant = errors.New("core: bad host grant")
	// ErrBadHosts: payload операції hosts порушує HOST-3a.
	ErrBadHosts = errors.New("core: bad hosts payload")
)

// IDOf повертає ID, який мала б операція з таким кодуванням.
func IDOf(raw []byte) ID { return sha256.Sum256(raw) }

// GrantTerms це умови, на яких хост погоджується зберігати дані (HOST-2).
type GrantTerms struct {
	Space   ID        // простір, або нуль, якщо задано Owner
	Owner   PublicKey // усі простори власника, або нуль, якщо задано Space
	Quota   uint64    // байти
	Expires uint64    // секунди Unix, 0 означає «безстроково»
	Nonce   [16]byte
}

// Grant це підписана хостом згода.
type Grant struct {
	GrantTerms
	host PublicKey
	sig  [ed25519.SignatureSize]byte
	raw  []byte
}

// Host повертає ключ хоста, який дав згоду.
func (g *Grant) Host() PublicKey { return g.host }

// ID повертає хеш згоди. На нього посилається HostLeave.
func (g *Grant) ID() ID { return IDOf(g.raw) }

// Encode повертає копію кодування разом із підписом.
func (g *Grant) Encode() []byte { return slices.Clone(g.raw) }

// Covers каже, чи стосується згода цього простору цього власника.
func (g *Grant) Covers(space ID, owner PublicKey) bool {
	if g.Space != (ID{}) {
		return g.Space == space
	}
	return g.Owner == owner
}

func (g *Grant) encode(withSig bool) []byte {
	b := appendSignedHead(nil, 7, g.sig[:], withSig)
	b = cbor.AppendBytes(cbor.AppendText(b, "host"), g.host[:])
	b = cbor.AppendBytes(cbor.AppendText(b, "nonce"), g.Nonce[:])
	b = cbor.AppendBytes(cbor.AppendText(b, "owner"), g.Owner[:])
	b = cbor.AppendHead(cbor.AppendText(b, "quota"), cbor.MajorUint, g.Quota)
	b = cbor.AppendBytes(cbor.AppendText(b, "space"), g.Space[:])
	return cbor.AppendHead(cbor.AppendText(b, "expires"), cbor.MajorUint, g.Expires)
}

func (g *Grant) check() error {
	if (g.Space == ID{}) == (g.Owner == PublicKey{}) {
		return fmt.Errorf("%w: need exactly one of space and owner", ErrBadGrant)
	}
	return nil
}

// SignGrant підписує згоду ключем хоста.
func SignGrant(host ed25519.PrivateKey, terms GrantTerms) (*Grant, error) {
	g := &Grant{GrantTerms: terms, host: PublicKeyOf(host)}
	if err := g.check(); err != nil {
		return nil, err
	}
	g.sig = sign(host, domainGrant, g.encode(false))
	g.raw = g.encode(true)
	return g, nil
}

// DecodeGrant розбирає згоду й перевіряє її підпис.
func DecodeGrant(raw []byte) (*Grant, error) {
	g := &Grant{raw: slices.Clone(raw)}
	r := readSignedHead(raw, 7, g.sig[:])
	r.Key("host")
	r.Fixed(g.host[:])
	r.Key("nonce")
	r.Fixed(g.Nonce[:])
	r.Key("owner")
	r.Fixed(g.Owner[:])
	r.Key("quota")
	g.Quota = r.Head(cbor.MajorUint)
	r.Key("space")
	r.Fixed(g.Space[:])
	r.Key("expires")
	g.Expires = r.Head(cbor.MajorUint)
	if err := r.Done(); err != nil {
		return nil, err
	}
	if err := g.check(); err != nil {
		return nil, err
	}
	return g, checkSig(g.host, domainGrant, g.encode(false), g.sig)
}

// Leave це відмова хоста від згоди (HOST-4).
type Leave struct {
	host  PublicKey
	grant ID
	sig   [ed25519.SignatureSize]byte
	raw   []byte
}

func (l *Leave) Host() PublicKey { return l.host }

// Grant повертає ID згоди, яку скасовано.
func (l *Leave) Grant() ID { return l.grant }

// Encode повертає копію кодування разом із підписом.
func (l *Leave) Encode() []byte { return slices.Clone(l.raw) }

func (l *Leave) encode(withSig bool) []byte {
	b := appendSignedHead(nil, 3, l.sig[:], withSig)
	b = cbor.AppendBytes(cbor.AppendText(b, "host"), l.host[:])
	return cbor.AppendBytes(cbor.AppendText(b, "grant"), l.grant[:])
}

// SignLeave підписує відмову від згоди grant.
func SignLeave(host ed25519.PrivateKey, grant ID) *Leave {
	l := &Leave{host: PublicKeyOf(host), grant: grant}
	l.sig = sign(host, domainLeave, l.encode(false))
	l.raw = l.encode(true)
	return l
}

// DecodeLeave розбирає відмову й перевіряє її підпис.
func DecodeLeave(raw []byte) (*Leave, error) {
	l := &Leave{raw: slices.Clone(raw)}
	r := readSignedHead(raw, 3, l.sig[:])
	r.Key("host")
	r.Fixed(l.host[:])
	r.Key("grant")
	r.Fixed(l.grant[:])
	if err := r.Done(); err != nil {
		return nil, err
	}
	return l, checkSig(l.host, domainLeave, l.encode(false), l.sig)
}

// Receipt це підпис хоста про те, що операція пережила fsync (REP-4).
type Receipt struct {
	Space ID
	Op    ID
	host  PublicKey
	sig   [ed25519.SignatureSize]byte
}

func (r *Receipt) Host() PublicKey { return r.host }

func (r *Receipt) encode(withSig bool) []byte {
	b := cbor.AppendHead(nil, cbor.MajorMap, fieldCount(4, withSig))
	b = cbor.AppendHead(cbor.AppendText(b, "v"), cbor.MajorUint, Version)
	b = cbor.AppendBytes(cbor.AppendText(b, "op"), r.Op[:])
	if withSig {
		b = cbor.AppendBytes(cbor.AppendText(b, "sig"), r.sig[:])
	}
	b = cbor.AppendBytes(cbor.AppendText(b, "host"), r.host[:])
	return cbor.AppendBytes(cbor.AppendText(b, "space"), r.Space[:])
}

// Encode повертає кодування разом із підписом.
func (r *Receipt) Encode() []byte { return r.encode(true) }

// SignReceipt підписує квитанцію. Викликати можна лише після fsync.
func SignReceipt(host ed25519.PrivateKey, space, op ID) *Receipt {
	r := &Receipt{Space: space, Op: op, host: PublicKeyOf(host)}
	r.sig = sign(host, domainReceipt, r.encode(false))
	return r
}

// DecodeReceipt розбирає квитанцію й перевіряє її підпис.
func DecodeReceipt(raw []byte) (*Receipt, error) {
	var rec Receipt
	r := cbor.NewReader(raw)
	readFieldCount(r, 5)
	readVersion(r)
	r.Key("op")
	r.Fixed(rec.Op[:])
	r.Key("sig")
	r.Fixed(rec.sig[:])
	r.Key("host")
	r.Fixed(rec.host[:])
	r.Key("space")
	r.Fixed(rec.Space[:])
	if err := r.Done(); err != nil {
		return nil, err
	}
	return &rec, checkSig(rec.host, domainReceipt, rec.encode(false), rec.sig)
}

func sign(key ed25519.PrivateKey, domain string, body []byte) [ed25519.SignatureSize]byte {
	return [ed25519.SignatureSize]byte(ed25519.Sign(key, signedMessage(domain, body)))
}

// checkSig перевіряє підпис запису за ID-5.
func checkSig(key PublicKey, domain string, body []byte, sig [ed25519.SignatureSize]byte) error {
	if !verify(key, signedMessage(domain, body), sig[:]) {
		return ErrBadSignature
	}
	return nil
}

func fieldCount(fields uint64, withSig bool) uint64 {
	if withSig {
		return fields + 1
	}
	return fields
}

// appendSignedHead починає мапу з полів v і sig. У fields підпис не враховано.
func appendSignedHead(b []byte, fields uint64, sig []byte, withSig bool) []byte {
	b = cbor.AppendHead(b, cbor.MajorMap, fieldCount(fields, withSig))
	b = cbor.AppendHead(cbor.AppendText(b, "v"), cbor.MajorUint, Version)
	if withSig {
		b = cbor.AppendBytes(cbor.AppendText(b, "sig"), sig)
	}
	return b
}

func readSignedHead(raw []byte, fields uint64, sig []byte) *cbor.Reader {
	r := cbor.NewReader(raw)
	readFieldCount(r, fields+1)
	readVersion(r)
	r.Key("sig")
	r.Fixed(sig)
	return r
}

func readFieldCount(r *cbor.Reader, want uint64) {
	if n := r.Head(cbor.MajorMap); r.Err() == nil && n != want {
		r.Malformed("%d fields", n)
	}
}

func readVersion(r *cbor.Reader) {
	r.Key("v")
	if v := r.Head(cbor.MajorUint); r.Err() == nil && v != Version {
		r.Fail(ErrVersion)
	}
}

// EncodeHosts створює payload операції hosts (HOST-3a). Згоди можна передати в
// будь-якому порядку.
func EncodeHosts(grants []*Grant) []byte {
	sorted := slices.Clone(grants)
	slices.SortFunc(sorted, func(a, b *Grant) int { return slices.Compare(a.host[:], b.host[:]) })
	b := cbor.AppendText(cbor.AppendHead(nil, cbor.MajorMap, 1), "hosts")
	b = cbor.AppendHead(b, cbor.MajorArray, uint64(len(sorted)))
	for _, g := range sorted {
		b = cbor.AppendBytes(b, g.raw)
	}
	return b
}

// decodeHosts перевіряє payload операції hosts простору space, підписаної owner.
// Термін дії не перевіряється: він залежить від годинника (HOST-2a).
func decodeHosts(raw []byte, space ID, owner PublicKey) ([]*Grant, error) {
	r := cbor.NewReader(raw)
	readFieldCount(r, 1)
	r.Key("hosts")
	n := r.Head(cbor.MajorArray)
	if r.Err() == nil && (n < 1 || n > MaxPool) {
		return nil, fmt.Errorf("%w: %d hosts", ErrBadHosts, n)
	}
	var grants []*Grant
	for i := uint64(0); i < n && r.Err() == nil; i++ {
		encoded := r.Bytes()
		if r.Err() != nil {
			break
		}
		g, err := DecodeGrant(encoded)
		if err != nil {
			return nil, fmt.Errorf("%w: %w", ErrBadHosts, err)
		}
		if !g.Covers(space, owner) {
			return nil, fmt.Errorf("%w: grant for something else", ErrBadHosts)
		}
		if i > 0 && slices.Compare(grants[i-1].host[:], g.host[:]) >= 0 {
			return nil, fmt.Errorf("%w: hosts not strictly ascending", ErrBadHosts)
		}
		grants = append(grants, g)
	}
	if err := r.Done(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrBadHosts, err)
	}
	return grants, nil
}
