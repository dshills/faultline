package archtest

import (
	"fmt"
	"sort"
	"strings"
)

// RuntimeStdAllowed is the explicit allow-list of standard-library packages
// that the harness-side runtime packages (twinrt, twinrt/internal/...,
// twinrt/explore, twinrt/shrink, twinrt/conform) may import directly
// (SPEC.md §17; PLAN.md Phase 13 security check (b)). These packages are
// linked into every harness binary and process model-derived data, so none
// of them may reach the filesystem, processes, the network, or unsafe
// memory.
var RuntimeStdAllowed = map[string]bool{
	// PLAN.md Phase 13 (b) list.
	"bytes":           true,
	"context":         true,
	"crypto/sha256":   true,
	"embed":           true, // SourceFS (D4): read-only data compiled into the binary.
	"encoding/binary": true,
	"encoding/hex":    true,
	"encoding/json":   true,
	"errors":          true,
	"fmt":             true,
	"io/fs":           true, // SourceFS is an fs.FS over embedded data; grants no filesystem access.
	"iter":            true,
	"math":            true,
	"math/big":        true,
	"math/bits":       true,
	"slices":          true,
	"sort":            true,
	"strconv":         true,
	"strings":         true,
	"sync":            true,
	"sync/atomic":     true, // twinrt.AbortFlag only (checked separately).
	"time":            true,

	// Additions beyond the PLAN list, each needed by existing code and
	// none granting a capability by itself:
	//
	// io: twinrt/json.go compares decoder errors with the io.EOF sentinel;
	// twinrt/conform speaks the conformance protocol over an io.Reader and
	// io.Writer supplied by its caller (the conformance package owns the
	// actual pipes). The interfaces carry no capability of their own.
	"io": true,
	// bufio: twinrt/conform reads newline-delimited protocol records from
	// that caller-supplied io.Reader.
	"bufio": true,
	// runtime: twinrt/explore calls runtime.NumCPU() for the default
	// worker count. runtime/debug stays forbidden.
	"runtime": true,
}

// ConformanceStdExtra lists the standard-library packages the conformance
// package may import in addition to RuntimeStdAllowed. conformance is not
// part of the harness: it is a library linked into the user's own
// `go test` binary (SPEC.md §12.3), where it reads and writes the trace
// corpus under the package's testdata directory and reports through
// *testing.T. Its exceptions are therefore documented separately and the
// strict list above still governs everything under twinrt/.
var ConformanceStdExtra = map[string]bool{
	"crypto/rand":   true, // random seed when none is configured
	"os":            true, // corpus files under testdata/, module root lookup
	"path/filepath": true, // corpus paths
	"testing":       true, // the API takes *testing.T
}

// RuntimeStdForbidden must never appear in either list; the tests assert it
// so a later edit to the allow-lists cannot quietly admit them.
var RuntimeStdForbidden = []string{
	"net", "net/http", "os/exec", "plugin", "runtime/debug", "syscall", "unsafe",
}

// conformancePkg is the one runtime package with the wider allow-list.
const conformancePkg = Module + "/conformance"

// IsHarnessRuntime reports whether path is one of the strict-list runtime
// packages (twinrt and everything below it).
func IsHarnessRuntime(path string) bool {
	return path == Module+"/twinrt" || strings.HasPrefix(path, Module+"/twinrt/")
}

// CheckRuntimeStdImports returns one violation per direct standard-library
// import of a runtime package (non-test files) that its allow-list does not
// contain. Packages that are not runtime packages are ignored; module
// imports are covered by CheckRuntimeDeps.
func CheckRuntimeStdImports(pkgs []Package, standard func(string) bool) []string {
	var bad []string
	for _, p := range pkgs {
		strict := IsHarnessRuntime(p.ImportPath)
		if !strict && p.ImportPath != conformancePkg {
			continue
		}
		for _, imp := range p.Imports {
			if !standard(imp) || RuntimeStdAllowed[imp] {
				continue
			}
			if !strict && ConformanceStdExtra[imp] && !isForbidden(imp) {
				continue
			}
			bad = append(bad, fmt.Sprintf("%s imports %s, which is not in its standard-library allow-list (internal/archtest/runtime_allow.go)", p.ImportPath, imp))
		}
	}
	sort.Strings(bad)
	return bad
}

func isForbidden(path string) bool {
	for _, f := range RuntimeStdForbidden {
		if path == f {
			return true
		}
	}
	return false
}
