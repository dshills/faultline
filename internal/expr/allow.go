package expr

import (
	"fmt"
	"go/ast"
	"go/token"
	"strings"
)

// This file is the security boundary between IR text and generated code
// (§6.8.2, §7.1): an explicit allow-list of go/ast node kinds. Anything not
// listed here is rejected with V-SAFE-2; any call that is not a documented
// builtin with its documented arity is rejected with V-SAFE-3.

// MaxDepth bounds AST nesting; deeper programs are rejected (V-SAFE-2) so
// later recursive passes cannot exhaust the stack.
const MaxDepth = 100

// Builtin names and their arity (§6.8.2). Rewriter-introduced forms
// (__all, __any, __in, __choose) are included; __in and __choose are valid
// only as the domain of a range loop.
var builtinArity = map[string]int{
	"len": 1, "has": 2, "head": 1, "tail": 1, "count": 1, "isnone": 1, "some": 1,
	"instances": 1, "at": 2, "empty": 0, "append": 2,
	"delete": 2, "add": 2, "remove": 2, "send": 3, "fail": 1,
	rwAll: 3, rwAny: 3,
}

var allowedBinary = map[token.Token]bool{
	token.ADD: true, token.SUB: true, token.MUL: true, token.QUO: true, token.REM: true,
	token.EQL: true, token.NEQ: true, token.LSS: true, token.LEQ: true, token.GTR: true, token.GEQ: true,
	token.LAND: true, token.LOR: true,
}

type goDiag struct {
	pos token.Pos
	id  string
	msg string
}

type allowWalker struct {
	diags []goDiag
	depth int
}

func (a *allowWalker) reject(n ast.Node, id, format string, args ...any) {
	a.diags = append(a.diags, goDiag{pos: n.Pos(), id: id, msg: fmt.Sprintf(format, args...)})
}

func (a *allowWalker) enter(n ast.Node) bool {
	a.depth++
	if a.depth > MaxDepth {
		a.reject(n, SafeNode, "expression nested more than %d levels deep", MaxDepth)
		return false
	}
	return true
}

// checkAllowed walks an expression or statement block and reports every
// node outside the allow-list.
func checkAllowed(n ast.Node) []goDiag {
	a := &allowWalker{}
	switch x := n.(type) {
	case ast.Expr:
		a.expr(x)
	case *ast.BlockStmt:
		a.stmts(x.List)
	}
	return a.diags
}

func nodeName(n ast.Node) string {
	switch x := n.(type) {
	case *ast.FuncLit:
		return "function literal"
	case *ast.GoStmt:
		return "go statement"
	case *ast.DeferStmt:
		return "defer statement"
	case *ast.SelectStmt:
		return "select statement"
	case *ast.SendStmt:
		return "channel send"
	case *ast.LabeledStmt:
		return "label"
	case *ast.BranchStmt:
		return x.Tok.String() + " statement"
	case *ast.StarExpr:
		return "pointer expression"
	case *ast.TypeAssertExpr:
		return "type assertion"
	case *ast.SliceExpr:
		return "slice expression"
	case *ast.IncDecStmt:
		return x.Tok.String() + " statement"
	case *ast.ForStmt:
		return "for loop (use for v in D)"
	case *ast.SwitchStmt, *ast.TypeSwitchStmt:
		return "switch statement"
	case *ast.DeclStmt:
		return "declaration"
	case *ast.KeyValueExpr:
		return "key: value outside a record literal"
	case *ast.ChanType, *ast.FuncType, *ast.MapType, *ast.ArrayType, *ast.StructType, *ast.InterfaceType:
		return "type expression"
	case *ast.IndexListExpr:
		return "generic instantiation"
	case *ast.Ellipsis:
		return "..."
	case *ast.BadExpr, *ast.BadStmt:
		return "malformed syntax"
	}
	return fmt.Sprintf("%T", n)
}

func (a *allowWalker) stmts(list []ast.Stmt) {
	for _, s := range list {
		a.stmt(s)
	}
}

func (a *allowWalker) stmt(s ast.Stmt) {
	if !a.enter(s) {
		return
	}
	defer func() { a.depth-- }()
	switch x := s.(type) {
	case *ast.BlockStmt:
		a.stmts(x.List)
	case *ast.EmptyStmt:
	case *ast.ExprStmt:
		call, ok := x.X.(*ast.CallExpr)
		if !ok {
			a.reject(x, SafeNode, "expression statements must be builtin calls such as send(...) or add(...)")
			return
		}
		a.call(call)
	case *ast.AssignStmt:
		if x.Tok != token.ASSIGN && x.Tok != token.DEFINE {
			a.reject(x, SafeNode, "%s assignment is not allowed; write x = x op y", x.Tok)
			return
		}
		if len(x.Lhs) != 1 || len(x.Rhs) != 1 {
			a.reject(x, SafeNode, "multiple assignment is not allowed")
			return
		}
		if x.Tok == token.DEFINE {
			if _, ok := x.Lhs[0].(*ast.Ident); !ok {
				a.reject(x, SafeNode, "let must bind a name")
				return
			}
		} else {
			a.expr(x.Lhs[0])
		}
		a.expr(x.Rhs[0])
	case *ast.IfStmt:
		if x.Init != nil {
			a.reject(x.Init, SafeNode, "if statements cannot have an init statement")
			return
		}
		a.expr(x.Cond)
		a.stmts(x.Body.List)
		switch e := x.Else.(type) {
		case nil:
		case *ast.BlockStmt:
			a.stmts(e.List)
		case *ast.IfStmt:
			a.stmt(e)
		default:
			a.reject(e, SafeNode, "%s is not allowed", nodeName(e))
		}
	case *ast.RangeStmt:
		call, ok := x.X.(*ast.CallExpr)
		var fn *ast.Ident
		if ok {
			fn, _ = call.Fun.(*ast.Ident)
		}
		_, keyOK := x.Key.(*ast.Ident)
		if !ok || fn == nil || (fn.Name != rwIn && fn.Name != rwChoose) || len(call.Args) != 1 ||
			call.Ellipsis.IsValid() || !keyOK || x.Value != nil || x.Tok != token.DEFINE {
			a.reject(x, SafeNode, "range loops are not allowed; use for v in D { ... } or choose v in D { ... }")
			return
		}
		a.expr(call.Args[0])
		a.stmts(x.Body.List)
	case *ast.ReturnStmt:
		for _, r := range x.Results {
			a.expr(r)
		}
	default:
		a.reject(s, SafeNode, "%s is not allowed", nodeName(s))
	}
}

func (a *allowWalker) expr(e ast.Expr) {
	if !a.enter(e) {
		return
	}
	defer func() { a.depth-- }()
	switch x := e.(type) {
	case *ast.Ident:
	case *ast.BasicLit:
		switch x.Kind {
		case token.INT:
			if !isPlainDecimal(x.Value) {
				a.reject(x, SafeNode, "integer literal %s must be plain decimal", x.Value)
			}
		case token.STRING:
			a.reject(x, SafeNode, "string literals are allowed only as the argument of fail(...)")
		default:
			a.reject(x, SafeNode, "%s literals are not allowed", x.Kind)
		}
	case *ast.BinaryExpr:
		if !allowedBinary[x.Op] {
			a.reject(x, SafeNode, "operator %s is not allowed", x.Op)
			return
		}
		a.expr(x.X)
		a.expr(x.Y)
	case *ast.UnaryExpr:
		if x.Op != token.NOT && x.Op != token.SUB {
			a.reject(x, SafeNode, "unary operator %s is not allowed", x.Op)
			return
		}
		a.expr(x.X)
	case *ast.ParenExpr:
		a.expr(x.X)
	case *ast.SelectorExpr:
		a.expr(x.X)
	case *ast.IndexExpr:
		a.expr(x.X)
		a.expr(x.Index)
	case *ast.CallExpr:
		a.call(x)
	case *ast.CompositeLit:
		if _, ok := x.Type.(*ast.Ident); !ok {
			a.reject(x, SafeNode, "composite literals must be record literals such as Order{status: paid}")
			return
		}
		for _, el := range x.Elts {
			kv, ok := el.(*ast.KeyValueExpr)
			if !ok {
				a.reject(el, SafeNode, "record literal fields must be written name: value")
				continue
			}
			if _, ok := kv.Key.(*ast.Ident); !ok {
				a.reject(kv.Key, SafeNode, "record literal field names must be identifiers")
				continue
			}
			a.expr(kv.Value)
		}
	default:
		a.reject(e, SafeNode, "%s is not allowed", nodeName(e))
	}
}

func (a *allowWalker) call(x *ast.CallExpr) {
	fn, ok := x.Fun.(*ast.Ident)
	if !ok {
		a.reject(x, SafeCall, "only builtin functions may be called")
		return
	}
	n, ok := builtinArity[fn.Name]
	if !ok {
		a.reject(x, SafeCall, "%s is not a builtin function", fn.Name)
		return
	}
	if x.Ellipsis.IsValid() {
		a.reject(x, SafeNode, "... is not allowed")
		return
	}
	if len(x.Args) != n {
		a.reject(x, SafeCall, "%s takes %d argument(s), got %d", displayBuiltin(fn.Name), n, len(x.Args))
		return
	}
	switch fn.Name {
	case "fail":
		lit, ok := x.Args[0].(*ast.BasicLit)
		if !ok || lit.Kind != token.STRING || !strings.HasPrefix(lit.Value, `"`) {
			a.reject(x, SafeCall, "fail takes one double-quoted string literal")
		}
		return
	case rwAll, rwAny:
		if _, ok := x.Args[1].(*ast.Ident); !ok {
			a.reject(x, SafeCall, "quantifier variable must be a name")
			return
		}
		a.expr(x.Args[0])
		a.expr(x.Args[2])
		return
	}
	for _, arg := range x.Args {
		a.expr(arg)
	}
}

func displayBuiltin(name string) string {
	switch name {
	case rwAll:
		return "all"
	case rwAny:
		return "any"
	}
	return name
}

// isPlainDecimal reports whether s matches 0|[1-9][0-9]*.
func isPlainDecimal(s string) bool {
	if s == "" || (s[0] == '0' && len(s) > 1) {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}
