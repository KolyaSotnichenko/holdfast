// Package node збирає справжній вузол: логіку replica, базу на диску, мережу libp2p і
// годинник ОС. Хост і клієнт є різними вузлами з різними теками.
package node

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	gosync "sync"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/net"
	"github.com/KolyaSotnichenko/holdfast/internal/net/p2p"
	"github.com/KolyaSotnichenko/holdfast/internal/replica"
	"github.com/KolyaSotnichenko/holdfast/internal/rules"
	"github.com/KolyaSotnichenko/holdfast/internal/store"
	"github.com/KolyaSotnichenko/holdfast/internal/sync"
)

// ErrClosed: вузол уже зупинено.
var ErrClosed = errors.New("node: closed")

// Options це налаштування вузла.
type Options struct {
	Dir       string // тека саме цього вузла
	Replica   replica.Config
	Listen    []string // лише для хоста
	Announce  []string
	Bootstrap []string
	// Key це ключ хоста, якщо його береже хтось інший, наприклад сховище ОС (GUI-2). Без нього
	// ключ лежить у теці вузла.
	Key ed25519.PrivateKey
	// Embedded: хост працює всередині застосунку, який керує ним сам, тож сокета команд немає.
	Embedded bool
	PortMap  bool // просити роутер відкрити порт (GUI-10)
	Logf     func(format string, args ...any)
}

// Файли в теці вузла.
const (
	fileNodeKey  = "node.key"
	fileUserKey  = "user.key"
	fileData     = "data.db"
	fileBook     = "addrs"
	fileConsents = "consents"
	fileSocket   = "control.sock"
	fileToken    = "control.token"
)

// Files це назви всіх файлів, які вузол може створити у своїй теці. Потрібні для
// видалення (OPS-3).
func Files() []string {
	files := []string{fileNodeKey, fileUserKey, fileData, fileBook, fileConsents, fileSocket, fileToken}
	for _, f := range files[:len(files):len(files)] {
		files = append(files, f+store.TempSuffix)
	}
	return files
}

// InUse каже, чи працює зараз вузол із цією текою.
func InUse(dir string) (bool, error) { return store.InUse(filepath.Join(dir, fileData)) }

type process interface {
	Handle(from net.NodeID, raw []byte)
	Start()
}

// base це спільна частина хоста й клієнта.
type base struct {
	opts  Options
	loop  *loop
	store *store.Bolt
	net   *p2p.Transport
	rules *rules.Engine

	running bool
	closing gosync.Once

	// Поля нижче належать циклу подій.
	proc   process
	life   int // номер запуску логіки: таймери й записи минулих запусків ігноруються
	err    error
	failed chan struct{} // закрито після помилки диска (STORE-4)
}

func (b *base) open(key ed25519.PrivateKey) (err error) {
	if b.opts.Logf == nil {
		b.opts.Logf = func(string, ...any) {}
	}
	b.loop = newLoop()
	b.rules = rules.New()
	b.failed = make(chan struct{})
	if b.store, err = store.OpenBolt(filepath.Join(b.opts.Dir, fileData), func(f func()) {
		// Не чекаємо: цикл сам може чекати на запис (watchClock). Порядок не
		// важливий, бо Committer веде лише один запис за раз.
		go b.loop.post(f)
	}); err != nil {
		return err
	}
	b.net, err = p2p.New(p2p.Config{Key: key, Listen: b.opts.Listen, Announce: b.opts.Announce,
		Bootstrap: b.opts.Bootstrap, PortMap: b.opts.PortMap, BookPath: filepath.Join(b.opts.Dir, fileBook), Logf: b.opts.Logf},
		func(from net.NodeID, raw []byte) {
			b.loop.post(func() {
				if b.err == nil {
					b.proc.Handle(from, raw)
				}
			})
		})
	return err
}

// start запускає цикл подій. До цього моменту proc має бути готовий.
func (b *base) start() {
	b.loop.events <- b.proc.Start // черга ще порожня або має місце: читати нікому
	b.running = true
	go b.loop.run()
}

// Close зупиняє вузол. Усе, на що видано квитанції, вже на диску.
func (b *base) Close() (err error) {
	if b.loop == nil {
		return nil
	}
	b.closing.Do(func() {
		close(b.loop.quit)
		if b.running {
			<-b.loop.done
		}
		if b.net != nil {
			err = b.net.Close()
		}
		if b.store != nil {
			err = errors.Join(err, b.store.Close())
		}
		err = errors.Join(err, b.rules.Close())
	})
	return err
}

// Failed закривається, коли вузол зупинився через помилку диска. Причину каже Err.
func (b *base) Failed() <-chan struct{} { return b.failed }

// Err повертає причину зупинки. Викликати після Failed.
func (b *base) Err() error { return b.err }

// fail зупиняє роботу: стан диска невідомий (STORE-4). Лише з циклу подій.
func (b *base) fail(err error) {
	if b.err == nil {
		b.err = err
		close(b.failed)
	}
}

// ListenOn повертає адреси всіх мереж для одного порту: QUIC, WebRTC для браузерів і TCP.
func ListenOn(port int) (addrs []string) {
	for _, ip := range []string{"/ip4/0.0.0.0", "/ip6/::"} {
		addrs = append(addrs, fmt.Sprintf("%s/udp/%d/quic-v1", ip, port), fmt.Sprintf("%s/udp/%d/webrtc-direct", ip, port),
			fmt.Sprintf("%s/tcp/%d", ip, port))
	}
	return addrs
}

// DefaultPort це типовий порт хоста.
const DefaultPort = 4717

// Public каже, чи має вузол адресу, видиму з інтернету.
func (b *base) Public() bool { return b.net.Public() }

// Addrs повертає власні адреси вузла.
func (b *base) Addrs() []string { return b.net.Addrs() }

// newEnv починає новий запуск логіки.
func (b *base) newEnv() sync.Env {
	b.life++
	e := env{b, b.life}
	return sync.Env{Net: e, Clock: e, Store: e, Rand: rand.Reader, Rules: b.rules}
}

// env це все, що бачить один запуск логіки.
type env struct {
	b    *base
	life int
}

func (e env) alive() bool { return e.b.life == e.life && e.b.err == nil }

func (e env) Now() time.Time { return time.Now() }

func (e env) After(d time.Duration, f func()) {
	time.AfterFunc(d, func() {
		e.b.loop.post(func() {
			if e.alive() {
				f()
			}
		})
	})
}

func (e env) Send(to net.NodeID, p net.Protocol, raw []byte) {
	if e.alive() {
		e.b.net.Send(to, p, raw)
	}
}

func (e env) Commit(batch store.Batch, done func(error)) {
	e.b.store.Commit(batch, func(err error) {
		if err != nil && e.life != e.b.life {
			e.b.fail(err) // минулий запуск уже нікому не скаже
		}
		if e.alive() {
			done(err)
		}
	})
}

func (e env) Get(space, id core.ID) ([]byte, bool)     { return e.b.store.Get(space, id) }
func (e env) Load() ([]store.Record, []core.ID, error) { return e.b.store.Load() }

// loadKey читає ключ або, якщо create, створює новий. У файлі 32 байти seed у hex.
func loadKey(path string, create bool) (ed25519.PrivateKey, error) {
	raw, err := os.ReadFile(path)
	switch {
	case err == nil:
		seed, err := hex.DecodeString(strings.TrimSpace(string(raw)))
		if err != nil || len(seed) != ed25519.SeedSize {
			return nil, fmt.Errorf("node: %s is not a key file", path)
		}
		return ed25519.NewKeyFromSeed(seed), nil
	case !errors.Is(err, fs.ErrNotExist) || !create:
		return nil, err
	}
	_, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		return nil, err
	}
	return key, store.WriteFile(path, []byte(hex.EncodeToString(key.Seed())+"\n"))
}

// prepareDir створює теку вузла й каже, чи вона нова. Нова та, у якій ще немає бази:
// база з'являється останньою.
func prepareDir(dir string) (fresh bool, err error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, err
	}
	_, err = os.Stat(filepath.Join(dir, fileData))
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	return false, err
}
