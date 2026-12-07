package expr

import (
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
)

// MaxTextLen bounds the length of one expression or statement block.
const MaxTextLen = 64 << 10

// Parsed is a rewritten, parsed, allow-listed expression or block.
type Parsed struct {
	Src  *Source
	Fset *token.FileSet
	Expr ast.Expr       // ModeExpr
	Body *ast.BlockStmt // ModeBlock
}

// Node returns the parsed expression or block.
func (p *Parsed) Node() ast.Node {
	if p.Expr != nil {
		return p.Expr
	}
	return p.Body
}

// Pos maps a go/token position in the parsed program to a 1-based line and
// byte column in the original text.
func (p *Parsed) Pos(pos token.Pos) (line, col int) {
	if !pos.IsValid() {
		return 1, 1
	}
	return p.Src.Pos(p.Fset.Position(pos).Offset)
}

// Parse rewrites text (§6.8.2 surface syntax → Go syntax), parses it with
// go/parser, and checks the result against the allow-list (V-SAFE-1..3).
// The returned diagnostics carry Line/Col within text but no Path or file
// position; on any error the result is nil.
func Parse(text string, mode Mode) (*Parsed, []Diagnostic) {
	if len(text) > MaxTextLen {
		return nil, []Diagnostic{{ID: SafeParse, Severity: Error, Line: 1, Col: 1, Msg: "expression longer than 64 KiB"}}
	}
	src, raw := Rewrite(text, mode)
	var diags []Diagnostic
	for _, r := range raw {
		l, c := OffsetPos(text, r.off)
		diags = append(diags, Diagnostic{ID: r.id, Severity: Error, Line: l, Col: c, Msg: r.msg})
	}
	if len(diags) > 0 {
		return nil, diags
	}
	p := &Parsed{Src: src, Fset: token.NewFileSet()}
	var err error
	if mode == ModeExpr {
		if text == "" || isBlank(src.Go) {
			return nil, []Diagnostic{{ID: SafeParse, Severity: Error, Line: 1, Col: 1, Msg: "empty expression"}}
		}
		p.Expr, err = parser.ParseExprFrom(p.Fset, "", src.Go, parser.SkipObjectResolution)
	} else {
		var f *ast.File
		f, err = parser.ParseFile(p.Fset, "", src.Go, parser.SkipObjectResolution)
		if err == nil {
			if len(f.Decls) != 1 {
				err = scanner.ErrorList{{Msg: "unexpected declaration"}}
			} else if fd, ok := f.Decls[0].(*ast.FuncDecl); ok && fd.Body != nil {
				p.Body = fd.Body
			} else {
				err = scanner.ErrorList{{Msg: "unexpected declaration"}}
			}
		}
	}
	if err != nil {
		if list, ok := err.(scanner.ErrorList); ok { //nolint:errorlint // go/parser returns scanner.ErrorList
			for _, e := range list {
				l, c := src.Pos(e.Pos.Offset)
				diags = append(diags, Diagnostic{ID: SafeParse, Severity: Error, Line: l, Col: c, Msg: "syntax error: " + e.Msg})
			}
		} else {
			diags = append(diags, Diagnostic{ID: SafeParse, Severity: Error, Line: 1, Col: 1, Msg: "syntax error: " + err.Error()})
		}
		return nil, diags
	}
	for _, g := range checkAllowed(p.Node()) {
		l, c := p.Pos(g.pos)
		diags = append(diags, Diagnostic{ID: g.id, Severity: Error, Line: l, Col: c, Msg: g.msg})
	}
	if len(diags) > 0 {
		return nil, diags
	}
	return p, nil
}

func isBlank(s string) bool {
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case ' ', '\t', '\n', '\r':
		default:
			return false
		}
	}
	return true
}
