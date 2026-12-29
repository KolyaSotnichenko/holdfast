package core

import "fmt"

// Тут реалізовано малу частину детермінованого CBOR (RFC 8949, розділ 4.2),
// потрібну форматам цього пакета. Ключі в мапах текстові й читаються в одному
// сталому порядку, тому кожне значення має рівно одне прийнятне кодування.

const (
	majorUint  = 0
	majorBytes = 2
	majorText  = 3
	majorArray = 4
	majorMap   = 5

	cborFalse = 0xf4
	cborTrue  = 0xf5
)

func appendHead(b []byte, major byte, n uint64) []byte {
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

func appendText(b []byte, s string) []byte {
	return append(appendHead(b, majorText, uint64(len(s))), s...)
}

func appendBytes(b, v []byte) []byte {
	return append(appendHead(b, majorBytes, uint64(len(v))), v...)
}

func appendBool(b []byte, v bool) []byte {
	if v {
		return append(b, cborTrue)
	}
	return append(b, cborFalse)
}

// reader читає CBOR із data. Перша помилка запам'ятовується, і далі всі читання
// повертають нульові значення, тому err досить перевірити один раз наприкінці.
type reader struct {
	data []byte
	err  error
}

func (r *reader) fail(err error) {
	if r.err == nil {
		r.err = err
	}
}

func (r *reader) malformed(format string, args ...any) {
	r.fail(fmt.Errorf("%w: %s", ErrMalformed, fmt.Sprintf(format, args...)))
}

// take повертає наступні n байтів. Вони вказують на вхідні дані.
func (r *reader) take(n uint64) []byte {
	if r.err != nil {
		return nil
	}
	if n > uint64(len(r.data)) {
		r.malformed("truncated")
		return nil
	}
	v := r.data[:n:n]
	r.data = r.data[n:]
	return v
}

// head читає заголовок елемента заданого типу й повертає його аргумент, який
// має бути в найкоротшій формі.
func (r *reader) head(major byte) uint64 {
	first := r.take(1)
	if r.err != nil {
		return 0
	}
	if first[0]>>5 != major {
		r.malformed("major type %d, want %d", first[0]>>5, major)
		return 0
	}
	info := first[0] & 0x1f
	if info < 24 {
		return uint64(info)
	}
	if info > 27 {
		r.malformed("indefinite or reserved length")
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
		r.malformed("length not in shortest form")
	}
	return n
}

func (r *reader) text() string { return string(r.take(r.head(majorText))) }

func (r *reader) bytes() []byte { return r.take(r.head(majorBytes)) }

// fixed заповнює dst із рядка байтів точно такої довжини.
func (r *reader) fixed(dst []byte) {
	v := r.bytes()
	if r.err == nil && len(v) != len(dst) {
		r.malformed("byte string of %d bytes, want %d", len(v), len(dst))
	}
	if r.err == nil {
		copy(dst, v)
	}
}

func (r *reader) bool() bool {
	v := r.take(1)
	if r.err != nil {
		return false
	}
	if v[0] != cborTrue && v[0] != cborFalse {
		r.malformed("not a boolean")
	}
	return v[0] == cborTrue
}

// key читає ключ мапи, який має дорівнювати name.
func (r *reader) key(name string) {
	if got := r.text(); r.err == nil && got != name {
		r.malformed("map key %q, want %q", got, name)
	}
}

// done перевіряє, що вхід прочитано повністю, і повертає першу помилку.
func (r *reader) done() error {
	if r.err == nil && len(r.data) != 0 {
		r.malformed("%d trailing bytes", len(r.data))
	}
	return r.err
}
