package vault

import (
	"bytes"
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha512"
	"encoding/hex"
	"errors"
	"testing"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
)

func testKey(n byte) ed25519.PrivateKey { return ed25519.NewKeyFromSeed(bytes.Repeat([]byte{n}, 32)) }

// PRIV-2: ключ X25519, виведений із відкритого ключа Ed25519, відповідає виведеному з
// секретного.
func TestAgreementKeysMatch(t *testing.T) {
	for range 200 {
		pub, key, err := ed25519.GenerateKey(rand.Reader)
		if err != nil {
			t.Fatal(err)
		}
		h := sha512.Sum512(key.Seed())
		want, err := ecdh.X25519().NewPrivateKey(h[:32])
		if err != nil {
			t.Fatal(err)
		}
		got, err := montgomery(core.PublicKey(pub))
		if err != nil || !got.Equal(want.PublicKey()) {
			t.Fatalf("%x: the halves do not match: %v", key.Seed(), err)
		}
	}
	// Пара з тестів libsodium (ed25519_convert).
	seed, _ := hex.DecodeString("421151a459faeade3d247115f94aedae42318124095afabe4d1451a559faedee")
	got, err := montgomery(core.PublicKeyOf(ed25519.NewKeyFromSeed(seed)))
	if err != nil || hex.EncodeToString(got.Bytes()) != "f1814f0e8ff1043d8a44d25babff3cedcae6c22c3edaa48f857ae70de2baae50" {
		t.Errorf("libsodium vector: %x, %v", got.Bytes(), err)
	}
}

// space це граф, до якого вміст додають напряму.
type space struct {
	t *testing.T
	g *core.Graph
}

func newSpace(t *testing.T) *space {
	owner := testKey(1)
	genesis, err := core.Sign(owner, core.Body{Kind: core.KindGenesis,
		Payload: core.Manifest{Owner: core.PublicKeyOf(owner), R: 1, W: 1, Private: true}.Encode()})
	if err != nil {
		t.Fatal(err)
	}
	g, err := core.NewGraph(genesis, core.Limits{}, nil)
	if err != nil {
		t.Fatal(err)
	}
	return &space{t, g}
}

func (s *space) add(by ed25519.PrivateKey, kind core.Kind, payload []byte) *core.Op {
	s.t.Helper()
	op, err := core.Sign(by, core.Body{Space: s.g.Space(), Parents: s.g.Heads(), Kind: kind, Payload: payload})
	if err != nil {
		s.t.Fatal(err)
	}
	if _, err := s.g.Add(op); err != nil {
		s.t.Fatal(err)
	}
	return op
}

func (s *space) vault(user ed25519.PrivateKey) *Vault {
	s.t.Helper()
	v, err := New(user, s.g, rand.Reader)
	if err != nil {
		s.t.Fatal(err)
	}
	return v
}

func (s *space) role(key core.PublicKey, role core.Role) {
	s.add(testKey(1), core.KindACL, core.ACLChange{Key: key, Role: role, Revoke: role == ""}.Encode())
}

// share виконує весь план і повертає кількість операцій.
func (s *space) share(by ed25519.PrivateKey) (n int) {
	s.t.Helper()
	for v := s.vault(by); ; n++ {
		p, err := v.Plan()
		if err != nil {
			s.t.Fatal(err)
		}
		if p == nil {
			return n
		}
		if n > 10 {
			s.t.Fatal("the plan never ends")
		}
		s.add(by, core.KindKeys, p)
	}
}

func seal(t *testing.T, v *Vault, text string) []byte {
	t.Helper()
	p, err := v.Seal([]byte(text))
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// T-PRIV-7 (PRIV-1, PRIV-2b): шифротекст прив'язано до автора й простору, а змінений байт
// видно.
func TestPRIV7CiphertextIsBound(t *testing.T) {
	s := newSpace(t)
	owner, olya := testKey(1), testKey(2)
	s.role(core.PublicKeyOf(olya), core.RoleWriter)
	s.share(owner)
	payload := seal(t, s.vault(owner), "привіт")
	v := s.vault(olya)
	if text, err := v.Open(s.add(owner, core.KindData, payload)); err != nil || string(text) != "привіт" {
		t.Fatalf("%q, %v", text, err)
	}
	if _, err := v.Open(s.add(olya, core.KindData, payload)); !errors.Is(err, ErrSealed) {
		t.Errorf("a copied record opens under another author: %v", err)
	}
	e, _ := core.DecodeEnvelope(payload)
	e.CT = bytes.Clone(e.CT)
	e.CT[0] ^= 1
	if _, err := v.Open(s.add(owner, core.KindData, e.Encode())); !errors.Is(err, ErrSealed) {
		t.Errorf("a changed record opens: %v", err)
	}
	if a, b := seal(t, v, "x"), seal(t, v, "x"); bytes.Equal(a, b) {
		t.Error("the nonce repeats")
	}
}

// T-PRIV-8 (PRIV-2, PRIV-2c): понад 1024 людей дістають ключ кількома операціями, а зіпсований
// ключ учасника нікому не заважає й не змушує роздавати ключі без кінця.
func TestPRIV8ManyMembersAndBadKeys(t *testing.T) {
	s := newSpace(t)
	s.role(core.PublicKey{1}, core.RoleWriter) // y = 1: такого ключа X25519 не буває
	last := testKey(9)
	for i := range core.MaxBoxes {
		s.role(core.PublicKey{byte(i), byte(i >> 8), 7}, core.RoleReader)
	}
	s.role(core.PublicKeyOf(last), core.RoleWriter)
	if n := s.share(testKey(1)); n != 2 {
		t.Errorf("%d operations, want 2", n)
	}
	if !s.vault(last).Ready() {
		t.Error("the last member has no key")
	}
}

// PRIV-2: адмін не може дати комусь інший ключ під тим самим ID.
func TestWrongKeyInBoxIsIgnored(t *testing.T) {
	s := newSpace(t)
	owner, olya := testKey(1), testKey(2)
	s.share(owner)
	id := s.g.Heads()[0]
	s.role(core.PublicKeyOf(olya), core.RoleWriter)
	ct, err := sealBox(core.PublicKeyOf(olya), context(domainBox, s.g.Space(), core.PublicKeyOf(olya)), make([]byte, 32))
	if err != nil {
		t.Fatal(err)
	}
	s.add(owner, core.KindKeys, core.KeyShare{Boxes: []core.Box{{To: core.PublicKeyOf(olya), Of: id, CT: ct}}}.Encode())
	if s.vault(olya).Ready() {
		t.Error("a false key is accepted")
	}
	if _, err := s.vault(olya).Seal([]byte("x")); !errors.Is(err, ErrNoKey) {
		t.Errorf("got %v", err)
	}
}

// Після відкликання новий ключ має попередній усередині: хто прийшов згодом, читає історію
// лише з однією скринькою (PRIV-2a).
func TestNewcomerReadsHistoryThroughChain(t *testing.T) {
	s := newSpace(t)
	owner := testKey(1)
	s.share(owner)
	var records []*core.Op
	for i := range byte(5) {
		records = append(records, s.add(owner, core.KindData, seal(t, s.vault(owner), "запис")))
		gone := core.PublicKeyOf(testKey(20 + i))
		s.role(gone, core.RoleWriter)
		s.share(owner)
		s.role(gone, "")
		s.share(owner)
	}
	newcomer := testKey(3)
	s.role(core.PublicKeyOf(newcomer), core.RoleReader)
	if n := s.share(owner); n != 1 {
		t.Errorf("%d operations for one newcomer", n)
	}
	if k, _ := s.g.Get(s.g.Heads()[0]).Keys(); len(k.Boxes) != 1 {
		t.Errorf("%d boxes for one newcomer", len(k.Boxes))
	}
	v := s.vault(newcomer)
	for i, op := range records {
		if text, err := v.Open(op); err != nil || string(text) != "запис" {
			t.Errorf("record %d: %q, %v", i, text, err)
		}
	}
}

// T-PRIV-9 (PRIV-3): старий ключ не чистий, якщо відкликаний міг дістати його з новішого. Тут
// Оля не має скриньки з першим ключем, але він лежить усередині другого.
func TestPRIV9OldKeyInsideNewerIsNotClean(t *testing.T) {
	s := newSpace(t)
	owner, boris, olya := testKey(1), testKey(2), testKey(3)
	s.role(core.PublicKeyOf(boris), core.RoleWriter)
	s.share(owner)
	s.role(core.PublicKeyOf(boris), "")
	s.role(core.PublicKeyOf(olya), core.RoleWriter)
	s.share(owner)
	s.role(core.PublicKeyOf(boris), core.RoleWriter)
	s.share(owner)
	s.role(core.PublicKeyOf(olya), "")
	if n := s.share(owner); n != 1 {
		t.Errorf("%d operations after the revocation, want a new key", n)
	}
	op := s.add(owner, core.KindData, seal(t, s.vault(owner), "після Олі"))
	if _, err := s.vault(olya).Open(op); !errors.Is(err, ErrNoKey) {
		t.Errorf("a revoked member opens a new record: %v", err)
	}
	if text, err := s.vault(boris).Open(op); err != nil || string(text) != "після Олі" {
		t.Errorf("a member reads %q, %v", text, err)
	}
}
