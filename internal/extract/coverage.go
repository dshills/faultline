package extract

import (
	"regexp"
	"strings"

	"github.com/dshills/faultline/internal/ir"
)

// normative matches the §14.4 normative words (case-insensitive, whole
// words).
var normative = regexp.MustCompile(`(?i)\b(must|shall|never|always|only|exactly|at\s+most|at\s+least)\b`)

// heading matches an ATX heading: up to three spaces of indentation, 1–6
// '#', then whitespace or end of line.
var heading = regexp.MustCompile(`^ {0,3}(#{1,6})(?:[ \t]+|$)`)

// setext matches a setext underline (=== or ---) with up to three spaces of
// indentation.
var setext = regexp.MustCompile(`^ {0,3}(=+|-+)[ \t]*$`)

// blockStart matches the start of a list item or block quote.
var blockStart = regexp.MustCompile(`^ {0,3}([-*+]|\d{1,9}[.)])([ \t]|$)|^ {0,3}>`)

// fenceOpen matches an opening code fence: up to three spaces, then three or
// more backticks or tildes.
var fenceOpen = regexp.MustCompile("^ {0,3}(`{3,}|~{3,})")

// Section is a Markdown heading section of a document: lines Start..End
// (1-based, inclusive), Start being the heading line.
type Section struct {
	Heading string `json:"heading"`
	Start   int    `json:"start"`
	End     int    `json:"end"`
}

// Sections splits a Markdown document at ATX and setext headings outside
// fenced code blocks. Lines before the first heading form no section.
func Sections(data []byte) []Section {
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	var out []Section
	start := func(i int, title string) {
		if n := len(out); n > 0 {
			out[n-1].End = i
		}
		out = append(out, Section{Heading: title, Start: i + 1})
	}
	fence := ""     // the open fence's run of backticks or tildes
	paraStart := -1 // first line of the current paragraph, or -1
	for i, l := range lines {
		if fence != "" {
			t := strings.TrimLeft(l, " ")
			if len(l)-len(t) <= 3 && strings.HasPrefix(t, fence) && strings.Trim(t, fence[:1]+" \t") == "" {
				fence = ""
			}
			continue
		}
		if m := fenceOpen.FindStringSubmatch(l); m != nil {
			// A backtick fence's info string may not contain a backtick.
			if m[1][0] != '`' || !strings.Contains(l[len(m[0]):], "`") {
				fence, paraStart = m[1], -1
				continue
			}
		}
		if m := heading.FindStringSubmatch(l); m != nil {
			title := strings.TrimSpace(l[len(m[0]):])
			title = strings.TrimSpace(strings.TrimRight(title, "#"))
			start(i, title)
			paraStart = -1
			continue
		}
		if strings.TrimSpace(l) == "" {
			paraStart = -1
			continue
		}
		// Setext: the underline turns the whole paragraph above it into a
		// heading that starts at the paragraph's first line.
		if paraStart >= 0 && setext.MatchString(l) {
			parts := make([]string, 0, i-paraStart)
			for _, p := range lines[paraStart:i] {
				parts = append(parts, strings.TrimSpace(p))
			}
			start(paraStart, strings.Join(parts, " "))
			paraStart = -1
			continue
		}
		// Only plain paragraph lines can start a setext heading; list items
		// and block quotes cannot (a "---" after them is a thematic break).
		if paraStart < 0 && len(l)-len(strings.TrimLeft(l, " ")) <= 3 && !blockStart.MatchString(l) {
			paraStart = i
		}
	}
	if n := len(out); n > 0 {
		out[n-1].End = len(lines)
	}
	return out
}

// Uncovered returns the sections of doc (named exactly docName in refs;
// see ResolveDoc for normalizing ref names first) that
// contain a normative word and that no ref in refs intersects (§14.4).
func Uncovered(docName string, data []byte, refs []ir.Ref) []Section {
	lines := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	var out []Section
	for _, s := range Sections(data) {
		body := strings.Join(lines[s.Start-1:s.End], "\n")
		if !normative.MatchString(body) {
			continue
		}
		covered := false
		for _, r := range refs {
			if r.File != docName {
				continue
			}
			end := r.End
			if end == 0 {
				end = r.Start
			}
			if r.Start <= s.End && end >= s.Start {
				covered = true
				break
			}
		}
		if !covered {
			out = append(out, s)
		}
	}
	return out
}

// ResolveDoc maps a ref's file to one of names: an exact match wins;
// otherwise the ref may name a document by a path suffix (or the document
// a suffix of the ref), but only when exactly one document matches that
// way. It returns -1 for no match or an ambiguous one.
func ResolveDoc(refFile string, names []string) int {
	for i, n := range names {
		if refFile == n {
			return i
		}
	}
	found := -1
	for i, n := range names {
		if strings.HasSuffix(refFile, "/"+n) || strings.HasSuffix(n, "/"+refFile) {
			if found >= 0 {
				return -1
			}
			found = i
		}
	}
	return found
}
