//go:build !js

package store

import (
	"encoding/binary"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"sync"
	"time"

	"go.etcd.io/bbolt"
	berrors "go.etcd.io/bbolt/errors"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
)

var (
	// ErrInUse: базу вже відкрив інший процес.
	ErrInUse = errors.New("store: database is used by another process")
	// ErrCorrupt: вміст бази не відповідає своїм ідентифікаторам.
	ErrCorrupt = errors.New("store: database is corrupt")
)

// Відра бази. Кожен простір має по одному вкладеному відру в spaces (номер запису і
// операція) та index (OpID і номер запису).
var (
	bucketSpaces = []byte("spaces")
	bucketIndex  = []byte("index")
	bucketDone   = []byte("done")
)

// Bolt зберігає операції у файлі bbolt (STORE-1).
type Bolt struct {
	db   *bbolt.DB
	post func(func())

	mu      sync.Mutex
	wake    *sync.Cond
	queue   []job
	closing bool
	stopped chan struct{}
}

type job struct {
	batch Batch
	done  func(error)

	flushed chan<- struct{} // якщо задано, записувати нічого
}

// OpenBolt відкриває або створює базу. post має виконати функцію в циклі подій
// вузла.
func OpenBolt(path string, post func(func())) (*Bolt, error) {
	db, err := bbolt.Open(path, 0o600, &bbolt.Options{Timeout: time.Second, FreelistType: bbolt.FreelistMapType})
	if errors.Is(err, berrors.ErrTimeout) {
		return nil, fmt.Errorf("%w: %s", ErrInUse, path)
	}
	if err != nil {
		return nil, fmt.Errorf("store: open %s: %w", path, err)
	}
	err = db.Update(func(tx *bbolt.Tx) error {
		for _, name := range [][]byte{bucketSpaces, bucketIndex, bucketDone} {
			if _, err := tx.CreateBucketIfNotExists(name); err != nil {
				return err
			}
		}
		return nil
	})
	if err == nil {
		// Без цього після вимкнення живлення міг би зникнути сам новий файл.
		err = SyncDir(filepath.Dir(path))
	}
	if err != nil {
		db.Close()
		return nil, fmt.Errorf("store: open %s: %w", path, err)
	}
	b := &Bolt{db: db, post: post, stopped: make(chan struct{})}
	b.wake = sync.NewCond(&b.mu)
	go b.write()
	return b, nil
}

// Commit реалізує Store. Не чекає на диск.
func (b *Bolt) Commit(batch Batch, done func(error)) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.queue = append(b.queue, job{batch: batch, done: done})
	b.wake.Signal()
}

// write записує пакети по одному, щоб вони ставали тривкими в порядку викликів.
func (b *Bolt) write() {
	defer close(b.stopped)
	for {
		b.mu.Lock()
		for len(b.queue) == 0 && !b.closing {
			b.wake.Wait()
		}
		if len(b.queue) == 0 {
			b.mu.Unlock()
			return
		}
		j := b.queue[0]
		b.queue = b.queue[1:]
		b.mu.Unlock()
		if j.flushed != nil {
			close(j.flushed)
			continue
		}
		// Update повертається після fsync даних і метасторінки.
		err := b.db.Update(func(tx *bbolt.Tx) error { return apply(tx, &j.batch) })
		b.post(func() { j.done(err) })
	}
}

func apply(tx *bbolt.Tx, batch *Batch) error {
	spaces, index, done := tx.Bucket(bucketSpaces), tx.Bucket(bucketIndex), tx.Bucket(bucketDone)
	for _, id := range batch.Drop {
		for _, parent := range []*bbolt.Bucket{spaces, index} {
			if err := parent.DeleteBucket(id[:]); err != nil && !errors.Is(err, berrors.ErrBucketNotFound) {
				return err
			}
		}
	}
	for _, r := range batch.Put {
		ops, err := spaces.CreateBucketIfNotExists(r.Space[:])
		if err != nil {
			return err
		}
		ids, err := index.CreateBucketIfNotExists(r.Space[:])
		if err != nil {
			return err
		}
		if ids.Get(r.ID[:]) != nil {
			continue
		}
		n, err := ops.NextSequence()
		if err != nil {
			return err
		}
		ops.FillPercent = 0.95 // ключі лише зростають
		key := binary.BigEndian.AppendUint64(nil, n)
		if err := ops.Put(key, r.Raw); err != nil {
			return err
		}
		if err := ids.Put(r.ID[:], key); err != nil {
			return err
		}
	}
	for _, id := range batch.Done {
		if err := done.Put(id[:], []byte{}); err != nil {
			return err
		}
	}
	return nil
}

// Get реалізує Store. Транзакція читання бачить лише те, що вже пройшло fsync.
func (b *Bolt) Get(space, id core.ID) (raw []byte, ok bool) {
	b.db.View(func(tx *bbolt.Tx) error {
		ids := tx.Bucket(bucketIndex).Bucket(space[:])
		if ids == nil {
			return nil
		}
		if key := ids.Get(id[:]); key != nil {
			raw = slices.Clone(tx.Bucket(bucketSpaces).Bucket(space[:]).Get(key))
			ok = raw != nil
		}
		return nil
	})
	return raw, ok
}

// Load реалізує Store.
func (b *Bolt) Load() (records []Record, done []core.ID, err error) {
	err = b.db.View(func(tx *bbolt.Tx) error {
		spaces := tx.Bucket(bucketSpaces)
		err := spaces.ForEachBucket(func(name []byte) error {
			space := core.ID(name)
			return spaces.Bucket(name).ForEach(func(_, raw []byte) error {
				raw = slices.Clone(raw)
				id := core.IDOf(raw)
				if tx.Bucket(bucketIndex).Bucket(name).Get(id[:]) == nil {
					return fmt.Errorf("%w: unknown operation in space %s", ErrCorrupt, space)
				}
				records = append(records, Record{Space: space, ID: id, Raw: raw})
				return nil
			})
		})
		if err != nil {
			return err
		}
		return tx.Bucket(bucketDone).ForEach(func(id, _ []byte) error {
			done = append(done, core.ID(id))
			return nil
		})
	})
	return records, done, err
}

// Check перевіряє внутрішню цілість файлу.
func (b *Bolt) Check() error {
	return b.db.View(func(tx *bbolt.Tx) error {
		var errs []error
		for err := range tx.Check() {
			errs = append(errs, err)
		}
		return errors.Join(errs...)
	})
}

// Close дописує чергу й закриває файл.
func (b *Bolt) Close() error {
	b.mu.Lock()
	b.closing = true
	b.wake.Signal()
	b.mu.Unlock()
	<-b.stopped
	return b.db.Close()
}

// Flush закриває done, коли записано все, що було в черзі. Не залежить від циклу
// подій, тому на done можна чекати й у ньому.
func (b *Bolt) Flush(done chan<- struct{}) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.queue = append(b.queue, job{flushed: done})
	b.wake.Signal()
}
