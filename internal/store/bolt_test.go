//go:build !js

package store

import (
	"bufio"
	"encoding/hex"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
)

const writerEnv = "HOLDFAST_TEST_WRITER"

func TestMain(m *testing.M) {
	if path := os.Getenv(writerEnv); path != "" {
		writer(path)
		return
	}
	os.Exit(m.Run())
}

func record(space byte, n int) Record {
	raw := fmt.Appendf(nil, "operation %d of space %d", n, space)
	return Record{Space: core.ID{space}, ID: core.IDOf(raw), Raw: raw}
}

func open(t *testing.T, path string) *Bolt {
	t.Helper()
	b, err := OpenBolt(path, func(f func()) { f() })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { b.Close() })
	return b
}

func commit(t *testing.T, b *Bolt, batch Batch) {
	t.Helper()
	done := make(chan error, 1)
	b.Commit(batch, func(err error) { done <- err })
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestBoltKeepsOrderAndDrops(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data.db")
	b := open(t, path)
	var want []Record
	for i := range 300 { // більше за 256, щоб порядок не залежав від одного байта
		want = append(want, record(1, i))
	}
	commit(t, b, Batch{Put: want[:200]})
	commit(t, b, Batch{Put: append([]Record{record(2, 0), want[5]}, want[200:]...), Done: []core.ID{want[7].ID}})
	if raw, ok := b.Get(core.ID{2}, record(2, 0).ID); !ok || string(raw) != string(record(2, 0).Raw) {
		t.Errorf("Get = %q, %v", raw, ok)
	}
	commit(t, b, Batch{Drop: []core.ID{{2}}})
	if _, ok := b.Get(core.ID{2}, record(2, 0).ID); ok {
		t.Error("dropped space is still readable")
	}
	b.Close()

	got, done, err := open(t, path).Load()
	if err != nil {
		t.Fatal(err)
	}
	if !slices.EqualFunc(got, want, func(x, y Record) bool {
		return x.Space == y.Space && x.ID == y.ID && string(x.Raw) == string(y.Raw)
	}) {
		t.Errorf("Load returned %d records in the wrong order or with wrong content", len(got))
	}
	if !slices.Equal(done, []core.ID{want[7].ID}) {
		t.Errorf("done = %v", done)
	}
}

// Простір можна видалити й записати знову одним пакетом: спершу Drop, потім Put.
func TestBoltDropThenPut(t *testing.T) {
	b := open(t, filepath.Join(t.TempDir(), "data.db"))
	commit(t, b, Batch{Put: []Record{record(1, 0), record(1, 1)}})
	commit(t, b, Batch{Drop: []core.ID{{1}, {9}}, Put: []Record{record(1, 2)}})
	got, _, err := b.Load()
	if err != nil || len(got) != 1 || got[0].ID != record(1, 2).ID {
		t.Errorf("Load = %v, %v", got, err)
	}
}

func TestBoltSecondProcessIsRefused(t *testing.T) {
	path := filepath.Join(t.TempDir(), "data.db")
	open(t, path)
	if _, err := OpenBolt(path, nil); !errors.Is(err, ErrInUse) {
		t.Errorf("err = %v, want ErrInUse", err)
	}
}

// writer записує пакети по три операції, доки його не вб'ють. Після fsync кожного
// пакета друкує його номер.
func writer(path string) {
	b, err := OpenBolt(path, func(f func()) { f() })
	if err != nil {
		fmt.Println("error", err)
		os.Exit(1)
	}
	have, _, err := b.Load()
	if err != nil {
		fmt.Println("error", err)
		os.Exit(1)
	}
	fmt.Println("ready", len(have))
	next := len(have)
	for {
		var batch Batch
		for range 3 {
			batch.Put = append(batch.Put, record(1, next))
			next++
		}
		done := make(chan error)
		b.Commit(batch, func(err error) { done <- err })
		if err := <-done; err != nil {
			fmt.Println("error", err)
			os.Exit(1)
		}
		fmt.Println("durable", next, hex.EncodeToString(batch.Put[2].ID[:4]))
	}
}

// T-STORE-1 (STORE-2): kill -9 у циклі запису, 200 повторів. Кожен підтверджений
// пакет на місці, а непідтверджений або є цілим, або його немає. Чотири бази
// перевіряються одночасно.
//
// Убитий процес не втрачає кешу ОС, тому втрату живлення цей тест не відтворює.
func TestSTORE1KillDuringWrites(t *testing.T) {
	for db := range 4 {
		t.Run(fmt.Sprint(db), func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "data.db")
			acked := 0
			for i := range 50 {
				acked = killOnce(t, path, acked)
				if t.Failed() {
					t.Fatalf("after kill %d", i)
				}
			}
			if acked == 0 {
				t.Error("the writer never confirmed anything")
			}
			t.Logf("%d operations confirmed over 50 kills", acked)
		})
	}
}

func killOnce(t *testing.T, path string, acked int) int {
	cmd := exec.Command(os.Args[0])
	cmd.Env = append(os.Environ(), writerEnv+"="+path)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	lines := bufio.NewScanner(out)
	if !lines.Scan() {
		t.Fatal("writer did not start")
	}
	var have int
	if _, err := fmt.Sscanf(lines.Text(), "ready %d", &have); err != nil {
		t.Fatalf("writer: %s", lines.Text())
	}
	if have < acked || have%3 != 0 {
		t.Errorf("%d operations after restart, %d were confirmed", have, acked)
	}
	time.AfterFunc(time.Duration(rand.IntN(40_000))*time.Microsecond, func() { cmd.Process.Kill() })
	acked = have
	for lines.Scan() {
		var id string
		if _, err := fmt.Sscanf(lines.Text(), "durable %d %s", &acked, &id); err != nil {
			t.Errorf("writer: %s", lines.Text())
		}
	}
	cmd.Wait()

	b, err := OpenBolt(path, func(f func()) { f() })
	if err != nil {
		t.Fatal(err)
	}
	defer b.Close()
	got, _, err := b.Load()
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Check(); err != nil {
		t.Errorf("database is damaged: %v", err)
	}
	for i, r := range got {
		if r.ID != record(1, i).ID {
			t.Fatalf("operation %d is wrong", i)
		}
	}
	return acked
}
