package expr

import (
	"fmt"
	"go/ast"
	"go/token"
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// FuzzExpr feeds arbitrary text to every expression and statement
// position. It must never panic, and any program the safety layer accepts
// is re-walked with denyWalk, an independent deny-list written separately
// from allow.go, which must find nothing.
//
// Run locally with: go test ./internal/expr -run '^$' -fuzz FuzzExpr -fuzztime 30s
func FuzzExpr(f *testing.F) {
	seeds := []string{
		"db_orders[id].status == pending",
		"all(id in OrderID, db_orders[id].status != shipped || has(payments, id))",
		"let o = db_orders[id]\no.status = paid\ndb_orders[id] = o\nadd(payments, id)\nreturn ok",
		"choose s in instances(server) {\n  send(requests, s, Request{op: pay, id: id, reply_to: self})\n}",
		"for id in wal { cache[id] = db_orders[id].status }",
		"len(wal@self) == 0 && isnone(pending_reply@(m.reply_to))",
		"if a { b = {} } else { fail(\"x\") }",
		"x@", "{}", "@@", "let", "all(", "for v in", "# only a comment",
	}
	files, _ := filepath.Glob("testdata/injection/*.txt")
	for _, fn := range files {
		if data, err := os.ReadFile(fn); err == nil {
			seeds = append(seeds, string(data))
		}
	}
	for _, s := range seeds {
		f.Add(s)
	}
	tw := example(f)
	f.Fuzz(func(t *testing.T, text string) {
		// Syntactic layer: every accepted AST passes the deny-list (names
		// are resolved later, by the checker).
		for _, mode := range []Mode{ModeExpr, ModeBlock} {
			p, ds := Parse(text, mode)
			if len(ds) == 0 {
				if p == nil || p.Node() == nil {
					t.Fatalf("accepted %q without an AST", text)
				}
				if bad := denyWalk(p.Node(), false); bad != "" {
					t.Fatalf("parser accepted %q (mode %d) containing %s", text, mode, bad)
				}
			}
		}
		// Full pipeline: must not panic in any position, and a program it
		// accepts passes the deny-list including identifiers.
		for _, pos := range []struct {
			action int
			mode   Mode
		}{{actPay, ModeExpr}, {actPay, ModeBlock}, {actHandleRequest, ModeBlock}, {invariant, ModeExpr}, {invariant, ModeBlock}} {
			if _, ds := CheckSnippet(tw, pos.action, text, pos.mode); len(ds) == 0 {
				p, pds := Parse(text, pos.mode)
				if len(pds) > 0 {
					t.Fatalf("checker accepted %q that does not parse", text)
				}
				if bad := denyWalk(p.Node(), true); bad != "" {
					t.Fatalf("checker accepted %q (mode %d) containing %s", text, pos.mode, bad)
				}
			}
		}
	})
}

var decimalRE = regexp.MustCompile(`^(0|[1-9][0-9]*)$`)

// callable lists every name that may appear as a call target after the
// rewrites (§6.8.2 builtins plus the rewriter's internal forms).
var callable = map[string]bool{
	"len": true, "has": true, "head": true, "tail": true, "count": true, "isnone": true,
	"some": true, "instances": true, "at": true, "empty": true, "append": true, "delete": true,
	"add": true, "remove": true, "send": true, "fail": true,
	"__all": true, "__any": true, "__in": true, "__choose": true,
}

// dangerous are Go names that must never appear in an accepted program.
var dangerous = map[string]bool{
	"nil": true, "iota": true, "panic": true, "recover": true, "make": true, "new": true,
	"cap": true, "close": true, "copy": true, "print": true, "println": true, "clear": true,
	"complex": true, "real": true, "imag": true, "min": true, "max": true,
	"unsafe": true, "os": true, "exec": true, "syscall": true, "runtime": true, "reflect": true,
	"fmt": true, "net": true, "http": true, "io": true, "ioutil": true, "filepath": true,
	"string": true, "int": true, "int64": true, "uint": true, "byte": true, "rune": true,
	"float64": true, "error": true, "any": true, "uintptr": true,
}

// denyWalk returns a description of the first denied construct in n, or
// "". Identifiers are checked only when names is true.
func denyWalk(n ast.Node, names bool) string {
	var bad string
	var parents []ast.Node
	ast.Inspect(n, func(c ast.Node) bool {
		if bad != "" {
			return false
		}
		if c == nil {
			parents = parents[:len(parents)-1]
			return true
		}
		var parent ast.Node
		if len(parents) > 0 {
			parent = parents[len(parents)-1]
		}
		parents = append(parents, c)
		switch x := c.(type) {
		case *ast.FuncLit, *ast.FuncType, *ast.FuncDecl, *ast.GoStmt, *ast.DeferStmt,
			*ast.SelectStmt, *ast.SendStmt, *ast.BranchStmt, *ast.LabeledStmt, *ast.StarExpr,
			*ast.ChanType, *ast.ArrayType, *ast.MapType, *ast.InterfaceType, *ast.StructType,
			*ast.TypeAssertExpr, *ast.SliceExpr, *ast.IndexListExpr, *ast.Ellipsis,
			*ast.SwitchStmt, *ast.TypeSwitchStmt, *ast.CaseClause, *ast.CommClause,
			*ast.DeclStmt, *ast.GenDecl, *ast.IncDecStmt, *ast.ImportSpec, *ast.BadExpr, *ast.BadStmt:
			bad = nodeKind(c)
		case *ast.ForStmt:
			bad = "for statement without range"
		case *ast.RangeStmt:
			call, ok := x.X.(*ast.CallExpr)
			if !ok || x.Value != nil || x.Tok != token.DEFINE {
				bad = "range statement"
			} else if id, ok := call.Fun.(*ast.Ident); !ok || (id.Name != "__in" && id.Name != "__choose") {
				bad = "range over " + nodeKind(call.Fun)
			}
		case *ast.UnaryExpr:
			if x.Op != token.NOT && x.Op != token.SUB {
				bad = "unary " + x.Op.String()
			}
		case *ast.BinaryExpr:
			switch x.Op {
			case token.AND, token.OR, token.XOR, token.SHL, token.SHR, token.AND_NOT, token.ARROW:
				bad = "binary " + x.Op.String()
			}
		case *ast.AssignStmt:
			if (x.Tok != token.ASSIGN && x.Tok != token.DEFINE) || len(x.Lhs) != 1 || len(x.Rhs) != 1 {
				bad = "assignment " + x.Tok.String()
			}
		case *ast.CallExpr:
			id, ok := x.Fun.(*ast.Ident)
			if !ok || !callable[id.Name] || x.Ellipsis.IsValid() {
				bad = "call of " + nodeKind(x.Fun)
			}
		case *ast.BasicLit:
			switch {
			case x.Kind == token.INT && decimalRE.MatchString(x.Value):
			case x.Kind == token.STRING && isFailArg(parent) && x.Value[0] == '"':
			default:
				bad = "literal " + x.Value
			}
		case *ast.Ident:
			if names && dangerous[x.Name] {
				bad = "identifier " + x.Name
			}
		case *ast.CompositeLit:
			if _, ok := x.Type.(*ast.Ident); !ok {
				bad = "composite literal of " + nodeKind(x.Type)
			}
		}
		return bad == ""
	})
	return bad
}

func isFailArg(parent ast.Node) bool {
	call, ok := parent.(*ast.CallExpr)
	if !ok {
		return false
	}
	id, ok := call.Fun.(*ast.Ident)
	return ok && id.Name == "fail"
}

func nodeKind(n ast.Node) string {
	if n == nil {
		return "<nil>"
	}
	return fmt.Sprintf("%T", n)
}
