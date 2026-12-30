package core

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// Пакет не має торкатися мережі, диска, годинника й випадковості, тому його
// імпорти обмежено цим списком.
func TestCoreImportsArePure(t *testing.T) {
	allowed := []string{
		"container/heap", "crypto/ed25519", "crypto/hkdf", "crypto/sha256", "encoding/binary", "encoding/hex", "errors", "fmt", "maps", "slices", "strings", "unicode/utf8",
		"github.com/KolyaSotnichenko/holdfast/internal/cbor",
	}
	// cbor це теж частина ядра, тому діє те саме обмеження.
	for _, dir := range []string{".", "../cbor"} {
		checkImports(t, dir, allowed)
	}
}

func checkImports(t *testing.T, dir string, allowed []string) {
	t.Helper()
	files, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if !strings.HasSuffix(f.Name(), ".go") || strings.HasSuffix(f.Name(), "_test.go") {
			continue
		}
		parsed, err := parser.ParseFile(token.NewFileSet(), filepath.Join(dir, f.Name()), nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range parsed.Imports {
			if path, _ := strconv.Unquote(imp.Path.Value); !slices.Contains(allowed, path) {
				t.Errorf("%s/%s imports %s", dir, f.Name(), path)
			}
		}
	}
}
