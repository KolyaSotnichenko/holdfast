package p2p

import (
	"bytes"
	"errors"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/libp2p/go-libp2p/core/peer"
	ma "github.com/multiformats/go-multiaddr"

	"github.com/KolyaSotnichenko/holdfast/internal/link"
	"github.com/KolyaSotnichenko/holdfast/internal/store"
)

const (
	bookPeers = 4096
	bookAddrs = 8 // на вузол (NET-5)
)

// book це адресна книга хостів (NET-5). Файл має по одній адресі з /p2p/ID у рядку.
type book struct {
	path string

	mu    sync.Mutex
	addrs map[peer.ID][]ma.Multiaddr // спершу найновіші
	dirty bool

	file sync.Mutex // один запис файлу за раз
}

func openBook(path string) (*book, error) {
	b := &book{path: path, addrs: map[peer.ID][]ma.Multiaddr{}}
	if path == "" {
		return b, nil
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return b, nil
	}
	if err != nil {
		return nil, err
	}
	for line := range strings.Lines(string(raw)) {
		// Зіпсований рядок пропускаємо: адресу можна дізнатися знову.
		if info, err := peer.AddrInfoFromString(strings.TrimSpace(line)); err == nil && len(b.addrs[info.ID]) < bookAddrs {
			b.addrs[info.ID] = append(b.addrs[info.ID], info.Addrs...)
		}
	}
	return b, nil
}

func (b *book) get(id peer.ID) []ma.Multiaddr {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.addrs[id])
}

// add ставить адреси на початок списку вузла.
func (b *book) add(id peer.ID, addrs ...ma.Multiaddr) {
	b.mu.Lock()
	defer b.mu.Unlock()
	old := b.addrs[id]
	if len(addrs) == 0 || old == nil && len(b.addrs) >= bookPeers {
		return
	}
	merged := slices.Clone(addrs)
	for _, a := range old {
		if !ma.Contains(merged, a) {
			merged = append(merged, a)
		}
	}
	merged = pick(merged)
	if len(merged) == len(old) && !slices.ContainsFunc(merged, func(a ma.Multiaddr) bool { return !ma.Contains(old, a) }) {
		return // усе вже відоме, порядок не міняємо, щоб не писати файл щоразу
	}
	b.addrs[id], b.dirty = merged, true
}

// pick обмежує кількість адрес, лишаючи по одній кожного виду (NET-5).
func pick(addrs []ma.Multiaddr) []ma.Multiaddr {
	return link.Pick(addrs, ma.Multiaddr.String, bookAddrs)
}

// save пише файл, якщо щось змінилося.
func (b *book) save() error {
	b.file.Lock()
	defer b.file.Unlock()
	b.mu.Lock()
	if !b.dirty || b.path == "" {
		b.mu.Unlock()
		return nil
	}
	b.dirty = false
	var out bytes.Buffer
	for _, id := range slices.Sorted(maps.Keys(b.addrs)) {
		full, err := peer.AddrInfoToP2pAddrs(&peer.AddrInfo{ID: id, Addrs: b.addrs[id]})
		if err != nil {
			continue
		}
		for _, a := range full {
			out.WriteString(a.String() + "\n")
		}
	}
	b.mu.Unlock()
	return store.WriteFile(b.path, out.Bytes())
}
