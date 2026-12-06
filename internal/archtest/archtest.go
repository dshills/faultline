// Package archtest enforces dependency rules for the runtime packages
// (twinrt/... and conformance): they may import only the standard library
// and other runtime packages (SPEC.md §3.1, §10.1).
package archtest

import (
	"fmt"
	"strings"
)

// Module is the Faultline module path.
const Module = "github.com/dshills/faultline"

// Package is the subset of `go list -json` output the checker needs.
type Package struct {
	ImportPath string
	Standard   bool
	Imports    []string
}

// RuntimeAllowed reports whether a non-standard package may be depended on by
// runtime packages.
func RuntimeAllowed(path string) bool {
	return path == Module+"/twinrt" ||
		strings.HasPrefix(path, Module+"/twinrt/") ||
		path == Module+"/conformance"
}

// CheckRuntimeDeps returns one violation per non-standard dependency of the
// runtime packages that is not itself a runtime package.
func CheckRuntimeDeps(deps []Package) []string {
	var bad []string
	for _, p := range deps {
		if p.Standard || RuntimeAllowed(p.ImportPath) {
			continue
		}
		bad = append(bad, fmt.Sprintf("runtime packages depend on forbidden package %s", p.ImportPath))
	}
	return bad
}
