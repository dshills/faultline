package expr

import (
	"go/ast"
	"go/token"
	"strconv"

	"github.com/dshills/faultline/internal/ir"
)

func (c *checker) block(list []ast.Stmt, p Pos) *Block {
	c.pushScope()
	defer c.popScope()
	b := &Block{stmtBase: stmtBase{P: p}}
	for _, s := range list {
		if st := c.stmt(s); st != nil {
			b.Stmts = append(b.Stmts, st)
		}
	}
	return b
}

func (c *checker) stmt(s ast.Stmt) Stmt {
	sb := stmtBase{P: c.pos(s)}
	switch x := s.(type) {
	case *ast.EmptyStmt:
		return nil
	case *ast.BlockStmt:
		return c.block(x.List, sb.P)
	case *ast.AssignStmt:
		if x.Tok == token.DEFINE {
			id := x.Lhs[0].(*ast.Ident)
			v := c.expr(x.Rhs[0], nil)
			if v == nil {
				return nil
			}
			l := c.declare(id, v.Type(), false)
			return &Let{stmtBase: sb, Var: l, Value: v}
		}
		tgt, ok := c.target(x.Lhs[0])
		if !ok {
			c.expr(x.Rhs[0], nil) // still report errors on the right-hand side
			return nil
		}
		v := c.exprAs(x.Rhs[0], tgt.Type)
		if v == nil {
			return nil
		}
		return &Assign{stmtBase: sb, Target: tgt, Value: v}
	case *ast.IfStmt:
		return c.ifStmt(x)
	case *ast.RangeStmt:
		return c.rangeStmt(x)
	case *ast.ReturnStmt:
		return c.returnStmt(x)
	case *ast.ExprStmt:
		return c.callStmt(x.X.(*ast.CallExpr), sb)
	}
	c.errorf(s, SafeNode, "%s is not allowed", nodeName(s))
	return nil
}

func (c *checker) ifStmt(x *ast.IfStmt) Stmt {
	cond := c.exprAs(x.Cond, BoolType)
	then := c.block(x.Body.List, c.pos(x.Body))
	out := &If{stmtBase: stmtBase{P: c.pos(x)}, Cond: cond, Then: then}
	switch e := x.Else.(type) {
	case *ast.BlockStmt:
		out.Else = c.block(e.List, c.pos(e))
	case *ast.IfStmt:
		if st := c.ifStmt(e); st != nil {
			out.Else = st
		}
	}
	if cond == nil {
		return nil
	}
	return out
}

func (c *checker) rangeStmt(x *ast.RangeStmt) Stmt {
	call := x.X.(*ast.CallExpr)
	isChoose := call.Fun.(*ast.Ident).Name == rwChoose
	d, ok := c.domain(call.Args[0])
	c.pushScope()
	defer c.popScope()
	var elem *ir.Type
	if ok {
		elem = d.Elem
	}
	v := c.declare(x.Key.(*ast.Ident), elem, true)
	if isChoose {
		ordinal := c.chooses
		c.chooses++
		body := c.block(x.Body.List, c.pos(x.Body))
		if !ok {
			return nil
		}
		return &Choose{stmtBase: stmtBase{P: c.pos(x)}, Var: v, Domain: d, Body: body, Ordinal: ordinal}
	}
	c.loopDepth++
	body := c.block(x.Body.List, c.pos(x.Body))
	c.loopDepth--
	if !ok {
		return nil
	}
	return &For{stmtBase: stmtBase{P: c.pos(x)}, Var: v, Domain: d, Body: body}
}

func (c *checker) returnStmt(x *ast.ReturnStmt) Stmt {
	switch {
	case c.kind != bodyEffect:
		c.errorf(x, TypePlacement, "return is only allowed in action effects")
		return nil
	case c.action.Returns == nil:
		c.errorf(x, TypeReturn, "action %s declares no returns type, so it must not return a value", c.action.Name)
		return nil
	case c.loopDepth > 0:
		c.errorf(x, TypePlacement, "return is not allowed inside a for loop")
		return nil
	case len(x.Results) != 1:
		c.errorf(x, TypeCheck, "return needs exactly one value")
		return nil
	}
	v := c.exprAs(x.Results[0], c.action.Returns)
	if v == nil {
		return nil
	}
	return &Return{stmtBase: stmtBase{P: c.pos(x)}, Value: v}
}

func (c *checker) callStmt(call *ast.CallExpr, sb stmtBase) Stmt {
	name := call.Fun.(*ast.Ident).Name
	args := call.Args
	switch name {
	case "fail":
		msg, err := strconv.Unquote(args[0].(*ast.BasicLit).Value)
		if err != nil {
			c.errorf(args[0], SafeParse, "invalid string literal")
			return nil
		}
		return &Fail{stmtBase: sb, Message: msg}
	case "send":
		return c.send(call, sb)
	case "add", "remove", "delete":
		tgt, ok := c.target(args[0])
		if !ok {
			return nil
		}
		t := tgt.Type
		var key *ir.Type
		op := OpAdd
		switch name {
		case "add", "remove":
			if t.Kind != ir.KindSet {
				c.errorf(args[0], TypeCheck, "%s needs a set, found %s", name, typeString(t))
				return nil
			}
			key = t.Elem
			if name == "remove" {
				op = OpRemove
			}
		default:
			if t.Kind != ir.KindMap {
				c.errorf(args[0], TypeCheck, "delete needs a map, found %s", typeString(t))
				return nil
			}
			key, op = t.Key, OpDelete
		}
		var arg Expr
		if op == OpAdd {
			arg = c.exprAs(args[1], key) // inserting is a store (§6.3.2)
		} else {
			arg = c.expr(args[1], key)
			if arg != nil && !Comparable(arg.Type(), key) {
				c.errorf(args[1], TypeCheck, "%s needs a value of type %s, found %s", name, typeString(key), typeString(arg.Type()))
				arg = nil
			}
		}
		if arg == nil {
			return nil
		}
		return &Mutate{stmtBase: sb, Op: op, Target: tgt, Arg: arg}
	}
	if c.expr(call, nil) != nil {
		c.errorf(call, TypeCheck, "the result of %s is not used", name)
	}
	return nil
}

func (c *checker) send(call *ast.CallExpr, sb stmtBase) Stmt {
	args := call.Args
	id, ok := args[0].(*ast.Ident)
	var ch *ir.Channel
	if ok && !c.valueName(id.Name) {
		ch = c.m.channels[id.Name]
	}
	if ch == nil {
		c.errorf(args[0], TypeCheck, "send needs a channel name as its first argument")
		return nil
	}
	if ch.From != c.actor.Name {
		c.errorf(args[0], TypeCheck, "channel %s carries messages from %s; actor %s cannot send on it", ch.Name, ch.From, c.actor.Name)
		return nil
	}
	to := c.m.actors[ch.To]
	if to == nil || ch.Message == nil {
		return nil
	}
	dest := c.exprAs(args[1], &ir.Type{Kind: ir.KindRef, Actor: to.Name, Count: to.Count})
	msg := c.exprAs(args[2], ch.Message)
	if dest == nil || msg == nil {
		return nil
	}
	return &Send{stmtBase: sb, Channel: ch, Dest: dest, Msg: msg}
}

// target checks an assignable location (V-TYPE-4) and records the write.
func (c *checker) target(e ast.Expr) (Target, bool) {
	switch x := e.(type) {
	case *ast.ParenExpr:
		return c.target(x.X)
	case *ast.Ident:
		name := x.Name
		if b := c.lookupLocal(name); b != nil {
			if b.kind != VarLocal || b.local.ReadOnly {
				what := b.kind.String()
				if b.kind == VarLocal {
					what = "loop variable"
				}
				c.errorf(x, TypeWrite, "cannot assign to %s %s", what, name)
				return Target{}, false
			}
			root := &Var{exprBase: c.base(x, b.typ), Kind: VarLocal, Name: name, Local: b.local}
			return Target{Root: root, Type: b.typ}, true
		}
		if c.hasActor() {
			if sv := c.actor.StateVar(name); sv != nil && sv.Type != nil {
				c.writes[VarRef{Actor: c.actor.Name, Name: name}] = true
				root := &Var{exprBase: c.base(x, sv.Type), Kind: VarState, Name: name, State: sv, Actor: c.actor}
				return Target{Root: root, Type: sv.Type, Durable: sv.Durability == ir.Durable}, true
			}
		}
		if g := c.m.globals[name]; g != nil && g.Type != nil {
			c.writes[VarRef{Name: name}] = true
			root := &Var{exprBase: c.base(x, g.Type), Kind: VarGlobal, Name: name, Global: g}
			return Target{Root: root, Type: g.Type, Durable: g.Durability == ir.Durable}, true
		}
		switch {
		case name == "self" || name == "sender" || c.m.consts[name] != nil || c.m.members[name] || name == "none" || name == "true" || name == "false":
			c.errorf(x, TypeWrite, "cannot assign to %s", name)
		case len(c.m.stateOf[name]) > 0:
			c.errorf(x, TypeWrite, "%s is state of another actor; instances may only write their own state", name)
		default:
			c.errorf(x, SafeIdent, "undefined: %s", name)
		}
		return Target{}, false
	case *ast.IndexExpr:
		base, ok := c.target(x.X)
		if !ok {
			return base, false
		}
		t := base.Type
		switch t.Kind {
		case ir.KindMap:
			k := c.exprAs(x.Index, t.Key) // a map key in an assignment is a store
			if k == nil {
				return base, false
			}
			base.Path = append(base.Path, Step{Key: k, On: t})
			base.Type = t.Elem
		case ir.KindSeq:
			k := c.expr(x.Index, nil)
			if k == nil {
				return base, false
			}
			if k.Type().Kind != ir.KindInt {
				c.errorf(x.Index, TypeCheck, "sequence index must be an int, found %s", typeString(k.Type()))
				return base, false
			}
			base.Path = append(base.Path, Step{Key: k, On: t})
			base.Type = t.Elem
		default:
			c.errorf(x, TypeCheck, "cannot index a value of type %s (only maps and sequences)", typeString(t))
			return base, false
		}
		return base, true
	case *ast.SelectorExpr:
		base, ok := c.target(x.X)
		if !ok {
			return base, false
		}
		t := base.Type
		if t.Kind != ir.KindRecord {
			c.errorf(x, TypeCheck, "type %s has no field %s", typeString(t), x.Sel.Name)
			return base, false
		}
		i := t.FieldIndex(x.Sel.Name)
		if i < 0 {
			c.errorf(x.Sel, TypeCheck, "type %s has no field %s", typeString(t), x.Sel.Name)
			return base, false
		}
		base.Path = append(base.Path, Step{Field: i, Name: x.Sel.Name, On: t})
		base.Type = t.Fields[i].Type
		return base, true
	case *ast.CallExpr:
		if fn, ok := x.Fun.(*ast.Ident); ok && fn.Name == "at" {
			c.errorf(x, TypeWrite, "cannot write another instance's state (x@inst is read-only)")
			return Target{}, false
		}
	}
	c.errorf(e, TypeWrite, "cannot assign to this expression")
	return Target{}, false
}

// --- init literals ----------------------------------------------------------

// isLiteral reports whether e is an init literal: an integer (optionally
// negated), true/false, none, an enum member, a constant, {}, or a record
// literal of literals.
func isLiteral(e ast.Expr) bool {
	switch x := e.(type) {
	case *ast.ParenExpr:
		return isLiteral(x.X)
	case *ast.BasicLit:
		return true
	case *ast.UnaryExpr:
		_, ok := x.X.(*ast.BasicLit)
		return ok && x.Op == token.SUB
	case *ast.Ident:
		return true // resolution rejects variables
	case *ast.CallExpr:
		fn, ok := x.Fun.(*ast.Ident)
		return ok && fn.Name == "empty"
	case *ast.CompositeLit:
		for _, el := range x.Elts {
			if kv, ok := el.(*ast.KeyValueExpr); !ok || !isLiteral(kv.Value) {
				return false
			}
		}
		return true
	}
	return false
}

func (c *checker) checkInit(v *ir.Variable) Expr {
	if !c.parse(ModeExpr) {
		return nil
	}
	if !isLiteral(c.parsed.Expr) {
		c.errorf(c.parsed.Expr, TypeCheck, "init must be a literal")
		return nil
	}
	x := c.exprAs(c.parsed.Expr, v.Type)
	if x == nil {
		return nil
	}
	c.checkConstRanges(x)
	return x
}

// checkConstRanges reports statically out-of-range init values.
func (c *checker) checkConstRanges(x Expr) {
	switch n := x.(type) {
	case *Coerce:
		if n.Op == CoerceRange {
			if v, ok := constInt(n.X); ok && (v < n.T.Lo || v > n.T.Hi) {
				c.report(n.P, TypeCheck, "value %d is outside %s", v, typeString(n.T))
			}
		}
		c.checkConstRanges(n.X)
	case *RecordLit:
		for _, f := range n.Fields {
			c.checkConstRanges(f)
		}
	}
}

func constInt(x Expr) (int64, bool) {
	switch n := x.(type) {
	case *IntLit:
		return n.Value, true
	case *Var:
		if n.Kind == VarConst && n.Const.Kind == ir.ConstInt {
			return n.Const.Int, true
		}
	case *Unary:
		if v, ok := constInt(n.X); ok && n.Op == Neg && v != -1<<63 {
			return -v, true
		}
	}
	return 0, false
}
