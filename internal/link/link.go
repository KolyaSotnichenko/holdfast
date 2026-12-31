// Package link описує рядки, якими люди обмінюються поза мережею: код згоди, посилання
// на простір і ключ (OPS-5). Код спільний для вузла й браузера.
package link

import (
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/netip"
	"slices"
	"strings"

	"github.com/KolyaSotnichenko/holdfast/internal/cbor"
	"github.com/KolyaSotnichenko/holdfast/internal/core"
)

// ErrBadCode: рядок не є кодом згоди, посиланням на простір чи ключем.
var ErrBadCode = errors.New("link: bad code")

const (
	prefixGrant  = "hfgrant1."
	prefixSpace  = "hfspace1."
	prefixInvite = "hfinvite1."

	// MaxAddrs це найбільше адрес у коді.
	MaxAddrs = 16
	// MaxInviteAddrs це найбільше адрес у запрошенні: воно має вміститися у QR-код.
	MaxInviteAddrs = 3
)

// encodeCode кодує пару «вміст і адреси» (OPS-5).
func encodeCode(prefix string, body []byte, addrs []string) string {
	addrs = Pick(addrs, func(a string) string { return a }, MaxAddrs)
	b := cbor.AppendBytes(cbor.AppendHead(nil, cbor.MajorArray, 2), body)
	b = cbor.AppendHead(b, cbor.MajorArray, uint64(len(addrs)))
	for _, a := range addrs {
		b = cbor.AppendText(b, a)
	}
	return prefix + base64.RawURLEncoding.EncodeToString(b)
}

func decodeCode(prefix, code string) (body []byte, addrs []string, err error) {
	code, ok := strings.CutPrefix(strings.TrimSpace(code), prefix)
	if !ok {
		return nil, nil, fmt.Errorf("%w: must start with %s", ErrBadCode, prefix)
	}
	raw, err := base64.RawURLEncoding.DecodeString(code)
	if err != nil {
		return nil, nil, fmt.Errorf("%w: %w", ErrBadCode, err)
	}
	r := cbor.NewReader(raw)
	if n := r.Head(cbor.MajorArray); r.Err() == nil && n != 2 {
		r.Malformed("%d fields", n)
	}
	body = r.Bytes()
	n := r.Head(cbor.MajorArray)
	if n > MaxAddrs {
		r.Malformed("%d addresses", n)
	}
	for ; n > 0 && r.Err() == nil; n-- {
		addrs = append(addrs, r.Text())
	}
	if err := r.Done(); err != nil {
		return nil, nil, fmt.Errorf("%w: %w", ErrBadCode, err)
	}
	return body, addrs, nil
}

// EncodeGrant повертає код згоди.
func EncodeGrant(g *core.Grant, addrs []string) string {
	return encodeCode(prefixGrant, g.Encode(), addrs)
}

// DecodeGrant розбирає код згоди й перевіряє підпис хоста.
func DecodeGrant(code string) (*core.Grant, []string, error) {
	body, addrs, err := decodeCode(prefixGrant, code)
	if err != nil {
		return nil, nil, err
	}
	g, err := core.DecodeGrant(body)
	return g, addrs, err
}

// DecodeGrants розбирає кілька кодів згод від різних хостів.
func DecodeGrants(codes []string) (grants []*core.Grant, addrs []string, err error) {
	for _, code := range codes {
		g, own, err := DecodeGrant(code)
		if err != nil {
			return nil, nil, err
		}
		if slices.ContainsFunc(grants, func(o *core.Grant) bool { return o.Host() == g.Host() }) {
			return nil, nil, fmt.Errorf("%w: two codes from host %s", ErrBadCode, g.Host())
		}
		grants, addrs = append(grants, g), append(addrs, own...)
	}
	return grants, addrs, nil
}

// EncodeSpace повертає посилання на простір.
func EncodeSpace(space core.ID, addrs []string) string {
	return encodeCode(prefixSpace, space[:], addrs)
}

// DecodeSpace розбирає посилання на простір.
func DecodeSpace(link string) (space core.ID, addrs []string, err error) {
	body, addrs, err := decodeCode(prefixSpace, link)
	if err != nil {
		return space, nil, err
	}
	if len(body) != len(space) {
		return space, nil, fmt.Errorf("%w: space id of %d bytes", ErrBadCode, len(body))
	}
	return core.ID(body), addrs, nil
}

// Invite це запрошення до простору (OPS-5a).
type Invite struct {
	Space core.ID
	Seed  [32]byte // ключ запрошення (ACL-9)
	Addrs [][]byte // multiaddr у двійковому вигляді
}

// Encode повертає запрошення рядком.
func (i Invite) Encode() string {
	b := cbor.AppendBytes(cbor.AppendHead(nil, cbor.MajorArray, 3), i.Space[:])
	b = cbor.AppendBytes(b, i.Seed[:])
	b = cbor.AppendHead(b, cbor.MajorArray, uint64(len(i.Addrs)))
	for _, a := range i.Addrs {
		b = cbor.AppendBytes(b, a)
	}
	return prefixInvite + base64.RawURLEncoding.EncodeToString(b)
}

// IsInvite каже, чи схожий рядок на запрошення, а не на посилання для читання.
func IsInvite(s string) bool { return strings.HasPrefix(strings.TrimSpace(s), prefixInvite) }

// DecodeInvite розбирає запрошення.
func DecodeInvite(s string) (i Invite, err error) {
	code, ok := strings.CutPrefix(strings.TrimSpace(s), prefixInvite)
	if !ok {
		return i, fmt.Errorf("%w: must start with %s", ErrBadCode, prefixInvite)
	}
	raw, err := base64.RawURLEncoding.DecodeString(code)
	if err != nil {
		return i, fmt.Errorf("%w: %w", ErrBadCode, err)
	}
	r := cbor.NewReader(raw)
	if n := r.Head(cbor.MajorArray); r.Err() == nil && n != 3 {
		r.Malformed("%d fields", n)
	}
	r.Fixed(i.Space[:])
	r.Fixed(i.Seed[:])
	n := r.Head(cbor.MajorArray)
	if n > MaxInviteAddrs {
		r.Malformed("%d addresses", n)
	}
	for ; n > 0 && r.Err() == nil; n-- {
		i.Addrs = append(i.Addrs, r.Bytes())
	}
	if err := r.Done(); err != nil {
		return Invite{}, fmt.Errorf("%w: %w", ErrBadCode, err)
	}
	return i, nil
}

// ParseKey розбирає ключ або SpaceID із 64 шістнадцяткових цифр.
func ParseKey(s string) (key [32]byte, err error) {
	raw, err := hex.DecodeString(strings.TrimSpace(s))
	if err != nil || len(raw) != len(key) {
		return key, fmt.Errorf("%w: %q is not a 64-digit hex key", ErrBadCode, s)
	}
	return [32]byte(raw), nil
}

// Pick лишає не більше ніж n адрес: по черзі QUIC, WebRTC і TCP, спершу публічні
// (NET-5). Адреси самого комп'ютера лишає, лише якщо інших немає. text повертає адресу
// рядком.
func Pick[T any](addrs []T, text func(T) string, n int) []T {
	var kinds [4][3][]T // вид і доступність
	outside := false
	for _, a := range addrs {
		s, kind := text(a), 3
		for i, part := range []string{"/quic-v1", "/webrtc-direct", "/tcp/"} {
			if strings.Contains(s, part) {
				kind = i
				break
			}
		}
		reach := reachOf(s)
		outside = outside || reach < 2
		kinds[kind][reach] = append(kinds[kind][reach], a)
	}
	var lists [][]T
	for _, k := range kinds {
		list := slices.Concat(k[0], k[1])
		if !outside {
			list = k[2]
		}
		lists = append(lists, list)
	}
	var out []T
	for i := 0; len(out) < n; i++ {
		before := len(out)
		for _, list := range lists {
			if i < len(list) && len(out) < n {
				out = append(out, list[i])
			}
		}
		if len(out) == before {
			break
		}
	}
	return out
}

// reachOf каже, звідки видно адресу: 0 з інтернету, 1 з локальної мережі, 2 лише з
// цього комп'ютера. Доменні імена вважаємо публічними.
func reachOf(addr string) int {
	parts := strings.Split(addr, "/")
	if len(parts) < 3 {
		return 0
	}
	ip, err := netip.ParseAddr(parts[2])
	switch {
	case err != nil:
		return 0
	case ip.IsLoopback():
		return 2
	case ip.IsPrivate() || ip.IsLinkLocalUnicast():
		return 1
	}
	return 0
}
