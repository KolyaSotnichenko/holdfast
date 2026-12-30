// Package sync тримає локальну копію простору й синхронізує її з іншими вузлами
// (розділ 10 SPEC). Усе працює в одному циклі подій: жодних горутин і блокувань.
package sync

import (
	"io"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/net"
	"github.com/KolyaSotnichenko/holdfast/internal/store"
)

// Clock це час вузла. Функцію з After викликають із циклу подій вузла.
type Clock interface {
	Now() time.Time
	After(d time.Duration, f func())
}

// Env це все, що вузол бере ззовні.
type Env struct {
	Net   net.Transport
	Clock Clock
	Store store.Store
	Rand  io.Reader // криптографічно стійкий
	Rules core.RulesEngine
}

// Send кодує й надсилає повідомлення.
func (e Env) Send(to net.NodeID, m net.Message) { e.Net.Send(to, m.Protocol(), net.Encode(m)) }

// Committer групує записи: доки триває один fsync, решта збирається в наступний
// пакет (D-7).
type Committer struct {
	st     store.Store
	failed func(error)

	busy  bool
	next  store.Batch
	after []func()
}

// NewCommitter створює Committer. Після помилки диска він викликає failed один раз
// і більше нічого не пише: стан диска тоді невідомий.
func NewCommitter(st store.Store, failed func(error)) *Committer {
	return &Committer{st: st, failed: failed}
}

// Put записує операцію й викликає done після fsync.
func (c *Committer) Put(r store.Record, done func()) {
	c.next.Put = append(c.next.Put, r)
	c.after = append(c.after, done)
	c.flush()
}

// Drop видаляє простір разом із його ще не записаними операціями.
func (c *Committer) Drop(space core.ID) {
	var keep []store.Record
	for _, r := range c.next.Put {
		if r.Space != space {
			keep = append(keep, r)
		}
	}
	c.next.Put = keep
	c.next.Drop = append(c.next.Drop, space)
	c.flush()
}

// Done позначає власну операцію клієнта як таку, що більше не потребує надсилання.
func (c *Committer) Done(id core.ID) {
	c.next.Done = append(c.next.Done, id)
	c.flush()
}

func (c *Committer) flush() {
	if c.busy || c.next.Empty() {
		return
	}
	c.busy = true
	batch, after := c.next, c.after
	c.next, c.after = store.Batch{}, nil
	c.st.Commit(batch, func(err error) {
		if err != nil {
			c.failed(err) // busy лишається, тому нових записів не буде
			return
		}
		c.busy = false
		for _, f := range after {
			f()
		}
		c.flush()
	})
}
