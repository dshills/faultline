package archtest

import (
	"bytes"
	"encoding/json"
	"errors"
	"go/parser"
	"go/token"
	"io"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// listPackage is the subset of `go list -json` used by the import checks.
type listPackage struct {
	ImportPath string
	Dir        string
	Standard   bool
	GoFiles    []string
	Imports    []string
}

func goList(t *testing.T, args ...string) []listPackage {
	t.Helper()
	cmd := exec.Command("go", append([]string{"list", "-json"}, args...)...)
	cmd.Dir = "../.."
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			t.Fatalf("go list: %v\n%s", err, ee.Stderr)
		}
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(out))
	var pkgs []listPackage
	for {
		var p listPackage
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		pkgs = append(pkgs, p)
	}
	if len(pkgs) == 0 {
		t.Fatal("no packages listed")
	}
	return pkgs
}

// isStd treats any import path without a dot in its first element as
// standard library, which is how the go command classifies them.
func isStd(path string) bool {
	first, _, _ := strings.Cut(path, "/")
	return !strings.Contains(first, ".")
}

func TestAllowListsExcludeForbidden(t *testing.T) {
	for _, f := range RuntimeStdForbidden {
		if RuntimeStdAllowed[f] || ConformanceStdExtra[f] {
			t.Errorf("%s is forbidden but allow-listed", f)
		}
	}
}

func TestStdImportCheckerFixtures(t *testing.T) {
	pkgs := []Package{
		{ImportPath: Module + "/twinrt", Imports: []string{"fmt", "sync/atomic", Module + "/twinrt/internal/xxh3"}},
		{ImportPath: Module + "/twinrt/explore", Imports: []string{"runtime", "context"}},
		{ImportPath: Module + "/conformance", Imports: []string{"os", "testing", "path/filepath"}},
		{ImportPath: Module + "/internal/cli", Imports: []string{"os/exec", "net/http"}},
	}
	if v := CheckRuntimeStdImports(pkgs, isStd); len(v) != 0 {
		t.Fatalf("allowed fixture rejected: %v", v)
	}
	for _, tc := range []struct {
		pkg, imp string
	}{
		{Module + "/twinrt", "os"},
		{Module + "/twinrt/conform", "os/exec"},
		{Module + "/twinrt/internal/rng", "unsafe"},
		{Module + "/twinrt/shrink", "testing"}, // conformance-only exception
		{Module + "/conformance", "os/exec"},
		{Module + "/conformance", "net"},
		{Module + "/conformance", "syscall"},
		{Module + "/twinrt/explore", "runtime/debug"},
	} {
		bad := append(append([]Package(nil), pkgs...), Package{ImportPath: tc.pkg, Imports: []string{tc.imp}})
		if v := CheckRuntimeStdImports(bad, isStd); len(v) != 1 {
			t.Errorf("%s importing %s: violations %v, want 1", tc.pkg, tc.imp, v)
		}
	}
}

// TestRuntimeStdImports is PLAN.md Phase 13 security check (b) on the real
// packages: the direct (non-test) standard-library imports of twinrt/...
// and conformance come from their allow-lists.
func TestRuntimeStdImports(t *testing.T) {
	var pkgs []Package
	seen := map[string]bool{}
	for _, p := range goList(t, Module+"/twinrt/...", Module+"/conformance") {
		pkgs = append(pkgs, Package{ImportPath: p.ImportPath, Imports: p.Imports})
		seen[p.ImportPath] = true
	}
	for _, want := range []string{"/twinrt", "/twinrt/explore", "/twinrt/shrink", "/twinrt/conform", "/twinrt/internal/rng", "/twinrt/internal/xxh3", "/conformance"} {
		if !seen[Module+want] {
			t.Errorf("package %s not listed; the check would silently skip it", Module+want)
		}
	}
	for _, v := range CheckRuntimeStdImports(pkgs, isStd) {
		t.Error(v)
	}
}

// TestAtomicOnlyInAbortFlag: in the runtime packages linked into a harness,
// sync/atomic is imported only by the file that defines twinrt.AbortFlag
// (PLAN.md Phase 13 (a)). twinrt/internal/fakemodel is a test fixture; the
// test asserts no non-test package outside it imports it, so its use of
// sync/atomic never reaches a harness binary.
func TestAtomicOnlyInAbortFlag(t *testing.T) {
	const fixture = Module + "/twinrt/internal/fakemodel"
	for _, p := range goList(t, Module+"/...") {
		if p.ImportPath != fixture {
			for _, imp := range p.Imports {
				if imp == fixture {
					t.Errorf("%s imports the test fixture %s", p.ImportPath, fixture)
				}
			}
		}
		if !IsHarnessRuntime(p.ImportPath) || p.ImportPath == fixture {
			continue
		}
		for _, name := range p.GoFiles {
			path := filepath.Join(p.Dir, name)
			f, err := parser.ParseFile(token.NewFileSet(), path, nil, 0)
			if err != nil {
				t.Fatal(err)
			}
			atomic := false
			for _, im := range f.Imports {
				if im.Path.Value == strconv.Quote("sync/atomic") {
					atomic = true
				}
			}
			if !atomic {
				continue
			}
			definesAbortFlag := p.ImportPath == Module+"/twinrt" && f.Scope.Lookup("AbortFlag") != nil
			if !definesAbortFlag {
				t.Errorf("%s imports sync/atomic; only the file defining twinrt.AbortFlag may", path)
			}
		}
	}
}
