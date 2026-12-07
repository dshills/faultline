// Package shellwords splits a command line into words using POSIX shell
// quoting rules, without invoking a shell (SPEC.md §12.3 `--cmd`).
//
// Supported: blank (space, tab, newline) separation; single quotes (literal
// up to the next '); double quotes, inside which a backslash escapes only
// $ ` " \ and newline; a backslash outside quotes escapes the next
// character; backslash-newline is a line continuation (removed); an empty
// pair of double or single quotes produces an empty word. Not supported (taken literally): variable and
// command substitution, globbing, redirection, and other operators.
package shellwords

import (
	"errors"
	"strings"
)

// Errors returned by Split.
var (
	ErrUnterminatedSingle = errors.New("shellwords: unterminated single quote")
	ErrUnterminatedDouble = errors.New("shellwords: unterminated double quote")
	ErrTrailingBackslash  = errors.New("shellwords: trailing backslash")
)

// Split splits s into words. An empty or all-blank s yields no words.
func Split(s string) ([]string, error) {
	var (
		words []string
		cur   strings.Builder
		inTok bool // cur holds a word (possibly empty, e.g. from "")
	)
	flush := func() {
		if inTok {
			words = append(words, cur.String())
			cur.Reset()
			inTok = false
		}
	}
	rs := []rune(s)
	for i := 0; i < len(rs); i++ {
		r := rs[i]
		switch r {
		case ' ', '\t', '\n':
			flush()
		case '\\':
			if i+1 >= len(rs) {
				return nil, ErrTrailingBackslash
			}
			i++
			if rs[i] == '\n' {
				continue // line continuation
			}
			cur.WriteRune(rs[i])
			inTok = true
		case '\'':
			inTok = true
			j := i + 1
			for j < len(rs) && rs[j] != '\'' {
				j++
			}
			if j >= len(rs) {
				return nil, ErrUnterminatedSingle
			}
			cur.WriteString(string(rs[i+1 : j]))
			i = j
		case '"':
			inTok = true
			j := i + 1
			closed := false
			for ; j < len(rs); j++ {
				c := rs[j]
				if c == '"' {
					closed = true
					break
				}
				if c == '\\' && j+1 < len(rs) {
					switch n := rs[j+1]; n {
					case '$', '`', '"', '\\':
						cur.WriteRune(n)
						j++
						continue
					case '\n':
						j++
						continue
					}
				}
				cur.WriteRune(c)
			}
			if !closed {
				return nil, ErrUnterminatedDouble
			}
			i = j
		default:
			cur.WriteRune(r)
			inTok = true
		}
	}
	flush()
	return words, nil
}
