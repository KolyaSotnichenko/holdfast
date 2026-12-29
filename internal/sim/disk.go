package sim

import (
	"errors"
	"slices"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/store"
)

// ErrDisk це помилка зіпсованого диска.
var ErrDisk = errors.New("sim: disk failure")

type ref struct{ space, op core.ID }

// Disk це симульований диск. Пакет стає тривким лише після fsync, а аварія до
// цього моменту може як зберегти його, так і втратити.
type Disk struct {
	spaces  map[core.ID]*diskSpace
	order   []core.ID // простори за порядком появи
	done    []core.ID
	pending []*store.Batch
	freeAt  time.Time
	broken  bool
}

type diskSpace struct {
	ids []core.ID // за порядком запису
	raw map[core.ID][]byte
}

func newDisk() *Disk { return &Disk{spaces: map[core.ID]*diskSpace{}} }

// Has каже, чи пройшла операція fsync.
func (d *Disk) Has(space, id core.ID) bool {
	s := d.spaces[space]
	return s != nil && s.raw[id] != nil
}

// Ops повертає операції простору за порядком запису.
func (d *Disk) Ops(space core.ID) []core.ID {
	if s := d.spaces[space]; s != nil {
		return s.ids
	}
	return nil
}

// Break змушує всі наступні записи повертати помилку.
func (d *Disk) Break() { d.broken = true }

// Forget тихо псує одну операцію: файлова система каже, що її немає.
func (d *Disk) Forget(w *World, n *Node, space, id core.ID) {
	s := d.spaces[space]
	delete(s.raw, id)
	s.ids = slices.DeleteFunc(s.ids, func(x core.ID) bool { return x == id })
	delete(n.receipts, ref{space, id})
	w.Check.removed(n, ref{space, id}, true)
}

func (d *Disk) apply(w *World, n *Node, b *store.Batch) {
	for _, space := range b.Drop {
		if s := d.spaces[space]; s != nil {
			delete(d.spaces, space)
			d.order = slices.DeleteFunc(d.order, func(x core.ID) bool { return x == space })
			for _, id := range s.ids {
				delete(n.receipts, ref{space, id})
				w.Check.removed(n, ref{space, id}, false)
			}
		}
	}
	for _, r := range b.Put {
		s := d.spaces[r.Space]
		if s == nil {
			s = &diskSpace{raw: map[core.ID][]byte{}}
			d.spaces[r.Space] = s
			d.order = append(d.order, r.Space)
		}
		if s.raw[r.ID] == nil {
			s.raw[r.ID] = r.Raw
			s.ids = append(s.ids, r.ID)
			w.Check.stored(n, ref{r.Space, r.ID})
		}
	}
	d.done = append(d.done, b.Done...)
}

func (d *Disk) crash(w *World, n *Node) {
	for _, b := range d.pending {
		if w.rng.IntN(2) == 0 {
			break // пакети стають тривкими лише по черзі
		}
		d.apply(w, n, b)
	}
	d.pending = nil
}

func (d *Disk) wipe(w *World, n *Node) {
	old := d.spaces
	order := d.order
	*d = *newDisk()
	for _, space := range order {
		for _, id := range old[space].ids {
			w.Check.removed(n, ref{space, id}, true)
		}
	}
}

// diskView це диск, яким його бачить один запуск процесу.
type diskView struct {
	d *Disk
	e env
}

func (v diskView) Commit(b store.Batch, done func(error)) {
	w, d := v.e.w, v.d
	if d.broken {
		v.e.After(0, func() { done(ErrDisk) })
		return
	}
	p := &b
	d.pending = append(d.pending, p)
	start := w.now
	if d.freeAt.After(start) {
		start = d.freeAt
	}
	d.freeAt = start.Add(w.between(w.Disk.MinSync, w.Disk.MaxSync))
	v.e.After(d.freeAt.Sub(w.now), func() {
		d.pending = slices.DeleteFunc(d.pending, func(x *store.Batch) bool { return x == p })
		d.apply(w, v.e.n, p)
		done(nil)
	})
}

func (v diskView) Get(space, id core.ID) ([]byte, bool) {
	s := v.d.spaces[space]
	if s == nil || s.raw[id] == nil {
		return nil, false
	}
	return slices.Clone(s.raw[id]), true
}

func (v diskView) Load() ([]store.Record, []core.ID, error) {
	var out []store.Record
	for _, space := range v.d.order {
		s := v.d.spaces[space]
		for _, id := range s.ids {
			out = append(out, store.Record{Space: space, ID: id, Raw: slices.Clone(s.raw[id])})
		}
	}
	return out, slices.Clone(v.d.done), nil
}
