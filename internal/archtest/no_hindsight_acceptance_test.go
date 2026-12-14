// Acceptance tests for memory-notes piece P5. Do not edit.
//
// Contract: docs/specs/memory-notes.md section 20.
//
// Run: go test ./internal/archtest -run TestNoHindsightImports

package archtest

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

const mnModule = "github.com/bouwerp/aiman"

// mnRepoRoot walks up from the test's directory to the module root.
func mnRepoRoot(t *testing.T) string {
	t.Helper()
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for {
		if b, err := os.ReadFile(filepath.Join(dir, "go.mod")); err == nil && strings.Contains(string(b), "module "+mnModule+"\n") {
			return dir
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			t.Fatal("module root not found")
		}
		dir = parent
	}
}

func mnGoFiles(t *testing.T, root string) []string {
	t.Helper()
	var files []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "vendor", "third_party", "node_modules", "testdata", "graphify-out":
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(path, ".go") {
			files = append(files, path)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestNoHindsightImports(t *testing.T) {
	root := mnRepoRoot(t)
	banned := []string{mnModule + "/internal/memory", mnModule + "/internal/memoryjob"}
	retire := filepath.Join(root, "internal", "infra", "remotesvc", "retire_memory.go")
	fset := token.NewFileSet()
	for _, path := range mnGoFiles(t, root) {
		f, err := parser.ParseFile(fset, path, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Errorf("%s: %v", path, err)
			continue
		}
		rel, _ := filepath.Rel(root, path)
		for _, imp := range f.Imports {
			p, _ := strconv.Unquote(imp.Path.Value)
			for _, b := range banned {
				if p == b || strings.HasPrefix(p, b+"/") {
					t.Errorf("%s imports %s", rel, p)
				}
			}
		}
		if strings.HasSuffix(path, "_test.go") || path == retire {
			continue
		}
		ast.Inspect(f, func(n ast.Node) bool {
			lit, ok := n.(*ast.BasicLit)
			if !ok || lit.Kind != token.STRING {
				return true
			}
			if strings.Contains(lit.Value, "aiman-memory") {
				t.Errorf("%s: string literal %s names aiman-memory outside retire_memory.go", fset.Position(lit.Pos()), lit.Value)
			}
			return true
		})
	}
}
