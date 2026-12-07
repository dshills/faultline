package ir

import "strings"

// Expr is an unparsed IR expression or statement block (guard, effect,
// invariant, terminal, on_restart, init literal). Text has trailing
// whitespace removed, so `|` and `|-` block scalars load identically.
type Expr struct {
	Text string
	// Pos is the file position of the first character of Text.
	Pos Pos

	// block is true when Text came from a YAML block scalar; its lines start
	// at Pos.Line and are indented by Pos.Col-1 columns in the file.
	block bool
	// posMap, when set, gives the file position of each byte of Text (plus
	// one entry for the end); it is used for scalars containing escapes.
	posMap []Pos
}

// PosAt maps a 1-based (line, col) position within Text, col counted in
// bytes, to a file position. Positions inside block scalars and JSON strings
// (including escapes) map exactly; for other flow scalars spanning several
// lines, lines after the first map to the start of the scalar. Unknown
// positions map to Pos.
func (e Expr) PosAt(line, col int) Pos {
	if !e.Pos.IsValid() || line < 1 || col < 1 {
		return e.Pos
	}
	if e.posMap != nil {
		off := 0
		for l := 1; l < line; l++ {
			i := strings.IndexByte(e.Text[off:], '\n')
			if i < 0 {
				return e.Pos
			}
			off += i + 1
		}
		off += col - 1
		if off >= len(e.posMap) {
			return e.posMap[len(e.posMap)-1]
		}
		return e.posMap[off]
	}
	if line == 1 {
		return Pos{Line: e.Pos.Line, Col: e.Pos.Col + col - 1}
	}
	if e.block {
		return Pos{Line: e.Pos.Line + line - 1, Col: e.Pos.Col + col - 1}
	}
	return e.Pos
}
