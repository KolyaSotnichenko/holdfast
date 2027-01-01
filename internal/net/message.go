package net

import (
	"fmt"

	"github.com/KolyaSotnichenko/holdfast/internal/cbor"
	"github.com/KolyaSotnichenko/holdfast/internal/core"
)

// Ліміти списків у повідомленнях.
const (
	MaxHeads     = 16384 // SYNC-1
	MaxChallenge = 1024
	maxOps       = 1 << 16
	maxLeaves    = 1024
)

// Message це одне з повідомлень нижче.
type Message interface {
	Protocol() Protocol
	// Name це коротка назва для вимірювань.
	Name() string
	tag() uint64
	code(c *codec)
}

// Ping це heartbeat від хоста, який тримає спільний із нами простір, або від
// клієнта (REP-2a).
type Ping struct{ State HostState }

// Pong це відповідь на Ping.
type Pong struct{ State HostState }

// HostState це те, що хост каже про себе в кожному heartbeat.
type HostState struct {
	Leaves [][]byte  // підписані HostLeave (HOST-4)
	Full   []core.ID // простори, для яких вичерпано квоту зі згоди (HOST-6a)
}

// Heads це голови відправника. Порожній список означає, що простору в нього немає.
type Heads struct {
	Space  core.ID
	Heads  []core.ID
	Invite bool // відправник вважає адресата активним хостом (REP-3a)
	Reply  bool // це відповідь, на неї не відповідають
}

// Access доводить хосту, що ключ Key дозволив відправникові читати приватний простір
// (PRIV-5a).
type Access struct {
	Space core.ID
	Key   core.PublicKey
	Sig   [64]byte
}

// Pull просить операції, які не є предками Have (SYNC-1).
type Pull struct {
	Space core.ID
	Seq   uint64
	Have  []core.ID
}

// Ops несе операції, батьки перед дітьми. Seq дорівнює Pull.Seq або нулю, якщо
// операції надіслано без запиту.
type Ops struct {
	Space    core.ID
	Seq      uint64
	Receipts bool // відправник чекає на квитанції
	Ops      [][]byte
}

// Receipt несе підписану квитанцію.
type Receipt struct{ Raw []byte }

// Code пояснює відмову зберегти операцію.
type Code string

const (
	CodeNoConsent Code = "NO_CONSENT" // HOST-1, HOST-5
	CodeNotHeld   Code = "NOT_HELD"   // REP-6b
	CodeQuota     Code = "QUOTA"      // HOST-6
	CodeInvalid   Code = "INVALID"    // SYNC-2
	CodeNoAccess  Code = "NO_ACCESS"  // PRIV-5
)

// Refuse каже, що операцію не збережено. Нульовий Op означає весь простір.
type Refuse struct {
	Space core.ID
	Op    core.ID
	Code  Code
}

// Challenge просить довести, що операції є на диску (REP-8). Hold додатково просить
// пообіцяти не видаляти простір (REP-5a).
type Challenge struct {
	Space core.ID
	Nonce [32]byte
	IDs   []core.ID
	Hold  bool
}

// Proof відповідає на Challenge: SHA-256(nonce || операція) у порядку IDs, нуль для
// відсутніх операцій.
type Proof struct {
	Space   core.ID
	Nonce   [32]byte
	Digests []core.ID
	Promise bool
}

// Ask просить місце для просторів власника Owner (HOST-7a).
type Ask struct{ Owner core.PublicKey }

// Offer відповідає на Ask підписаною згодою. Порожній Grant означає відмову.
type Offer struct{ Grant []byte }

// AskVia просить посередника передати прохання хосту Host, а від посередника це саме
// прохання (HOST-7f).
type AskVia struct {
	Host  NodeID
	Owner core.PublicKey
}

// OfferVia несе згоду хоста Host тим самим шляхом назад. Відмов не буває.
type OfferVia struct {
	Host  NodeID
	Owner core.PublicKey
	Grant []byte
}

func (*Ping) Protocol() Protocol      { return ProtoHost }
func (*Pong) Protocol() Protocol      { return ProtoHost }
func (*Heads) Protocol() Protocol     { return ProtoSync }
func (*Pull) Protocol() Protocol      { return ProtoSync }
func (m *Ops) Protocol() Protocol     { return ProtoSync }
func (*Receipt) Protocol() Protocol   { return ProtoStore }
func (*Refuse) Protocol() Protocol    { return ProtoStore }
func (*Challenge) Protocol() Protocol { return ProtoAudit }
func (*Proof) Protocol() Protocol     { return ProtoAudit }
func (*Ask) Protocol() Protocol       { return ProtoConsent }
func (*Offer) Protocol() Protocol     { return ProtoConsent }
func (*AskVia) Protocol() Protocol    { return ProtoConsent }
func (*OfferVia) Protocol() Protocol  { return ProtoConsent }
func (*Access) Protocol() Protocol    { return ProtoSync } // той самий потік, що й Heads: прийде раніше за них

func (*Ping) Name() string      { return "ping" }
func (*Pong) Name() string      { return "pong" }
func (*Heads) Name() string     { return "heads" }
func (*Pull) Name() string      { return "pull" }
func (*Receipt) Name() string   { return "receipt" }
func (*Refuse) Name() string    { return "refuse" }
func (*Challenge) Name() string { return "challenge" }
func (*Proof) Name() string     { return "proof" }
func (*Ask) Name() string       { return "ask" }
func (*Offer) Name() string     { return "offer" }
func (*AskVia) Name() string    { return "ask via" }
func (*OfferVia) Name() string  { return "offer via" }
func (*Access) Name() string    { return "access" }

func (m *Ops) Name() string {
	switch {
	case m.Seq != 0:
		return "page"
	case m.Receipts:
		return "write"
	default:
		return "forward"
	}
}

func (*Ping) tag() uint64      { return 1 }
func (*Pong) tag() uint64      { return 2 }
func (*Heads) tag() uint64     { return 3 }
func (*Pull) tag() uint64      { return 4 }
func (*Ops) tag() uint64       { return 5 }
func (*Receipt) tag() uint64   { return 6 }
func (*Refuse) tag() uint64    { return 7 }
func (*Challenge) tag() uint64 { return 8 }
func (*Proof) tag() uint64     { return 9 }
func (*Ask) tag() uint64       { return 10 }
func (*Offer) tag() uint64     { return 11 }
func (*Access) tag() uint64    { return 12 }
func (*AskVia) tag() uint64    { return 13 }
func (*OfferVia) tag() uint64  { return 14 }

func (m *Ping) code(c *codec) { m.State.code(c) }
func (m *Pong) code(c *codec) { m.State.code(c) }

func (s *HostState) code(c *codec) {
	c.blobs(&s.Leaves, maxLeaves)
	c.ids(&s.Full, maxLeaves)
}

func (m *Heads) code(c *codec) {
	c.fixed(m.Space[:])
	c.ids(&m.Heads, MaxHeads)
	c.bool(&m.Invite)
	c.bool(&m.Reply)
}

func (m *Pull) code(c *codec) {
	c.fixed(m.Space[:])
	c.uint(&m.Seq)
	c.ids(&m.Have, MaxHeads)
}

func (m *Ops) code(c *codec) {
	c.fixed(m.Space[:])
	c.uint(&m.Seq)
	c.bool(&m.Receipts)
	c.blobs(&m.Ops, maxOps)
}

func (m *Receipt) code(c *codec) { c.blob(&m.Raw) }

func (m *Refuse) code(c *codec) {
	c.fixed(m.Space[:])
	c.fixed(m.Op[:])
	c.text((*string)(&m.Code))
}

func (m *Challenge) code(c *codec) {
	c.fixed(m.Space[:])
	c.fixed(m.Nonce[:])
	c.ids(&m.IDs, MaxChallenge)
	c.bool(&m.Hold)
}

func (m *Proof) code(c *codec) {
	c.fixed(m.Space[:])
	c.fixed(m.Nonce[:])
	c.ids(&m.Digests, MaxChallenge)
	c.bool(&m.Promise)
}

func (m *Access) code(c *codec) {
	c.fixed(m.Space[:])
	c.fixed(m.Key[:])
	c.fixed(m.Sig[:])
}

func (m *Ask) code(c *codec)   { c.fixed(m.Owner[:]) }
func (m *Offer) code(c *codec) { c.blob(&m.Grant) }

func (m *AskVia) code(c *codec) {
	c.fixed(m.Host[:])
	c.fixed(m.Owner[:])
}

func (m *OfferVia) code(c *codec) {
	c.fixed(m.Host[:])
	c.fixed(m.Owner[:])
	c.blob(&m.Grant)
}

// Encode кодує повідомлення: тип, а за ним поля в сталому порядку.
func Encode(m Message) []byte {
	c := codec{out: cbor.AppendHead(nil, cbor.MajorUint, m.tag())}
	m.code(&c)
	return c.out
}

// Decode розбирає повідомлення. Байти всередині можуть вказувати на raw.
func Decode(raw []byte) (Message, error) {
	r := cbor.NewReader(raw)
	var m Message
	switch tag := r.Head(cbor.MajorUint); tag {
	case 1:
		m = new(Ping)
	case 2:
		m = new(Pong)
	case 3:
		m = new(Heads)
	case 4:
		m = new(Pull)
	case 5:
		m = new(Ops)
	case 6:
		m = new(Receipt)
	case 7:
		m = new(Refuse)
	case 8:
		m = new(Challenge)
	case 9:
		m = new(Proof)
	case 10:
		m = new(Ask)
	case 11:
		m = new(Offer)
	case 12:
		m = new(Access)
	case 13:
		m = new(AskVia)
	case 14:
		m = new(OfferVia)
	default:
		return nil, fmt.Errorf("%w: type %d", ErrMessage, tag)
	}
	m.code(&codec{in: r})
	if err := r.Done(); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrMessage, err)
	}
	return m, nil
}

// ProtocolOf каже, якому протоколу належить закодоване повідомлення, не розбираючи
// його далі. Для невідомого типу повертає порожній рядок.
func ProtocolOf(raw []byte) Protocol {
	r := cbor.NewReader(raw)
	switch tag := r.Head(cbor.MajorUint); {
	case r.Err() != nil:
		return ""
	case tag == 1 || tag == 2:
		return ProtoHost
	case tag >= 3 && tag <= 5 || tag == 12:
		return ProtoSync
	case tag == 6 || tag == 7:
		return ProtoStore
	case tag == 8 || tag == 9:
		return ProtoAudit
	case tag == 10 || tag == 11 || tag == 13 || tag == 14:
		return ProtoConsent
	}
	return ""
}

// codec описує поля один раз для обох напрямків: пише в out або, якщо задано in,
// читає з нього.
type codec struct {
	in  *cbor.Reader
	out []byte
}

func (c *codec) uint(v *uint64) {
	if c.in != nil {
		*v = c.in.Head(cbor.MajorUint)
		return
	}
	c.out = cbor.AppendHead(c.out, cbor.MajorUint, *v)
}

func (c *codec) bool(v *bool) {
	if c.in != nil {
		*v = c.in.Bool()
		return
	}
	c.out = cbor.AppendBool(c.out, *v)
}

func (c *codec) text(v *string) {
	if c.in != nil {
		*v = c.in.Text()
		return
	}
	c.out = cbor.AppendText(c.out, *v)
}

func (c *codec) fixed(v []byte) {
	if c.in != nil {
		c.in.Fixed(v)
		return
	}
	c.out = cbor.AppendBytes(c.out, v)
}

func (c *codec) blob(v *[]byte) {
	if c.in != nil {
		*v = c.in.Bytes()
		return
	}
	c.out = cbor.AppendBytes(c.out, *v)
}

// count кодує довжину списку й перевіряє ліміт під час читання.
func (c *codec) count(have, limit int) int {
	if c.in == nil {
		c.out = cbor.AppendHead(c.out, cbor.MajorArray, uint64(have))
		return have
	}
	n := c.in.Head(cbor.MajorArray)
	if n > uint64(limit) {
		c.in.Malformed("list of %d, limit %d", n, limit)
		return 0
	}
	return int(n)
}

func (c *codec) ids(v *[]core.ID, limit int) {
	n := c.count(len(*v), limit)
	for i := 0; i < n && (c.in == nil || c.in.Err() == nil); i++ {
		if c.in != nil {
			*v = append(*v, core.ID{})
		}
		c.fixed((*v)[i][:])
	}
}

func (c *codec) blobs(v *[][]byte, limit int) {
	n := c.count(len(*v), limit)
	for i := 0; i < n && (c.in == nil || c.in.Err() == nil); i++ {
		if c.in != nil {
			*v = append(*v, nil)
		}
		c.blob(&(*v)[i])
	}
}
