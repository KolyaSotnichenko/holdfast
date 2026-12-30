// Package chat це формат повідомлень чату. Чат є прикладом застосунку: для хостів
// його повідомлення це звичайні операції data.
package chat

import (
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/KolyaSotnichenko/holdfast/internal/cbor"
)

const (
	MaxText = 4 << 10 // байтів
	MaxName = 64      // байтів
)

// ErrMessage: повідомлення порожнє, завелике або має неправильний формат.
var ErrMessage = errors.New("chat: bad message")

// Message це одне повідомлення. Ім'я й час назвав автор, перевірити їх не можна:
// справжній автор це ключ, яким підписано операцію.
type Message struct {
	Name string
	Text string
	Time time.Time // з точністю до секунди
}

func (m Message) check() error {
	switch {
	case strings.TrimSpace(m.Text) == "":
		return fmt.Errorf("%w: empty text", ErrMessage)
	case len(m.Text) > MaxText:
		return fmt.Errorf("%w: text of %d bytes, limit %d", ErrMessage, len(m.Text), MaxText)
	case len(m.Name) > MaxName:
		return fmt.Errorf("%w: name of %d bytes, limit %d", ErrMessage, len(m.Name), MaxName)
	case !utf8.ValidString(m.Text) || !utf8.ValidString(m.Name):
		return fmt.Errorf("%w: not UTF-8", ErrMessage)
	case m.Time.Unix() < 0:
		return fmt.Errorf("%w: time before 1970", ErrMessage)
	}
	return nil
}

// Encode повертає payload операції: CBOR-мапу з ключами name, text і time.
func (m Message) Encode() ([]byte, error) {
	if err := m.check(); err != nil {
		return nil, err
	}
	b := cbor.AppendHead(nil, cbor.MajorMap, 3)
	b = cbor.AppendText(cbor.AppendText(b, "name"), m.Name)
	b = cbor.AppendText(cbor.AppendText(b, "text"), m.Text)
	return cbor.AppendHead(cbor.AppendText(b, "time"), cbor.MajorUint, uint64(m.Time.Unix())), nil
}

// Decode розбирає payload.
func Decode(raw []byte) (m Message, err error) {
	r := cbor.NewReader(raw)
	if n := r.Head(cbor.MajorMap); r.Err() == nil && n != 3 {
		r.Malformed("%d fields", n)
	}
	r.Key("name")
	m.Name = r.Text()
	r.Key("text")
	m.Text = r.Text()
	r.Key("time")
	m.Time = time.Unix(int64(r.Head(cbor.MajorUint)), 0)
	if err := r.Done(); err != nil {
		return Message{}, fmt.Errorf("%w: %w", ErrMessage, err)
	}
	return m, m.check()
}

// Printable прибирає з чужого тексту все, чим можна керувати терміналом або міняти
// напрямок письма.
func Printable(s string) string {
	const joiner = '\u200d' // потрібен складеним емодзі
	return strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return ' '
		case r != joiner && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == '\u2028' || r == '\u2029'):
			return unicode.ReplacementChar
		}
		return r
	}, s)
}
