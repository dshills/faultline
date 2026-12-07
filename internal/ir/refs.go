package ir

import (
	"fmt"
	"strconv"
	"strings"
)

// Ref is a source reference `<FILE>:<line>` or `<FILE>:<start>-<end>`
// (§6.11). File is kept as written. Lines are 1-based and inclusive; for a single line Start == End.
type Ref struct {
	File  string
	Start int
	End   int
	Pos   Pos
}

// ParseRef parses a reference. FILE is a basename (SPEC.md) or a relative
// slash-separated path (specs/SPEC.md) without colons, whitespace,
// backslashes, or empty/"."/".." segments; which file it names is decided by
// the validator. Line numbers are plain decimal, ≥ 1, and end ≥ start.
func ParseRef(s string) (Ref, error) {
	i := strings.LastIndexByte(s, ':')
	if i <= 0 {
		return Ref{}, fmt.Errorf("malformed reference %q: want FILE:line or FILE:start-end", s)
	}
	file, lines := s[:i], s[i+1:]
	if strings.ContainsAny(file, ":\\ \t\r\n") || strings.HasPrefix(file, "/") {
		return Ref{}, fmt.Errorf("malformed reference %q: file must be a relative path such as SPEC.md or specs/SPEC.md", s)
	}
	for _, seg := range strings.Split(file, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return Ref{}, fmt.Errorf("malformed reference %q: file path must not contain empty, \".\", or \"..\" segments", s)
		}
	}
	startText, endText, isRange := strings.Cut(lines, "-")
	start, err := parseLine(startText)
	if err != nil {
		return Ref{}, fmt.Errorf("malformed reference %q: %w", s, err)
	}
	end := start
	if isRange {
		end, err = parseLine(endText)
		if err != nil {
			return Ref{}, fmt.Errorf("malformed reference %q: %w", s, err)
		}
		if end < start {
			return Ref{}, fmt.Errorf("malformed reference %q: end line %d before start line %d", s, end, start)
		}
	}
	return Ref{File: file, Start: start, End: end}, nil
}

func parseLine(s string) (int, error) {
	if !isDecimal(s) {
		return 0, fmt.Errorf("line %q is not a plain decimal number", s)
	}
	n, err := strconv.Atoi(s)
	if err != nil || n < 1 {
		return 0, fmt.Errorf("line %q out of range", s)
	}
	return n, nil
}

// String renders the reference canonically ("SPEC.md:5", "SPEC.md:5-9").
func (r Ref) String() string {
	if r.End == r.Start {
		return fmt.Sprintf("%s:%d", r.File, r.Start)
	}
	return fmt.Sprintf("%s:%d-%d", r.File, r.Start, r.End)
}
