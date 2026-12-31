// Package vault шифрує приватні простори (розділ 13 SPEC). Власних алгоритмів тут немає:
// вміст закриває XChaCha20-Poly1305, а ключ простору кожному учасникові передає HPKE
// (RFC 9180).
package vault

import (
	"crypto/ecdh"
	"crypto/ed25519"
	"crypto/hpke"
	"crypto/sha512"
	"errors"
	"fmt"
	"math/big"
	"slices"

	"golang.org/x/crypto/chacha20poly1305"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
)

// Домени відрізняють одні шифротексти від інших (PRIV-2b).
const (
	domainData = "holdfast/data/v1"
	domainPrev = "holdfast/key-prev/v1"
	domainBox  = "holdfast/key-box/v1"
	domainName = "holdfast/join-name/v1"
)

// ErrSealed: розшифрувати не вдалося.
var ErrSealed = errors.New("vault: cannot open")

// context це те, до чого прив'язано шифротекст: домен, нульовий байт і поля сталої довжини.
func context(domain string, parts ...[32]byte) []byte {
	b := append([]byte(domain), 0)
	for _, p := range parts {
		b = append(b, p[:]...)
	}
	return b
}

var p25519 = new(big.Int).Sub(new(big.Int).Lsh(big.NewInt(1), 255), big.NewInt(19))

// montgomery переводить відкритий ключ Ed25519 у ключ X25519 тієї самої пари: u = (1+y)/(1-y)
// (RFC 7748, розділ 4.1). Обидва числа публічні, тому сталий час не потрібен.
func montgomery(key core.PublicKey) (*ecdh.PublicKey, error) {
	key[31] &= 0x7f // старший біт це знак x
	slices.Reverse(key[:])
	y, one := new(big.Int).SetBytes(key[:]), big.NewInt(1)
	below := new(big.Int).Mod(new(big.Int).Sub(one, y), p25519)
	if below.Sign() == 0 {
		return nil, fmt.Errorf("%w: weak key", ErrSealed)
	}
	u := new(big.Int).Add(one, y)
	u.Mul(u, below.ModInverse(below, p25519)).Mod(u, p25519)
	out := u.FillBytes(make([]byte, 32))
	slices.Reverse(out)
	return ecdh.X25519().NewPublicKey(out)
}

// agreementKey повертає ключ X25519 тієї самої пари, що й ключ підпису. Секретне число те
// саме, з якого Ed25519 рахує відкритий ключ (RFC 8032, розділ 5.1.5).
func agreementKey(key ed25519.PrivateKey) (hpke.PrivateKey, error) {
	h := sha512.Sum512(key.Seed())
	k, err := ecdh.X25519().NewPrivateKey(h[:32])
	if err != nil {
		return nil, err
	}
	return hpke.NewDHKEMPrivateKey(k)
}

func sealBox(to core.PublicKey, info, text []byte) ([]byte, error) {
	pub, err := montgomery(to)
	if err != nil {
		return nil, err
	}
	k, err := hpke.NewDHKEMPublicKey(pub)
	if err != nil {
		return nil, err
	}
	return hpke.Seal(k, hpke.HKDFSHA256(), hpke.ChaCha20Poly1305(), info, text)
}

func openBox(key hpke.PrivateKey, info, ct []byte) ([]byte, error) {
	return hpke.Open(key, hpke.HKDFSHA256(), hpke.ChaCha20Poly1305(), info, ct)
}

func open(key core.SpaceKey, e core.Envelope, aad []byte) ([]byte, error) {
	a, err := chacha20poly1305.NewX(key[:])
	if err != nil {
		return nil, err
	}
	return a.Open(nil, e.Nonce[:], e.CT, aad)
}
