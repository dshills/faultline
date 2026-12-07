package expr

import (
	"cmp"
	"fmt"
	"slices"
	"strings"

	"github.com/dshills/faultline/internal/ir"
)

// Diagnostic IDs (SPEC.md §7). IDs produced by the IR loader (ir.Rule*)
// are passed through unchanged.
const (
	SafeParse      = "V-SAFE-1"
	SafeNode       = "V-SAFE-2"
	SafeCall       = "V-SAFE-3"
	SafeIdent      = "V-SAFE-4"
	TypeNames      = "V-TYPE-1"
	TypeResolve    = "V-TYPE-2"
	TypeCheck      = "V-TYPE-3"
	TypeWrite      = "V-TYPE-4"
	TypePlacement  = "V-TYPE-5"
	TypeReturn     = "V-TYPE-6"
	TypeFaults     = "V-TYPE-7"
	TypeObserve    = "V-TYPE-8"
	TypeBindings   = "V-TYPE-9"
	RefMissing     = "V-REF-1"
	RefRange       = "V-REF-2"
	RefSources     = "V-REF-3"
	WarnPartial    = "V-WARN-1"
	WarnUnread     = "V-WARN-2"
	WarnUnwritten  = "V-WARN-3"
	WarnConstInv   = "V-WARN-4"
	WarnStale      = "V-WARN-5"
	WarnGenSize    = "V-WARN-6"
	WarnFaultsRefs = "V-WARN-7"
)

// Severity of a diagnostic.
type Severity string

// Severities.
const (
	Error   Severity = "error"
	Warning Severity = "warning"
)

// Diagnostic is one validation finding. Line and Col are 1-based positions
// within the expression text for expression diagnostics (0 otherwise);
// File is the position in the IR file when known.
type Diagnostic struct {
	ID       string
	Severity Severity
	Path     string // IR path, e.g. "actions[3].effect"
	Line     int
	Col      int
	File     ir.Pos
	Msg      string
}

func (d Diagnostic) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s %s %s", d.Severity, d.ID, d.Path)
	if d.Line > 0 {
		fmt.Fprintf(&b, ":%d:%d", d.Line, d.Col)
	}
	if d.File.IsValid() {
		fmt.Fprintf(&b, " (line %d col %d)", d.File.Line, d.File.Col)
	}
	b.WriteString(": ")
	b.WriteString(d.Msg)
	return b.String()
}

// SortDiagnostics orders diagnostics by IR path, then line and column, then
// ID and message, for deterministic output.
func SortDiagnostics(ds []Diagnostic) {
	slices.SortStableFunc(ds, func(a, b Diagnostic) int {
		return cmp.Or(
			comparePaths(a.Path, b.Path),
			cmp.Compare(a.Line, b.Line),
			cmp.Compare(a.Col, b.Col),
			strings.Compare(a.ID, b.ID),
			strings.Compare(a.Msg, b.Msg),
		)
	})
}

// comparePaths compares IR paths with numeric indexes compared as numbers
// ("actions[2]" < "actions[10]").
func comparePaths(a, b string) int {
	for a != "" && b != "" {
		ai, bi := strings.IndexByte(a, '['), strings.IndexByte(b, '[')
		if ai < 0 || bi < 0 || a[:ai] != b[:bi] {
			return strings.Compare(a, b)
		}
		a, b = a[ai+1:], b[bi+1:]
		an, ar := leadingInt(a)
		bn, br := leadingInt(b)
		if c := cmp.Compare(an, bn); c != 0 {
			return c
		}
		a, b = ar, br
	}
	return strings.Compare(a, b)
}

func leadingInt(s string) (int, string) {
	n, i := 0, 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		n = n*10 + int(s[i]-'0')
		i++
	}
	return n, s[i:]
}

// HasErrors reports whether ds contains an error.
func HasErrors(ds []Diagnostic) bool {
	for _, d := range ds {
		if d.Severity == Error {
			return true
		}
	}
	return false
}
