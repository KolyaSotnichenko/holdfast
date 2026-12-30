// Package site це формат сайтів (розділ 19 SPEC). Сайт є застосунком: для хостів його
// файли це звичайні операції data.
package site

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/KolyaSotnichenko/holdfast/internal/cbor"
	"github.com/KolyaSotnichenko/holdfast/internal/core"
)

const (
	PartSize = 240 << 10 // байтів файлу в одній операції (SITE-2)
	MaxFiles = 2000      // файлів у версії
	MaxBytes = 32 << 20  // байтів у всіх файлах версії
	maxPath  = 512
	maxType  = 128

	format = 1
)

// ErrSite: сайт порушує межі або формат (SITE-5).
var ErrSite = errors.New("site: bad site")

// Source це файл, який публікують.
type Source struct {
	Path, Type string
	Data       []byte
}

// File це файл опублікованої версії.
type File struct {
	Path, Type string
	Parts      []core.ID
	Size       int
}

// Version це одна версія сайту. ID це операція, яка її описує.
type Version struct {
	ID    core.ID
	Files []File
}

func checkPath(p string) error {
	if len(p) > maxPath || !utf8.ValidString(p) || strings.ContainsRune(p, '\\') || strings.ContainsFunc(p, unicode.IsControl) {
		return fmt.Errorf("%w: path %q", ErrSite, p)
	}
	for part := range strings.SplitSeq(p, "/") {
		if part == "" || part == "." || part == ".." {
			return fmt.Errorf("%w: path %q", ErrSite, p)
		}
	}
	return nil
}

func encodePart(data []byte) []byte {
	return cbor.AppendBytes(cbor.AppendText(cbor.AppendHead(nil, cbor.MajorMap, 1), "part"), data)
}

func decodePart(raw []byte) ([]byte, error) {
	r := cbor.NewReader(raw)
	if n := r.Head(cbor.MajorMap); r.Err() == nil && n != 1 {
		r.Malformed("%d fields", n)
	}
	r.Key("part")
	data := r.Bytes()
	return data, r.Done()
}

func encodeVersion(files []File) []byte {
	b := cbor.AppendHead(nil, cbor.MajorMap, 2)
	b = cbor.AppendHead(cbor.AppendText(b, "site"), cbor.MajorUint, format)
	b = cbor.AppendHead(cbor.AppendText(b, "files"), cbor.MajorArray, uint64(len(files)))
	for _, f := range files {
		b = cbor.AppendHead(b, cbor.MajorMap, 3)
		b = cbor.AppendText(cbor.AppendText(b, "path"), f.Path)
		b = cbor.AppendText(cbor.AppendText(b, "type"), f.Type)
		b = cbor.AppendHead(cbor.AppendText(b, "parts"), cbor.MajorArray, uint64(len(f.Parts)))
		for _, id := range f.Parts {
			b = cbor.AppendBytes(b, id[:])
		}
	}
	return b
}

func decodeVersion(raw []byte) ([]File, error) {
	r := cbor.NewReader(raw)
	if n := r.Head(cbor.MajorMap); r.Err() == nil && n != 2 {
		r.Malformed("%d fields", n)
	}
	r.Key("site")
	if v := r.Head(cbor.MajorUint); r.Err() == nil && v != format {
		r.Malformed("version %d", v)
	}
	r.Key("files")
	n := r.Head(cbor.MajorArray)
	if r.Err() == nil && (n < 1 || n > MaxFiles) {
		r.Malformed("%d files", n)
	}
	var files []File
	for i := uint64(0); i < n && r.Err() == nil; i++ {
		var f File
		if n := r.Head(cbor.MajorMap); r.Err() == nil && n != 3 {
			r.Malformed("%d fields", n)
		}
		r.Key("path")
		f.Path = r.Text()
		r.Key("type")
		f.Type = r.Text()
		r.Key("parts")
		for n := r.Head(cbor.MajorArray); n > 0 && r.Err() == nil; n-- {
			var id core.ID
			r.Fixed(id[:])
			f.Parts = append(f.Parts, id)
		}
		if r.Err() != nil {
			break
		}
		if err := checkPath(f.Path); err != nil {
			r.Fail(err)
		} else if len(f.Type) > maxType || i > 0 && files[i-1].Path >= f.Path {
			r.Malformed("file %q", f.Path)
		}
		files = append(files, f)
	}
	if err := r.Done(); err != nil {
		return nil, err
	}
	return files, nil
}

// part повертає вміст частини або false, якщо такої частини в просторі немає.
func part(g *core.Graph, id core.ID) ([]byte, bool) {
	op := g.Get(id)
	if op == nil || op.Kind() != core.KindData {
		return nil, false
	}
	data, err := decodePart(op.Payload())
	return data, err == nil
}

// Latest повертає сайт за SITE-3 або nil, якщо жодної повної версії ще немає.
func Latest(g *core.Graph) *Version {
	for _, id := range slices.Backward(g.Effective()) {
		op := g.Get(id)
		if op.Kind() != core.KindData {
			continue
		}
		if files, err := decodeVersion(op.Payload()); err == nil && measure(g, files) {
			return &Version{ID: id, Files: files}
		}
	}
	return nil
}

// measure рахує розміри файлів. Повертає false, якщо якоїсь частини немає або сайт
// завеликий.
func measure(g *core.Graph, files []File) bool {
	sizes, total := map[core.ID]int{}, 0
	for i := range files {
		for _, id := range files[i].Parts {
			size, known := sizes[id]
			if !known {
				data, ok := part(g, id)
				if !ok {
					return false
				}
				size = len(data)
				sizes[id] = size
			}
			files[i].Size += size
			if total += size; total > MaxBytes {
				return false
			}
		}
	}
	return true
}

// Read збирає файл версії, яку повернув Latest.
func Read(g *core.Graph, f File) []byte {
	out := make([]byte, 0, f.Size)
	for _, id := range f.Parts {
		data, _ := part(g, id)
		out = append(out, data...)
	}
	return out
}

// Publish дописує в простір нову версію сайту: спершу частини, яких іще немає, потім
// саму версію. add створює операцію data поверх усіх відомих. Повертає false, якщо
// остання версія вже така сама.
func Publish(g *core.Graph, sources []Source, add func(payload []byte) (core.ID, error)) (changed bool, err error) {
	sources = slices.SortedFunc(slices.Values(sources), func(a, b Source) int { return strings.Compare(a.Path, b.Path) })
	if len(sources) == 0 || len(sources) > MaxFiles {
		return false, fmt.Errorf("%w: %d files, limit %d", ErrSite, len(sources), MaxFiles)
	}
	total := 0
	draft := make([]File, len(sources)) // щоб дізнатися розмір списку до першого запису
	for i, s := range sources {
		draft[i] = File{Path: s.Path, Type: s.Type, Parts: make([]core.ID, (len(s.Data)+PartSize-1)/PartSize)}
		if err := checkPath(s.Path); err != nil {
			return false, err
		}
		if len(s.Type) > maxType || !utf8.ValidString(s.Type) || i > 0 && sources[i-1].Path == s.Path {
			return false, fmt.Errorf("%w: file %q", ErrSite, s.Path)
		}
		if total += len(s.Data); total > MaxBytes {
			return false, fmt.Errorf("%w: more than %d bytes", ErrSite, MaxBytes)
		}
	}
	if n := len(encodeVersion(draft)); n > core.MaxPayload {
		return false, fmt.Errorf("%w: the list of files takes %d bytes, limit %d", ErrSite, n, core.MaxPayload)
	}

	have := map[[sha256.Size]byte]core.ID{}
	for _, id := range g.Since(0) {
		if op := g.Get(id); op.Kind() == core.KindData {
			have[sha256.Sum256(op.Payload())] = id
		}
	}
	files := make([]File, len(sources))
	for i, s := range sources {
		files[i] = File{Path: s.Path, Type: s.Type}
		for data := range slices.Chunk(s.Data, PartSize) {
			payload := encodePart(data)
			sum := sha256.Sum256(payload)
			id, ok := have[sum]
			if !ok {
				if id, err = add(payload); err != nil {
					return false, err
				}
				have[sum] = id
			}
			files[i].Parts = append(files[i].Parts, id)
		}
	}
	payload := encodeVersion(files)
	if v := Latest(g); v != nil && slices.Equal(encodeVersion(v.Files), payload) {
		return false, nil
	}
	_, err = add(payload)
	return true, err
}
