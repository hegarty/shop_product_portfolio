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
		if n != "TestMain" && !named[n] {
			t.Errorf("%s is not mapped in docs/acceptance-matrix.md", n)
		}
	}
}

// TestCI_MatchesMakeVerify: the required CI job runs the same test command
// as `make verify`, so "the one command" and CI cannot drift apart.
func TestCI_MatchesMakeVerify(t *testing.T) {
	mk, err := os.ReadFile("Makefile")
	if err != nil {
		t.Fatal(err)
	}
	ci, err := os.ReadFile(".github/workflows/ci.yml")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?m)^\tgo test (.+)$`).FindStringSubmatch(string(mk))
	if m == nil {
		t.Fatal("no go test line in the verify target")
	}
	want := "run: go test " + m[1]
	if !strings.Contains(string(ci), want) {
		t.Fatalf("ci.yml must contain %q (from make verify)", want)
	}
	for _, step := range []string{"make fmt-check vet", "go build ./..."} {
		if !strings.Contains(string(ci), step) {
			t.Errorf("ci.yml is missing %q", step)
		}
	}
}

// The manifests set runAsNonRoot, which the kubelet can only verify for a
// numeric UID: a named USER (e.g. "nonroot") fails every pod with
// CreateContainerConfigError, as the first deploy did on 2026-12-08.
func TestDockerfile_NumericUser(t *testing.T) {
	b, err := os.ReadFile("Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	var users []string
	for _, line := range strings.Split(string(b), "\n") {
		if f := strings.Fields(line); len(f) == 2 && strings.EqualFold(f[0], "USER") {
			users = append(users, f[1])
		}
	}
	if len(users) == 0 {
		t.Fatal("Dockerfile sets no USER; the image would run as root")
	}
	last := users[len(users)-1]
	if !regexp.MustCompile(`^[1-9][0-9]*(:[1-9][0-9]*)?$`).MatchString(last) {
		t.Fatalf("final USER %q must be a numeric non-zero UID[:GID] so runAsNonRoot can verify it", last)
	}
}

// TestADRs_IndexedWithStatus: every ADR is linked from docs/adr/README.md
// and says where it stands on a **Status:** line, so a decision cannot be
// added or left half-recorded without anyone seeing it in the index.
func TestADRs_IndexedWithStatus(t *testing.T) {
	index, err := os.ReadFile("docs/adr/README.md")
	if err != nil {
		t.Fatal(err)
	}
	files, err := filepath.Glob("docs/adr/[0-9][0-9][0-9][0-9]-*.md")
	if err != nil || len(files) == 0 {
		t.Fatalf("no ADRs found: %v", err)
	}
	for _, f := range files {
		name := filepath.Base(f)
		if !strings.Contains(string(index), "]("+name+")") {
			t.Errorf("%s is not linked from docs/adr/README.md", name)
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if !regexp.MustCompile(`(?m)^\*\*Status:\*\* (Proposed|Accepted|Superseded)`).Match(b) {
			t.Errorf("%s has no **Status:** line starting Proposed, Accepted or Superseded", name)
		}
	}
}
