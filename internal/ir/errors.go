package ir

import (
	"cmp"
	"fmt"
	"slices"
	"strings"
)

// Rule IDs attached to load errors that correspond to validator diagnostics
// (SPEC.md §7). Structural errors (syntax, unknown keys, wrong kinds) carry
// RuleSyntax.
const (
	RuleSyntax = "IR-SYNTAX"
	RuleName   = "V-TYPE-1"
	RuleType   = "V-TYPE-2"
	RuleRef    = "V-REF-2"
)

// Error is one positioned problem found while loading an IR.
type Error struct {
	File string // file name, when loaded from a path
	Path string // IR path, e.g. "actions[3].effect"
	Pos  Pos
	Rule string
	Msg  string
}

func (e *Error) Error() string {
	var b strings.Builder
	if e.File != "" {
		b.WriteString(e.File)
		b.WriteByte(':')
	}
	if e.Pos.IsValid() {
		fmt.Fprintf(&b, "%d:%d:", e.Pos.Line, e.Pos.Col)
	}
	if b.Len() > 0 {
		b.WriteByte(' ')
	}
	if e.Path != "" {
		b.WriteString(e.Path)
		b.WriteString(": ")
	}
	b.WriteString(e.Msg)
	if e.Rule != "" && e.Rule != RuleSyntax {
		fmt.Fprintf(&b, " [%s]", e.Rule)
	}
	return b.String()
}

// ErrorList is every error found in one load, sorted by position then path.
type ErrorList []*Error

func (l ErrorList) Error() string {
	parts := make([]string, len(l))
	for i, e := range l {
		parts[i] = e.Error()
	}
	return strings.Join(parts, "\n")
}

func (l ErrorList) sort() {
	slices.SortStableFunc(l, func(a, b *Error) int {
		return cmp.Or(
			cmp.Compare(a.Pos.Line, b.Pos.Line),
			cmp.Compare(a.Pos.Col, b.Pos.Col),
			strings.Compare(a.Path, b.Path),
		)
	})
}
