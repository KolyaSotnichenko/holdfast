package node

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"github.com/KolyaSotnichenko/holdfast/internal/cbor"
	"github.com/KolyaSotnichenko/holdfast/internal/core"
)

// ErrBadCode: рядок не є кодом згоди чи посиланням на простір.
var ErrBadCode = errors.New("node: bad code")

const (
	prefixGrant = "hfgrant1."
	prefixSpace = "hfspace1."
	codeAddrs   = 16 // найбільше адрес у коді
)

// encodeCode кодує пару «вміст і адреси» (OPS-5).
func encodeCode(prefix string, body []byte, addrs []string) string {
	addrs = addrs[:min(len(addrs), codeAddrs)]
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
	if n > codeAddrs {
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
