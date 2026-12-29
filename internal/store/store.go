// Package store описує збереження вузла на диск. Реалізації: симульований диск
// (internal/sim), згодом bbolt (STORE-1).
package store

import "github.com/KolyaSotnichenko/holdfast/internal/core"

// Record це одна операція простору.
type Record struct {
	Space core.ID
	ID    core.ID
	Raw   []byte
}

// Batch це зміни, які записуються атомарно: спершу Drop, потім Put, потім Done.
type Batch struct {
	Drop []core.ID // простори, які треба видалити повністю
	Put  []Record  // батьки перед дітьми
	Done []core.ID // власні операції клієнта, які вже не треба надсилати (REP-6)
}

// Empty каже, що записувати нічого.
func (b *Batch) Empty() bool { return len(b.Drop)+len(b.Put)+len(b.Done) == 0 }

// Store зберігає операції. Методи викликають лише з циклу подій вузла.
type Store interface {
	// Commit записує пакет і викликає done із циклу подій вузла після fsync. До
	// цього моменту аварія може як зберегти пакет, так і втратити, але тільки
	// цілим. Пакети стають тривкими в порядку викликів.
	Commit(b Batch, done func(error))
	// Get читає операцію з диска. Бачить лише те, що пройшло fsync.
	Get(space, id core.ID) ([]byte, bool)
	// Load повертає все, що пройшло fsync: операції в порядку запису й Done.
	Load() ([]Record, []core.ID, error)
}
