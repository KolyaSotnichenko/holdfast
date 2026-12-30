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

// Encode повертає вміст файлу налаштувань: масив із версії та п'яти списків, а у версії
// 2 ще межі роздачі місця й список згод, які хост роздав сам. Доки роздачі не вмикали,
// лишаємо версію 1, щоб файл міг прочитати й старіший holdfastd.
func (c *Consents) Encode() []byte {
	version, fields := uint64(1), uint64(6)
	if c.offer != (Offer{}) || len(c.offered) > 0 {
		version, fields = 2, 9
	}
	b := cbor.AppendHead(nil, cbor.MajorArray, fields)
	b = cbor.AppendHead(b, cbor.MajorUint, version)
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
	if version == 1 {
		return b
	}
	b = cbor.AppendHead(cbor.AppendHead(b, cbor.MajorUint, c.offer.Quota), cbor.MajorUint, c.offer.Total)
	list(len(c.offered))
	for _, id := range slices.SortedFunc(maps.Keys(c.offered), core.ID.Compare) {
		b = cbor.AppendBytes(b, id[:])
	}
	return b
}

// DecodeConsents читає файл налаштувань.
func DecodeConsents(raw []byte) (*Consents, error) {
	c := NewConsents()
	r := cbor.NewReader(raw)
	fields, version := r.Head(cbor.MajorArray), r.Head(cbor.MajorUint)
	if r.Err() == nil && !(version == 1 && fields == 6 || version == 2 && fields == 9) {
		r.Malformed("version %d with %d fields", version, fields)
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
	if version == 2 {
		c.offer = Offer{Quota: r.Head(cbor.MajorUint), Total: r.Head(cbor.MajorUint)}
		list(func() {
			var id core.ID
			r.Fixed(id[:])
			c.offered[id] = true
		})
	}
	if err := r.Done(); err != nil {
		return nil, fmt.Errorf("replica: bad consents: %w", err)
	}
	return c, nil
}
