package replica

import (
	"bytes"
	"cmp"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/cbor"
	"github.com/KolyaSotnichenko/holdfast/internal/core"
)

// consentsVersion це версія файлу налаштувань.
const consentsVersion = 1

// Encode повертає вміст файлу налаштувань: масив із версії та п'яти списків.
func (c *Consents) Encode() []byte {
	b := cbor.AppendHead(nil, cbor.MajorArray, 6)
	b = cbor.AppendHead(b, cbor.MajorUint, consentsVersion)
	list := func(n int) { b = cbor.AppendHead(b, cbor.MajorArray, uint64(n)) }
	list(len(c.grants))
	for _, g := range c.grants {
		b = cbor.AppendBytes(b, g.Encode())
	}
	list(len(c.leaves))
	for _, id := range slices.SortedFunc(maps.Keys(c.leaves), core.ID.Compare) {
		b = cbor.AppendBytes(b, c.leaves[id].Encode())
		b = cbor.AppendHead(b, cbor.MajorUint, uint64(c.ended[id].Unix()))
	}
	list(len(c.full))
	for _, k := range slices.SortedFunc(maps.Keys(c.full), func(x, y fullKey) int {
		return cmp.Or(x.grant.Compare(y.grant), x.space.Compare(y.space))
	}) {
		b = cbor.AppendBytes(cbor.AppendBytes(b, k.grant[:]), k.space[:])
	}
	list(len(c.blocked))
	for _, id := range slices.SortedFunc(maps.Keys(c.blocked), core.ID.Compare) {
		b = cbor.AppendBytes(b, id[:])
	}
	list(len(c.banned))
	for _, k := range slices.SortedFunc(maps.Keys(c.banned), func(x, y core.PublicKey) int { return bytes.Compare(x[:], y[:]) }) {
		b = cbor.AppendBytes(b, k[:])
	}
	return b
}

// DecodeConsents читає файл налаштувань.
func DecodeConsents(raw []byte) (*Consents, error) {
	c := NewConsents()
	r := cbor.NewReader(raw)
	if n := r.Head(cbor.MajorArray); r.Err() == nil && n != 6 {
		r.Malformed("%d fields", n)
	}
	if v := r.Head(cbor.MajorUint); r.Err() == nil && v != consentsVersion {
		r.Malformed("version %d", v)
	}
	list := func(item func()) {
		for n := r.Head(cbor.MajorArray); n > 0 && r.Err() == nil; n-- {
			item()
		}
	}
	list(func() {
		if g, err := core.DecodeGrant(r.Bytes()); err == nil {
			c.grants = append(c.grants, g)
		} else {
			r.Fail(err)
		}
	})
	list(func() {
		l, err := core.DecodeLeave(r.Bytes())
		at := r.Head(cbor.MajorUint)
		if err != nil {
			r.Fail(err)
			return
		}
		c.leaves[l.Grant()], c.ended[l.Grant()] = l, time.Unix(int64(at), 0)
	})
	list(func() {
		var k fullKey
		r.Fixed(k.grant[:])
		r.Fixed(k.space[:])
		c.full[k] = true
	})
	list(func() {
		var id core.ID
		r.Fixed(id[:])
		c.blocked[id] = true
	})
	list(func() {
		var k core.PublicKey
		r.Fixed(k[:])
		c.banned[k] = true
	})
	if err := r.Done(); err != nil {
		return nil, fmt.Errorf("replica: bad consents: %w", err)
	}
	return c, nil
}
