package codegen

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/dshills/faultline/internal/expr"
	"github.com/dshills/faultline/internal/ir"
)

// Expression lowering.
//
// Representation: a bool-typed expression lowers to a Go bool, an Int64
// (unbounded intermediate) expression to a Go int64, and every other value
// — bounded ints, enums, refs, records, collections, options — to an
// immutable twinrt.Value, which gives the IR its value semantics (§6.8.2).
// Fallible operations are Exec methods that record a model error and
// return a well-typed placeholder (see twinrt/exec.go).

type repr int

const (
	rValue repr = iota
	rBool
	rInt
)

func reprOf(t *ir.Type) repr {
	switch {
	case t.Kind == ir.KindBool:
		return rBool
	case expr.IsInt64(t):
		return rInt
	}
	return rValue
}

// begin starts a new generated function.
func (g *gen) begin(params map[*ir.Param]int) {
	g.params = params
	g.used = map[*expr.Local]bool{}
}

func local(l *expr.Local) string { return "l" + strconv.Itoa(l.ID) }

// fromValue converts Go code of a twinrt.Value holding a value of type t to
// t's representation.
func fromValue(code string, t *ir.Type) string {
	switch reprOf(t) {
	case rBool:
		return code + ".AsBool()"
	case rInt:
		return code + ".AsInt()"
	}
	return code
}

// int lowers an int-typed expression to Go int64.
func (g *gen) int(e expr.Expr) string {
	code := g.expr(e)
	if reprOf(e.Type()) == rValue {
		return code + ".AsInt()"
	}
	return code
}

// val lowers e to a twinrt.Value to be placed in a location of type t (a
// container element, variable, message, or record field). Int64 values
// reaching a store are always range-coerced by the checker; boxing one
// here (a read-only key) does not check the range.
func (g *gen) val(e expr.Expr, t *ir.Type) string {
	code := g.expr(e)
	switch reprOf(e.Type()) {
	case rBool:
		return "twinrt.Bool(" + unparen(code) + ")"
	case rInt:
		return fmt.Sprintf("twinrt.Int(%s, %s)", g.types.ref(t), code)
	}
	return code
}

// expr lowers e to Go code in the representation of e.Type().
func (g *gen) expr(e expr.Expr) string {
	switch n := e.(type) {
	case *expr.IntLit:
		return strconv.FormatInt(n.Value, 10)
	case *expr.BoolLit:
		return strconv.FormatBool(n.Value)
	case *expr.EnumLit:
		return fmt.Sprintf("twinrt.EnumAt(%s, %d)", g.types.ref(n.T), n.Index)
	case *expr.NoneLit, *expr.EmptyLit, *expr.ZeroLit:
		switch reprOf(e.Type()) {
		case rBool:
			return "false"
		case rInt:
			return "0"
		}
		return "twinrt.Zero(" + g.types.ref(e.Type()) + ")"
	case *expr.Var:
		return g.variable(n)
	case *expr.At:
		return fromValue(fmt.Sprintf("x.V[x.At(%d, %d, %s)]", g.actorIndex(n.Actor), g.stateIndex(n.Actor, n.Var), g.expr(n.Inst)), n.T)
	case *expr.Unary:
		if n.Op == expr.Not {
			return "!" + g.expr(n.X)
		}
		return "x.Neg(" + g.int(n.X) + ")"
	case *expr.Binary:
		return g.binary(n)
	case *expr.Index:
		xt := n.X.Type()
		if xt.Kind == ir.KindMap {
			return fromValue(fmt.Sprintf("%s.MapGet(%s)", g.expr(n.X), g.val(n.Key, xt.Key)), n.T)
		}
		return fromValue(fmt.Sprintf("x.Index(%s, %s)", g.expr(n.X), g.int(n.Key)), n.T)
	case *expr.Field:
		return fromValue(fmt.Sprintf("%s.Field(%d)", g.expr(n.X), n.Index), n.T)
	case *expr.RecordLit:
		parts := []string{g.types.ref(n.T)}
		for i, f := range n.Fields {
			parts = append(parts, g.val(f, n.T.Fields[i].Type))
		}
		return "twinrt.Record(" + strings.Join(parts, ", ") + ")"
	case *expr.Call:
		return g.call(n)
	case *expr.Quant:
		fn := "x.Any"
		if n.All {
			fn = "x.All"
		}
		return fmt.Sprintf("%s(%s, %s)", fn, g.domain(n.Domain), g.closure(n.Var, n.Body))
	case *expr.Coerce:
		if n.Op == expr.CoerceSome {
			return fmt.Sprintf("twinrt.Some(%s, %s)", g.types.ref(n.T), g.val(n.X, n.T.Elem))
		}
		if reprOf(n.X.Type()) == rValue {
			return fmt.Sprintf("x.Rng(%s, %s)", g.types.ref(n.T), g.expr(n.X))
		}
		return fmt.Sprintf("x.Int(%s, %s)", g.types.ref(n.T), g.expr(n.X))
	}
	panic(fmt.Sprintf("codegen: unsupported expression %T", e))
}

func (g *gen) variable(n *expr.Var) string {
	switch n.Kind {
	case expr.VarGlobal:
		return fromValue(fmt.Sprintf("x.V[%d]", g.globalIndex(n.Global)), n.T)
	case expr.VarState:
		return fromValue(stateRef(g.stateIndex(n.Actor, n.State)), n.T)
	case expr.VarParam:
		k, ok := g.params[n.Param]
		if !ok {
			panic("codegen: unknown parameter " + n.Name)
		}
		return fromValue(fmt.Sprintf("x.P[%d]", k), n.T)
	case expr.VarMessage:
		return fromValue("x.M", n.T)
	case expr.VarLocal:
		return local(n.Local)
	case expr.VarSelf:
		return "x.Me"
	case expr.VarSender:
		return "x.Sender"
	case expr.VarConst:
		if n.Const.Kind == ir.ConstBool {
			return strconv.FormatBool(n.Const.Bool)
		}
		return strconv.FormatInt(n.Const.Int, 10)
	}
	panic("codegen: unsupported variable kind " + n.Kind.String())
}

// stateRef is the executing instance's state variable j.
func stateRef(j int) string {
	if j == 0 {
		return "x.V[x.Base]"
	}
	return fmt.Sprintf("x.V[x.Base+%d]", j)
}

var arith = map[expr.BinaryOp]string{expr.Add: "x.Add", expr.Sub: "x.Sub", expr.Mul: "x.Mul", expr.Div: "x.Div", expr.Mod: "x.Mod"}

func (g *gen) binary(n *expr.Binary) string {
	switch n.Op {
	case expr.Add, expr.Sub, expr.Mul, expr.Div, expr.Mod:
		return fmt.Sprintf("%s(%s, %s)", arith[n.Op], g.int(n.X), g.int(n.Y))
	case expr.Lt, expr.Le, expr.Gt, expr.Ge:
		return "(" + g.int(n.X) + " " + n.Op.String() + " " + g.int(n.Y) + ")"
	case expr.And, expr.Or:
		return "(" + g.expr(n.X) + " " + n.Op.String() + " " + g.expr(n.Y) + ")"
	}
	// Eq, Ne: ints compare numerically (any bounds), bools natively,
	// everything else structurally.
	xt, yt := n.X.Type(), n.Y.Type()
	switch {
	case xt.Kind == ir.KindInt && yt.Kind == ir.KindInt:
		return "(" + g.int(n.X) + " " + n.Op.String() + " " + g.int(n.Y) + ")"
	case xt.Kind == ir.KindBool:
		return "(" + g.expr(n.X) + " " + n.Op.String() + " " + g.expr(n.Y) + ")"
	}
	eq := fmt.Sprintf("twinrt.Equal(%s, %s)", g.expr(n.X), g.expr(n.Y))
	if n.Op == expr.Ne {
		return "!" + eq
	}
	return eq
}

func (g *gen) call(n *expr.Call) string {
	arg := func(i int) string { return g.expr(n.Args[i]) }
	switch n.Builtin {
	case expr.BLen:
		return "int64(" + arg(0) + ".Len())"
	case expr.BHas:
		ct := n.Args[0].Type()
		if ct.Kind == ir.KindMap {
			return fmt.Sprintf("%s.MapHas(%s)", arg(0), g.val(n.Args[1], ct.Key))
		}
		return fmt.Sprintf("%s.SetHas(%s)", arg(0), g.val(n.Args[1], ct.Elem))
	case expr.BHead:
		return fromValue("x.Head("+arg(0)+")", n.T)
	case expr.BTail:
		return "x.Tail(" + arg(0) + ")"
	case expr.BCount:
		return strconv.Itoa(n.Actor.Count)
	case expr.BIsNone:
		return arg(0) + ".IsNone()"
	case expr.BSome:
		return fromValue("x.Some("+arg(0)+")", n.T)
	case expr.BInstances:
		return "x.Instances(" + g.types.ref(n.T) + ")"
	case expr.BAppend:
		return fmt.Sprintf("x.Append(%s, %s)", arg(0), g.val(n.Args[1], n.Args[0].Type().Elem))
	}
	panic("codegen: unsupported builtin " + n.Builtin.String())
}

// domain lowers an iteration domain to an iter.Seq[twinrt.Value].
func (g *gen) domain(d expr.Domain) string {
	switch d.Kind {
	case expr.DomType:
		return "x.Type(" + g.types.ref(d.Elem) + ")"
	case expr.DomInstances:
		return "x.Insts(" + g.types.ref(d.Elem) + ")"
	}
	return "x.Each(" + g.expr(d.X) + ")"
}

// closure renders the quantifier body func(twinrt.Value) bool.
func (g *gen) closure(v *expr.Local, body expr.Expr) string {
	b := unparen(g.expr(body))
	switch {
	case !g.used[v]:
		return "func(twinrt.Value) bool { return " + b + " }"
	case reprOf(v.Type) == rValue:
		return "func(" + local(v) + " twinrt.Value) bool { return " + b + " }"
	}
	return "func(v twinrt.Value) bool { " + local(v) + " := " + fromValue("v", v.Type) + "; return " + b + " }"
}

// unparen strips one pair of parentheses enclosing all of s.
func unparen(s string) string {
	if len(s) < 2 || s[0] != '(' || s[len(s)-1] != ')' {
		return s
	}
	depth := 0
	for i := 0; i < len(s); i++ {
		switch s[i] {
		case '(':
			depth++
		case ')':
			depth--
			if depth == 0 && i != len(s)-1 {
				return s
			}
		case '"':
			// Skip string literals (only fail messages, which never
			// appear in expressions; kept for safety).
			for i++; i < len(s) && s[i] != '"'; i++ {
				if s[i] == '\\' {
					i++
				}
			}
		}
	}
	return s[1 : len(s)-1]
}

// Local usage, so that unused locals become `_` (Go rejects unused
// variables).

func (g *gen) markExpr(e expr.Expr) {
	switch n := e.(type) {
	case *expr.Var:
		if n.Kind == expr.VarLocal {
			g.used[n.Local] = true
		}
	case *expr.At:
		g.markExpr(n.Inst)
	case *expr.Unary:
		g.markExpr(n.X)
	case *expr.Binary:
		g.markExpr(n.X)
		g.markExpr(n.Y)
	case *expr.Index:
		g.markExpr(n.X)
		g.markExpr(n.Key)
	case *expr.Field:
		g.markExpr(n.X)
	case *expr.RecordLit:
		for _, f := range n.Fields {
			g.markExpr(f)
		}
	case *expr.Call:
		for _, a := range n.Args {
			g.markExpr(a)
		}
	case *expr.Quant:
		g.markDomain(n.Domain)
		g.markExpr(n.Body)
	case *expr.Coerce:
		g.markExpr(n.X)
	}
}

func (g *gen) markDomain(d expr.Domain) {
	if d.X != nil {
		g.markExpr(d.X)
	}
}

func (g *gen) markTarget(t *expr.Target) {
	if len(t.Path) > 0 && t.Root.Kind == expr.VarLocal {
		g.used[t.Root.Local] = true
	}
	for _, s := range t.Path {
		if s.Key != nil {
			g.markExpr(s.Key)
		}
	}
}

func (g *gen) markBlock(b *expr.Block) {
	for _, s := range b.Stmts {
		g.markStmt(s)
	}
}

func (g *gen) markStmt(s expr.Stmt) {
	switch n := s.(type) {
	case *expr.Block:
		g.markBlock(n)
	case *expr.Let:
		g.markExpr(n.Value)
	case *expr.Assign:
		g.markTarget(&n.Target)
		g.markExpr(n.Value)
	case *expr.Mutate:
		g.markTarget(&n.Target)
		g.markExpr(n.Arg)
	case *expr.If:
		g.markExpr(n.Cond)
		g.markBlock(n.Then)
		if n.Else != nil {
			g.markStmt(n.Else)
		}
	case *expr.For:
		g.markDomain(n.Domain)
		g.markBlock(n.Body)
	case *expr.Choose:
		g.markDomain(n.Domain)
		g.markBlock(n.Body)
	case *expr.Send:
		g.markExpr(n.Dest)
		g.markExpr(n.Msg)
	case *expr.Return:
		g.markExpr(n.Value)
	}
}
