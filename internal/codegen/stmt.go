package codegen

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/dshills/faultline/internal/expr"
	"github.com/dshills/faultline/internal/ir"
)

// Statement lowering. Statements are emitted unindented into g.out;
// go/format indents them. Side effects go through the Exec (Set, Send,
// Choose, Fail, Return), which ignores them once execution has stopped, so
// no error checks are needed between statements. Writes to globals and
// state variables rebuild the whole variable value along the target path
// (values are immutable), and x.Set counts durable writes (§6.8.3).

func (g *gen) emit(format string, args ...any) { fmt.Fprintf(&g.out, format, args...) }

// block emits the statements of b, stopping after a terminating statement
// (later statements are unreachable; go vet rejects them).
func (g *gen) block(b *expr.Block, returns *ir.Type) {
	for _, s := range b.Stmts {
		g.stmt(s, returns)
		if terminates(s) {
			return
		}
	}
}

// terminates reports whether s always ends execution (Go's terminating
// statements: return, and blocks and if/else chains ending in one).
func terminates(s expr.Stmt) bool {
	switch n := s.(type) {
	case *expr.Return, *expr.Fail:
		return true
	case *expr.Block:
		for _, st := range n.Stmts {
			if terminates(st) {
				return true
			}
		}
		return false
	case *expr.If:
		if n.Else == nil {
			return false
		}
		then := false
		for _, st := range n.Then.Stmts {
			if terminates(st) {
				then = true
			}
		}
		return then && terminates(n.Else)
	}
	return false
}

func (g *gen) stmt(s expr.Stmt, returns *ir.Type) {
	switch n := s.(type) {
	case *expr.Block:
		g.emit("{\n")
		g.block(n, returns)
		g.emit("}\n")
	case *expr.Let:
		v := unparen(g.expr(n.Value))
		if untypedInt(n.Value) {
			v = "int64(" + v + ")" // untyped constants would make the local an int
		}
		g.emit("%s := %s\n", local(n.Var), v)
		if !g.used[n.Var] {
			g.emit("_ = %s\n", local(n.Var))
		}
	case *expr.Assign:
		g.assign(n)
	case *expr.Mutate:
		g.mutate(n)
	case *expr.If:
		g.ifStmt(n, returns)
		g.emit("\n")
	case *expr.For:
		g.loop(false, g.domain(n.Domain), n.Var, n.Body, returns)
	case *expr.Choose:
		d := g.domain(n.Domain)
		if n.Domain.Kind == expr.DomSeq {
			d = "x.Distinct(" + d + ")" // one event per distinct choice (§8.2)
		}
		dom := fmt.Sprintf("x.Choose(%s, %s)", g.types.ref(n.Domain.Elem), d)
		g.loop(true, dom, n.Var, n.Body, returns)
	case *expr.Send:
		ch := n.Channel
		g.emit("x.Send(%d, %s, %s)\n", g.channelIndex(ch), g.expr(n.Dest), g.val(n.Msg, ch.Message))
	case *expr.Fail:
		g.emit("x.Fail(%s)\nreturn\n", strconv.Quote(n.Message))
	case *expr.Return:
		g.emit("x.Return(%s)\nreturn\n", g.val(n.Value, returns))
	default:
		panic(fmt.Sprintf("codegen: unsupported statement %T", s))
	}
}

// loop emits a for loop (choose false: ranging over an iter.Seq) or a
// choose (ranging over the one-element slice from x.Choose) binding v.
//
// Loops need no explicit stop check: every domain iterator of twinrt.Exec
// (Type, Each, Insts, and Distinct over them) polls before each element
// and ends once execution has stopped (model error, fail, return, blocked
// send, dead choice, or abort), and x.Choose returns nil when stopped. A
// fail or return also emits a Go return. twinrt's TestLoopsEndOnceStopped
// checks this for every iterator and stop kind.
func (g *gen) loop(choose bool, dom string, v *expr.Local, body *expr.Block, returns *ir.Type) {
	name, conv := local(v), ""
	switch {
	case !g.used[v]:
		name = ""
	case reprOf(v.Type) != rValue:
		conv = fmt.Sprintf("%s := %s\n", name, fromValue("v", v.Type))
		name = "v"
	}
	switch {
	case name == "":
		g.emit("for range %s {\n", dom)
	case choose:
		g.emit("for _, %s := range %s {\n", name, dom)
	default:
		g.emit("for %s := range %s {\n", name, dom)
	}
	g.emit("%s", conv)
	g.block(body, returns)
	g.emit("}\n")
}

func (g *gen) ifStmt(n *expr.If, returns *ir.Type) {
	g.emit("if %s {\n", unparen(g.expr(n.Cond)))
	g.block(n.Then, returns)
	g.emit("}")
	switch e := n.Else.(type) {
	case *expr.If:
		g.emit(" else ")
		g.ifStmt(e, returns)
	case *expr.Block:
		g.emit(" else {\n")
		g.block(e, returns)
		g.emit("}")
	}
}

// assign emits target = value.
func (g *gen) assign(n *expr.Assign) {
	t := &n.Target
	if t.Root.Kind == expr.VarLocal && len(t.Path) == 0 {
		if v, ok := n.Value.(*expr.Var); ok && v.Kind == expr.VarLocal && v.Local == t.Root.Local {
			return // self-assignment of a local: no effect
		}
		g.emit("%s = %s\n", local(t.Root.Local), unparen(g.expr(n.Value)))
		return
	}
	g.store(t, func(string) string { return g.val(n.Value, t.Type) })
}

// mutate emits add/remove/delete on a set or map location.
func (g *gen) mutate(n *expr.Mutate) {
	t := &n.Target
	g.store(t, func(cur string) string {
		switch n.Op {
		case expr.OpAdd:
			return fmt.Sprintf("%s.SetAdd(%s)", cur, g.val(n.Arg, t.Type.Elem))
		case expr.OpRemove:
			return fmt.Sprintf("%s.SetRemove(%s)", cur, g.val(n.Arg, t.Type.Elem))
		}
		return fmt.Sprintf("%s.MapDelete(%s)", cur, g.val(n.Arg, t.Type.Key))
	})
}

// store writes leaf(current value at the target) into the target, as a
// twinrt.Value rebuilt along the path.
func (g *gen) store(t *expr.Target, leaf func(cur string) string) {
	var root string
	switch t.Root.Kind {
	case expr.VarGlobal:
		root = fmt.Sprintf("x.V[%d]", g.globalIndex(t.Root.Global))
	case expr.VarState:
		root = stateRef(g.stateIndex(t.Root.Actor, t.Root.State))
	case expr.VarLocal:
		g.emit("%s = %s\n", local(t.Root.Local), g.path(local(t.Root.Local), t.Path, leaf))
		return
	default:
		panic("codegen: invalid assignment target " + t.Root.Name)
	}
	idx := strings.TrimSuffix(strings.TrimPrefix(root, "x.V["), "]")
	g.emit("x.Set(%s, %s)\n", idx, g.path(root, t.Path, leaf))
}

// path returns the Value of cur with leaf applied at the end of steps.
func (g *gen) path(cur string, steps []expr.Step, leaf func(cur string) string) string {
	if len(steps) == 0 {
		return leaf(cur)
	}
	s := steps[0]
	switch {
	case s.Key == nil:
		inner := g.path(fmt.Sprintf("%s.Field(%d)", cur, s.Field), steps[1:], leaf)
		return fmt.Sprintf("%s.WithField(%d, %s)", cur, s.Field, inner)
	case s.On.Kind == ir.KindMap:
		k := g.val(s.Key, s.On.Key)
		inner := g.path(fmt.Sprintf("%s.MapGet(%s)", cur, k), steps[1:], leaf)
		return fmt.Sprintf("%s.MapSet(%s, %s)", cur, k, inner)
	}
	i := g.int(s.Key)
	inner := g.path(fmt.Sprintf("x.Index(%s, %s)", cur, i), steps[1:], leaf)
	return fmt.Sprintf("x.SeqSet(%s, %s, %s)", cur, i, inner)
}

// untypedInt reports whether e lowers to an untyped Go integer constant.
func untypedInt(e expr.Expr) bool {
	switch n := e.(type) {
	case *expr.IntLit:
		return true
	case *expr.Var:
		return n.Kind == expr.VarConst && n.Const.Kind == ir.ConstInt
	case *expr.Call:
		return n.Builtin == expr.BCount
	}
	return false
}
