// Package cbor містить малу частину детермінованого CBOR (RFC 8949, розділ 4.2),
// потрібну форматам Holdfast. Ключі в мапах текстові й читаються в одному сталому
// порядку, тому кожне значення має рівно одне прийнятне кодування.
package cbor

import (
	"errors"
	"fmt"
)

// ErrMalformed: байти не є єдиним детермінованим кодуванням очікуваного значення.
var ErrMalformed = errors.New("cbor: malformed encoding")

// Типи елементів CBOR.
const (
	MajorUint  = 0
	MajorBytes = 2
	MajorText  = 3
	MajorArray = 4
	MajorMap   = 5

	cborFalse = 0xf4
	cborTrue  = 0xf5
)

// AppendHead дописує заголовок елемента з аргументом n у найкоротшій формі.
func AppendHead(b []byte, major byte, n uint64) []byte {
	major <<= 5
	switch {
	case n < 24:
		return append(b, major|byte(n))
	case n < 1<<8:
		return append(b, major|24, byte(n))
	case n < 1<<16:
		return append(b, major|25, byte(n>>8), byte(n))
	case n < 1<<32:
		return append(b, major|26, byte(n>>24), byte(n>>16), byte(n>>8), byte(n))
	default:
		return append(b, major|27, byte(n>>56), byte(n>>48), byte(n>>40), byte(n>>32),
			byte(n>>24), byte(n>>16), byte(n>>8), byte(n))
	}
}

// AppendText дописує текстовий рядок.
func AppendText(b []byte, s string) []byte {
	return append(AppendHead(b, MajorText, uint64(len(s))), s...)
}

// AppendBytes дописує рядок байтів.
func AppendBytes(b, v []byte) []byte {
	return append(AppendHead(b, MajorBytes, uint64(len(v))), v...)
}

// AppendBool дописує логічне значення.
func AppendBool(b []byte, v bool) []byte {
	if v {
		return append(b, cborTrue)
	}
	return append(b, cborFalse)
}

// Reader читає CBOR із data. Перша помилка запам'ятовується, і далі всі читання
// повертають нульові значення, тому err досить перевірити один раз наприкінці.
type Reader struct {
	data []byte
	err  error
}

// Fail запам'ятовує першу помилку.
func (r *Reader) Fail(err error) {
	if r.err == nil {
		r.err = err
	}
}

// Malformed запам'ятовує помилку формату.
func (r *Reader) Malformed(format string, args ...any) {
	r.Fail(fmt.Errorf("%w: %s", ErrMalformed, fmt.Sprintf(format, args...)))
}

// NewReader читає data, не копіюючи.
func NewReader(data []byte) *Reader { return &Reader{data: data} }

// Err повертає першу помилку.
func (r *Reader) Err() error { return r.err }

// take повертає наступні n байтів. Вони вказують на вхідні дані.
func (r *Reader) take(n uint64) []byte {
	if r.err != nil {
		return nil
	}
	if n > uint64(len(r.data)) {
		r.Malformed("truncated")
		return nil
	}
	v := r.data[:n:n]
	r.data = r.data[n:]
	return v
}

// Head читає заголовок елемента заданого типу й повертає його аргумент, який
// має бути в найкоротшій формі.
func (r *Reader) Head(major byte) uint64 {
	first := r.take(1)
	if r.err != nil {
		return 0
	}
	if first[0]>>5 != major {
		r.Malformed("major type %d, want %d", first[0]>>5, major)
		return 0
	}
	info := first[0] & 0x1f
	if info < 24 {
		return uint64(info)
	}
	if info > 27 {
		r.Malformed("indefinite or reserved length")
		return 0
	}
	size := uint64(1) << (info - 24)
	var n uint64
	for _, c := range r.take(size) {
		n = n<<8 | uint64(c)
	}
	// Найменше значення, якому потрібно стільки байтів.
	least := uint64(24)
	if size > 1 {
		least = 1 << (size * 4)
	}
	if r.err == nil && n < least {
		r.Malformed("length not in shortest form")
	}
	return n
}

// Text читає текстовий рядок.
func (r *Reader) Text() string { return string(r.take(r.Head(MajorText))) }

// Bytes читає рядок байтів. Він вказує на вхідні дані.
func (r *Reader) Bytes() []byte { return r.take(r.Head(MajorBytes)) }

// Fixed заповнює dst із рядка байтів точно такої довжини.
func (r *Reader) Fixed(dst []byte) {
	v := r.Bytes()
	if r.err == nil && len(v) != len(dst) {
		r.Malformed("byte string of %d bytes, want %d", len(v), len(dst))
	}
	if r.err == nil {
		copy(dst, v)
	}
}

// Bool читає логічне значення.
func (r *Reader) Bool() bool {
	v := r.take(1)
	if r.err != nil {
		return false
	}
	if v[0] != cborTrue && v[0] != cborFalse {
		r.Malformed("not a boolean")
	}
	return v[0] == cborTrue
}

// Key читає ключ мапи, який має дорівнювати name.
func (r *Reader) Key(name string) {
	if got := r.Text(); r.err == nil && got != name {
		r.Malformed("map key %q, want %q", got, name)
	}
}

// Done перевіряє, що вхід прочитано повністю, і повертає першу помилку.
func (r *Reader) Done() error {
	if r.err == nil && len(r.data) != 0 {
		r.Malformed("%d trailing bytes", len(r.data))
	}
	return r.err
}
