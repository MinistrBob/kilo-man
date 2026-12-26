package agentsession

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
)

// The ends of the boundary — the implementation of Kilo and the package of the assembly of the
// stores — and the assembly itself, as its path stands under cmd/kilo-man.
const (
	kiloSQLite = "github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/agentsession/kilosqlite"
	runner     = "github.com/MinistrBob/kilo-man/cmd/kilo-man/internal/runner"
	assembly   = "internal/runner/session_stores.go"
)

// TestThePackageImportsNoImplementation covers the fifth criterion by the example of
// TestTheAdapterHasNoWayToTagOrToRelease: no source of the package — the tests aside — imports
// kilosqlite or runner. This package is the representation, the interface, the registry, the
// lines and the text view; an implementation is imported by the assembly of the stores alone,
// and the assembly lives outside the package because it cannot import what it would be imported
// by.
func TestThePackageImportsNoImplementation(t *testing.T) {
	names := sources(t, ".", false)
	if len(names) == 0 {
		t.Fatalf("исходников пакета прочитано 0; want хотя бы один: проверка не должна молчать")
	}
	for _, name := range names {
		for _, path := range imports(t, name) {
			if path == kiloSQLite || path == runner {
				t.Errorf("%s импортирует %s; want пакет без реализации и без сборки: реализацию импортирует "+
					"одна сборка", name, path)
			}
		}
	}
}

// TestTheImplementationIsImportedByTheAssemblyAlone covers the second half of the fifth
// criterion: in all the sources of the program the implementation of Kilo is imported by the
// assembly of the stores alone. A command, the executor or another package that imported it
// would know the place and the format of Kilo. The tests import it freely.
func TestTheImplementationIsImportedByTheAssemblyAlone(t *testing.T) {
	names := sources(t, "../..", true)
	var importers []string
	for _, name := range names {
		for _, path := range imports(t, filepath.Join("../..", name)) {
			if path == kiloSQLite {
				importers = append(importers, filepath.ToSlash(name))
			}
		}
	}
	if len(names) == 0 {
		t.Fatalf("исходников программы прочитано 0; want хотя бы один: проверка не должна молчать")
	}
	if want := []string{assembly}; !reflect.DeepEqual(importers, want) {
		t.Errorf("реализацию kilosqlite импортируют %q; want ровно сборка %q: исполнителю и команде реализация "+
			"недоступна напрямую", importers, want)
	}
}

// sources returns the Go sources of dir — of the directory alone or, with deep, of the
// directories under it too —, the tests aside, as the paths relative to dir with the slash.
func sources(t *testing.T, dir string, deep bool) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		name := entry.Name()
		switch {
		case entry.IsDir():
			if deep {
				for _, under := range sources(t, filepath.Join(dir, name), true) {
					names = append(names, name+"/"+under)
				}
			}
		case strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go"):
			names = append(names, name)
		}
	}
	return names
}

// imports returns the paths of the imports of the source.
func imports(t *testing.T, path string) []string {
	t.Helper()
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
	if err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, spec := range file.Imports {
		path, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			t.Fatal(err)
		}
		paths = append(paths, path)
	}
	return paths
}
