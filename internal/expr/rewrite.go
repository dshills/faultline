package expr

import (
	"go/scanner"
	"go/token"
	"strings"
)

// Mode selects how a source text is parsed.
type Mode int

// Modes.
const (
	ModeExpr  Mode = iota // a single expression (guard, invariant, terminal, init)
	ModeBlock             // a statement list (effect, on_restart)
)

// Names introduced by the rewriter. Source identifiers starting with "__"
// are rejected (V-SAFE-4), so these only ever come from rewrites.
const (
	rwAll    = "__all"
	rwAny    = "__any"
	rwIn     = "__in"
	rwChoose = "__choose"
)

// blockPrefix wraps a statement list so go/parser can parse it.
const blockPrefix = "package p\nfunc _() {\n"

// Source is a rewritten expression or statement list ready for go/parser,
// with a map from every byte of Go back to the original text.
type Source struct {
	Text string // original text
	Go   string // Go source handed to go/parser
	Mode Mode
	offs []int // per byte of Go: byte offset in Text, or -1
}

// Pos maps a byte offset in Go to a 1-based line and byte column in Text.
func (s *Source) Pos(goOff int) (line, col int) {
	off := 0
	if len(s.offs) > 0 {
		if goOff >= len(s.offs) {
			goOff = len(s.offs) - 1
		}
		if goOff < 0 {
			goOff = 0
		}
		// Wrapper bytes map to the nearest following source byte.
		for i := goOff; i < len(s.offs); i++ {
			if s.offs[i] >= 0 {
				off = s.offs[i]
				break
			}
		}
		if s.offs[goOff] < 0 && off == 0 {
			for i := goOff; i >= 0; i-- {
				if s.offs[i] >= 0 {
					off = s.offs[i]
					break
				}
			}
		}
	}
	return OffsetPos(s.Text, off)
}

// OffsetPos converts a byte offset in text to a 1-based line and byte column.
func OffsetPos(text string, off int) (line, col int) {
	if off > len(text) {
		off = len(text)
	}
	before := text[:off]
	line = 1 + strings.Count(before, "\n")
	col = off - strings.LastIndexByte(before, '\n')
	return line, col
}

// rawDiag is a diagnostic positioned by a byte offset in the original text.
type rawDiag struct {
	off int
	id  string
	msg string
}

type stok struct {
	off int
	tok token.Token
	lit string
}

// stripHashComments replaces `# ...` comments (outside string literals)
// with spaces so offsets are preserved. `//` comments are handled by Go.
func stripHashComments(src string) string {
	b := []byte(src)
	for i := 0; i < len(b); i++ {
		switch b[i] {
		case '"':
			for i++; i < len(b) && b[i] != '"' && b[i] != '\n'; i++ {
				if b[i] == '\\' {
					i++
				}
			}
		case '`':
			for i++; i < len(b) && b[i] != '`'; i++ {
			}
		case '/':
			if i+1 < len(b) && b[i+1] == '/' {
				for i < len(b) && b[i] != '\n' {
					i++
				}
			}
		case '#':
			for i < len(b) && b[i] != '\n' {
				b[i] = ' '
				i++
			}
		}
	}
	return string(b)
}

// Rewrite turns the documented surface syntax into Go syntax (PLAN.md
// Phase 4): `x@inst` → `at(x, inst)`, `let x = e` → `x := e`,
// `for v in D {` → `for v := range __in(D) {`, `choose v in D {` →
// `for v := range __choose(D) {`, `all(v in D, e)` → `__all(D, v, e)` (and
// `any`), `{}` in expression position → `empty()`, and `# comment` removal.
// It works on the go/scanner token stream, never on raw strings.
//
// `x@inst`: x must be an identifier (a state variable) and inst an
// identifier or a parenthesized expression; selectors and indexes after
// inst apply to the result, so `x@s.f` is `(x@s).f` and `x@(m.dst)` names
// the instance m.dst.
func Rewrite(text string, mode Mode) (*Source, []rawDiag) {
	src := stripHashComments(text)
	var errs []rawDiag
	fset := token.NewFileSet()
	file := fset.AddFile("", -1, len(src))
	var sc scanner.Scanner
	sc.Init(file, []byte(src), func(pos token.Position, msg string) {
		if pos.Offset < len(src) && src[pos.Offset] == '@' {
			return
		}
		errs = append(errs, rawDiag{off: pos.Offset, id: SafeParse, msg: msg})
	}, 0)
	var toks []stok
	for {
		p, t, lit := sc.Scan()
		if t == token.EOF {
			break
		}
		off := file.Offset(p)
		switch {
		case t == token.IDENT && strings.HasPrefix(lit, "__"):
			errs = append(errs, rawDiag{off: off, id: SafeIdent, msg: "identifiers starting with __ are reserved: " + lit})
		case t == token.DEFINE:
			errs = append(errs, rawDiag{off: off, id: SafeNode, msg: "':=' is not allowed; use let x = e"})
		}
		toks = append(toks, stok{off: off, tok: t, lit: lit})
	}
	// Drop trailing automatic semicolons.
	for len(toks) > 0 && toks[len(toks)-1].tok == token.SEMICOLON && toks[len(toks)-1].lit == "\n" {
		toks = toks[:len(toks)-1]
	}
	r := &rewriter{toks: toks}
	if mode == ModeBlock {
		r.out = append(r.out, blockPrefix...)
		for range blockPrefix {
			r.offs = append(r.offs, -1)
		}
	}
	r.rw(0, len(toks))
	if mode == ModeBlock {
		r.out = append(r.out, "\n}\n"...)
		r.offs = append(r.offs, -1, -1, -1)
	}
	errs = append(errs, r.errs...)
	return &Source{Text: text, Go: string(r.out), Mode: mode, offs: r.offs}, errs
}

type rewriter struct {
	toks []stok
	out  []byte
	offs []int
	errs []rawDiag
}

func (r *rewriter) emit(text string, off int) {
	if len(r.out) > 0 && r.out[len(r.out)-1] != '\n' {
		r.out = append(r.out, ' ')
		r.offs = append(r.offs, off)
	}
	r.out = append(r.out, text...)
	for range len(text) {
		r.offs = append(r.offs, off)
	}
}

func (r *rewriter) emitTok(t stok) {
	switch {
	case t.tok == token.SEMICOLON && t.lit == "\n":
		r.out = append(r.out, '\n')
		r.offs = append(r.offs, t.off)
	case t.lit != "":
		r.emit(t.lit, t.off)
	default:
		r.emit(t.tok.String(), t.off)
	}
}

func (r *rewriter) is(i int, t token.Token) bool { return i < len(r.toks) && r.toks[i].tok == t }

func (r *rewriter) isIdent(i int, name string) bool {
	return i < len(r.toks) && r.toks[i].tok == token.IDENT && (name == "" || r.toks[i].lit == name)
}

func (r *rewriter) isAt(i int) bool {
	return i < len(r.toks) && r.toks[i].tok == token.ILLEGAL && r.toks[i].lit == "@"
}

// stmtStart reports whether token i begins a statement.
func (r *rewriter) stmtStart(i int) bool {
	if i == 0 {
		return true
	}
	p := r.toks[i-1].tok
	return p == token.SEMICOLON || p == token.LBRACE
}

// exprStart reports whether a `{` at token i is in expression position.
func (r *rewriter) exprStart(i int) bool {
	if i == 0 {
		return true
	}
	switch r.toks[i-1].tok {
	case token.ASSIGN, token.DEFINE, token.LPAREN, token.COMMA, token.EQL, token.NEQ, token.COLON, token.RETURN:
		return true
	}
	return false
}

// match returns the index of the bracket closing the one at i, or -1.
func (r *rewriter) match(i, hi int) int {
	depth := 0
	for j := i; j < hi; j++ {
		switch r.toks[j].tok {
		case token.LPAREN, token.LBRACK, token.LBRACE:
			depth++
		case token.RPAREN, token.RBRACK, token.RBRACE:
			depth--
			if depth == 0 {
				return j
			}
		}
	}
	return -1
}

// find returns the first token t at bracket depth 0 in [from, hi), or -1.
// With braces false, braces do not count toward depth.
func (r *rewriter) find(t token.Token, from, hi int, braces bool) int {
	depth := 0
	for j := from; j < hi; j++ {
		k := r.toks[j].tok
		if depth == 0 && k == t {
			return j
		}
		switch k {
		case token.LPAREN, token.LBRACK:
			depth++
		case token.RPAREN, token.RBRACK:
			depth--
		case token.LBRACE:
			if braces {
				depth++
			}
		case token.RBRACE:
			if braces {
				depth--
			}
		}
		if depth < 0 {
			return -1
		}
	}
	return -1
}

func (r *rewriter) fail(off int, id, msg string) {
	r.errs = append(r.errs, rawDiag{off: off, id: id, msg: msg})
}

func (r *rewriter) rw(lo, hi int) {
	for i := lo; i < hi; {
		t := r.toks[i]
		switch {
		case t.tok == token.IDENT && i+1 < hi && r.isAt(i+1):
			at := r.toks[i+1]
			j := i + 2
			switch {
			case j < hi && r.is(j, token.IDENT):
				r.emit("at", at.off)
				r.emit("(", at.off)
				r.emitTok(t)
				r.emit(",", at.off)
				r.emitTok(r.toks[j])
				r.emit(")", at.off)
				i = j + 1
			case j < hi && r.is(j, token.LPAREN):
				k := r.match(j, hi)
				if k < 0 {
					r.fail(r.toks[j].off, SafeParse, "unbalanced parentheses after @")
					return
				}
				r.emit("at", at.off)
				r.emit("(", at.off)
				r.emitTok(t)
				r.emit(",", at.off)
				r.emitTok(r.toks[j])
				r.rw(j+1, k)
				r.emitTok(r.toks[k])
				r.emit(")", at.off)
				i = k + 1
			default:
				r.fail(at.off, SafeParse, "expected an instance (identifier or parenthesized expression) after @")
				r.emitTok(t)
				i += 2
			}
		case r.isAt(i):
			r.fail(t.off, SafeParse, "@ must follow a state variable name")
			i++
		case r.isIdent(i, "let") && r.stmtStart(i) && r.isIdent(i+1, "") && r.is(i+2, token.ASSIGN) && i+2 < hi:
			r.emitTok(r.toks[i+1])
			r.emit(":=", r.toks[i+2].off)
			i += 3
		case (t.tok == token.FOR || (r.isIdent(i, "choose") && r.stmtStart(i))) && r.isIdent(i+1, "") && r.isIdent(i+2, "in") && i+2 < hi:
			k := r.find(token.LBRACE, i+3, hi, false)
			if k < 0 {
				r.fail(t.off, SafeParse, "expected '{' after loop domain")
				return
			}
			fn := rwIn
			if t.tok != token.FOR {
				fn = rwChoose
			}
			r.emit("for", t.off)
			r.emitTok(r.toks[i+1])
			r.emit(":=", r.toks[i+2].off)
			r.emit("range", r.toks[i+2].off)
			r.emit(fn, r.toks[i+2].off)
			r.emit("(", r.toks[i+2].off)
			r.rw(i+3, k)
			r.emit(")", r.toks[k].off)
			i = k
		case (r.isIdent(i, "all") || r.isIdent(i, "any")) && r.is(i+1, token.LPAREN) && r.isIdent(i+2, "") && r.isIdent(i+3, "in"):
			k := r.match(i+1, hi)
			if k < 0 {
				r.fail(r.toks[i+1].off, SafeParse, "unbalanced parentheses in quantifier")
				return
			}
			c := r.find(token.COMMA, i+4, k, true)
			if c < 0 {
				r.fail(t.off, SafeParse, "quantifier needs the form "+t.lit+"(v in D, expr)")
				return
			}
			fn := rwAll
			if t.lit == "any" {
				fn = rwAny
			}
			r.emit(fn, t.off)
			r.emitTok(r.toks[i+1])
			r.rw(i+4, c)
			r.emitTok(r.toks[c])
			r.emitTok(r.toks[i+2])
			r.emit(",", r.toks[c].off)
			r.rw(c+1, k)
			r.emitTok(r.toks[k])
			i = k + 1
		case t.tok == token.LBRACE && r.is(i+1, token.RBRACE) && i+1 < hi && r.exprStart(i):
			r.emit("empty", t.off)
			r.emit("(", t.off)
			r.emit(")", r.toks[i+1].off)
			i += 2
		default:
			r.emitTok(t)
			i++
		}
	}
}
