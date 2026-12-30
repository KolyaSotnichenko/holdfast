package chat

import (
	"strings"
	"testing"
	"time"
)

func TestMessageRoundTrip(t *testing.T) {
	m := Message{Name: "Оля", Text: "Привіт 👋", Time: time.Unix(1_900_000_000, 0)}
	raw, err := m.Encode()
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Decode(raw); err != nil || got != m {
		t.Errorf("Decode = %+v, %v", got, err)
	}
	for _, bad := range [][]byte{nil, raw[:len(raw)-1], append(raw[:len(raw):len(raw)], 0), []byte("text")} {
		if _, err := Decode(bad); err == nil {
			t.Errorf("Decode accepts %x", bad)
		}
	}
	for _, bad := range []Message{{Text: " \n"}, {Text: strings.Repeat("a", MaxText+1)}, {Text: "\xff"},
		{Name: strings.Repeat("a", MaxName+1), Text: "a"}} {
		bad.Time = m.Time
		if _, err := bad.Encode(); err == nil {
			t.Errorf("Encode accepts %.20q", bad.Text)
		}
	}
}

func TestPrintable(t *testing.T) {
	for in, want := range map[string]string{
		"звичайний текст 👩‍💻": "звичайний текст 👩‍💻",
		"\x1b[2Jclear":  "\ufffd[2Jclear",
		"a\r\nb\u202ec": "a\ufffd b\ufffdc",
		"\u009b31m":     "\ufffd31m",
	} {
		if got := Printable(in); got != want {
			t.Errorf("Printable(%q) = %q, want %q", in, got, want)
		}
	}
}
