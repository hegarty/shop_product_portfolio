package portfolio_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// TestAcceptanceMatrix_ReferencesRealTests keeps docs/acceptance-matrix.md
// honest: every test it names must exist, and every test must be listed.
func TestAcceptanceMatrix_ReferencesRealTests(t *testing.T) {
	matrix, err := os.ReadFile("docs/acceptance-matrix.md")
	if err != nil {
		t.Fatal(err)
	}
	named := map[string]bool{}
	for _, m := range regexp.MustCompile("`(Test[A-Za-z0-9_]+)`").FindAllStringSubmatch(string(matrix), -1) {
		named[m[1]] = true
	}
	defined := map[string]bool{}
	re := regexp.MustCompile(`(?m)^func (Test[A-Za-z0-9_]+)\(`)
	err = filepath.WalkDir(".", func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(p, "_test.go") {
			return err
		}
		b, err := os.ReadFile(p)
		for _, m := range re.FindAllStringSubmatch(string(b), -1) {
			defined[m[1]] = true
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	for n := range named {
		if !defined[n] {
			t.Errorf("acceptance matrix names %s, which does not exist", n)
		}
	}
	for n := range defined {
		if n != "TestMain" && n != "TestAcceptanceMatrix_ReferencesRealTests" && !named[n] {
			t.Errorf("%s is not mapped in docs/acceptance-matrix.md", n)
		}
	}
}
