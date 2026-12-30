package main

import (
	"bytes"
	"strings"
	"testing"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/node"
	"github.com/KolyaSotnichenko/holdfast/internal/replica"
)

// Збереження може прийти саме тоді, коли чат оновлює екран. Якщо знімок стану вже
// каже «у черзі порожньо», то й подію треба показати в цьому самому оновленні: за
// кінця вводу наступного не буде. Так упав T-OPS-1 у CI.
func TestChatShowsSaveThatArrivesDuringRefresh(t *testing.T) {
	t.Parallel()
	var out bytes.Buffer
	s := &session{app: app{out: &out}, changed: make(chan struct{}, 1), shown: map[core.ID]bool{}, mine: map[core.ID]*own{}}
	client, err := node.OpenClient(node.Options{Dir: t.TempDir(), Replica: replica.DefaultConfig, Logf: t.Logf}, s.observe)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()
	s.client = client
	// Хостів немає, тож справжніх квитанцій не буде: подію надсилає сам тест.
	if err := client.Do(func(r *replica.Client) error {
		op, err := r.Create(core.Manifest{R: 1, W: 1})
		if err == nil {
			s.space = op.ID()
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.refresh(); err != nil {
		t.Fatal(err)
	}
	if err := s.say("привіт"); err != nil {
		t.Fatal(err)
	}

	busy := make(chan struct{})
	go client.Do(func(*replica.Client) error {
		close(busy)
		time.Sleep(200 * time.Millisecond) // refresh уже почався й чекає на цикл подій
		for id := range s.mine {
			s.observe(replica.Event{Kind: replica.EventSaved, Space: s.space, Op: id})
		}
		return nil
	})
	<-busy
	if err := s.refresh(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "✓ збережено") {
		t.Errorf("the save is not shown, output: %q", out.String())
	}
}
