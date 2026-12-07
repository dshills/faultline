package expr

import (
	"fmt"
	"go/ast"
	"go/token"
	"math"
	"strconv"

	"github.com/dshills/faultline/internal/ir"
)

// binding is a name bound in a local scope.
type binding struct {
	kind  VarKind // VarParam, VarMessage, or VarLocal
	param *ir.Param
	local *Local
	typ   *ir.Type
}

// checker type-checks one body (expression or block).
type checker struct {
	m      *modelInfo
	kind   bodyKind
	path   string
	src    *ir.Expr
	parsed *Parsed
	diags  *[]Diagnostic

	actor  *ir.Actor
	action *ir.Action
	recv   *ir.Channel

	scopes    []map[string]*binding
	nlocals   int
	loopDepth int
	chooses   int

	reads  map[VarRef]bool
	writes map[VarRef]bool
}

func (c *checker) report(p Pos, id, format string, args ...any) {
	d := Diagnostic{ID: id, Severity: Error, Path: c.path, Line: p.Line, Col: p.Col, Msg: fmt.Sprintf(format, args...)}
	if c.src != nil {
		d.File = c.src.PosAt(p.Line, p.Col)
	}
	*c.diags = append(*c.diags, d)
}

func (c *checker) pos(n ast.Node) Pos {
	l, col := c.parsed.Pos(n.Pos())
	return Pos{Line: l, Col: col}
}

func (c *checker) errorf(n ast.Node, id, format string, args ...any) {
	c.report(c.pos(n), id, format, args...)
}

// parse parses the body text, reporting parse and allow-list diagnostics.
func (c *checker) parse(mode Mode) bool {
	p, ds := Parse(c.src.Text, mode)
	for _, d := range ds {
		c.report(Pos{Line: d.Line, Col: d.Col}, d.ID, "%s", d.Msg)
	}
	c.parsed = p
	return p != nil
}

func (c *checker) checkBool() Expr {
	if !c.parse(ModeExpr) {
		return nil
	}
	return c.exprAs(c.parsed.Expr, BoolType)
}

func (c *checker) checkBlock() *Block {
	if !c.parse(ModeBlock) {
		return nil
	}
	n := len(*c.diags)
	b := c.block(c.parsed.Body.List, c.pos(c.parsed.Body))
	if len(*c.diags) > n {
		return nil
	}
	return b
}

// --- scopes -------------------------------------------------------------

func (c *checker) pushScope() { c.scopes = append(c.scopes, map[string]*binding{}) }
func (c *checker) popScope()  { c.scopes = c.scopes[:len(c.scopes)-1] }

func (c *checker) bind(name string, b *binding) {
	c.scopes[len(c.scopes)-1][name] = b
}

func (c *checker) lookupLocal(name string) *binding {
	for i := len(c.scopes) - 1; i >= 0; i-- {
		if b, ok := c.scopes[i][name]; ok {
			return b
		}
	}
	return nil
}

// declare introduces a local, rejecting names that shadow anything (V-TYPE-1).
func (c *checker) declare(id *ast.Ident, t *ir.Type, readOnly bool) *Local {
	name := id.Name
	if c.lookupLocal(name) != nil || c.isModelName(name) || ReservedNames[name] {
		c.errorf(id, TypeNames, "%s is already declared or reserved; choose another name", name)
	}
	l := &Local{Name: name, ID: c.nlocals, Type: t, ReadOnly: readOnly}
	c.nlocals++
	c.bind(name, &binding{kind: VarLocal, local: l, typ: t})
	return l
}

func (c *checker) isModelName(name string) bool {
	m := c.m
	if m.types[name] != nil || m.consts[name] != nil || m.globals[name] != nil || m.actors[name] != nil ||
		m.channels[name] != nil || len(m.stateOf[name]) > 0 || m.members[name] {
		return true
	}
	return false
}

func (c *checker) hasActor() bool {
	return c.actor != nil && (c.kind == bodyGuard || c.kind == bodyEffect || c.kind == bodyOnRestart)
}

// valueName reports whether name resolves to a value binding (so it is not
// an enum member, none, or a type name here).
func (c *checker) valueName(name string) bool {
	if c.lookupLocal(name) != nil {
		return true
	}
	if c.hasActor() && (name == "self" || c.actor.StateVar(name) != nil) {
		return true
	}
	if name == "sender" && c.recv != nil {
		return true
	}
	return c.m.globals[name] != nil || c.m.consts[name] != nil
}

// contextual reports whether e needs an expected type to be typed: none,
// {} (empty()), or an enum member.
func (c *checker) contextual(e ast.Expr) bool {
	for {
		p, ok := e.(*ast.ParenExpr)
		if !ok {
			break
		}
		e = p.X
	}
	switch x := e.(type) {
	case *ast.Ident:
		if c.valueName(x.Name) {
			return false
		}
		return x.Name == "none" || c.m.members[x.Name]
	case *ast.CallExpr:
		fn, ok := x.Fun.(*ast.Ident)
		return ok && fn.Name == "empty"
	}
	return false
}

func (c *checker) read(actor, name string) {
	c.reads[VarRef{Actor: actor, Name: name}] = true
}

// --- expressions ----------------------------------------------------------

// exprAs checks e and converts it to type to for a store or a typed
// position (V-TYPE-3 on mismatch).
func (c *checker) exprAs(e ast.Expr, to *ir.Type) Expr {
	x := c.expr(e, to)
	if x == nil || to == nil {
		return nil
	}
	if to.Kind == ir.KindBool && x.Type().Kind != ir.KindBool {
		c.errorf(e, TypeCheck, "expected a bool expression, found %s", typeString(x.Type()))
		return nil
	}
	y := coerceTo(x, to)
	if y == nil {
		c.errorf(e, TypeCheck, "cannot use value of type %s as %s", typeString(x.Type()), typeString(to))
	}
	return y
}

func (c *checker) base(e ast.Node, t *ir.Type) exprBase { return exprBase{T: t, P: c.pos(e)} }

// expr checks e. want is a type hint used for contextual literals (none,
// {}, enum members); callers still convert with coerceTo. It returns nil
// after reporting an error.
func (c *checker) expr(e ast.Expr, want *ir.Type) Expr {
	switch x := e.(type) {
	case *ast.ParenExpr:
		return c.expr(x.X, want)
	case *ast.BasicLit:
		v, err := strconv.ParseInt(x.Value, 10, 64)
		if err != nil {
			c.errorf(x, TypeCheck, "integer literal %s out of range", x.Value)
			return nil
		}
		return &IntLit{exprBase: c.base(x, Int64), Value: v}
	case *ast.Ident:
		return c.ident(x, want)
	case *ast.UnaryExpr:
		return c.unary(x)
	case *ast.BinaryExpr:
		return c.binary(x)
	case *ast.SelectorExpr:
		r := c.expr(x.X, nil)
		if r == nil {
			return nil
		}
		t := r.Type()
		if t.Kind != ir.KindRecord {
			c.errorf(x, TypeCheck, "%s has no field %s (type %s is not a record)", exprString(x.X), x.Sel.Name, typeString(t))
			return nil
		}
		i := t.FieldIndex(x.Sel.Name)
		if i < 0 {
			c.errorf(x.Sel, TypeCheck, "type %s has no field %s", typeString(t), x.Sel.Name)
			return nil
		}
		return &Field{exprBase: c.base(x.Sel, t.Fields[i].Type), X: r, Name: x.Sel.Name, Index: i}
	case *ast.IndexExpr:
		return c.index(x)
	case *ast.CallExpr:
		return c.call(x, want)
	case *ast.CompositeLit:
		return c.recordLit(x)
	}
	c.errorf(e, SafeNode, "%s is not allowed", nodeName(e))
	return nil
}

func (c *checker) ident(x *ast.Ident, want *ir.Type) Expr {
	name := x.Name
	if b := c.lookupLocal(name); b != nil {
		v := &Var{exprBase: c.base(x, b.typ), Kind: b.kind, Name: name, Param: b.param, Local: b.local}
		return v
	}
	if c.hasActor() {
		if name == "self" {
			return &Var{exprBase: c.base(x, &ir.Type{Kind: ir.KindRef, Actor: c.actor.Name, Count: c.actor.Count}), Kind: VarSelf, Name: name, Actor: c.actor}
		}
		if name == "sender" && c.recv != nil {
			from := c.m.actors[c.recv.From]
			if from == nil {
				c.errorf(x, TypeCheck, "channel %s has an unknown sender actor", c.recv.Name)
				return nil
			}
			return &Var{exprBase: c.base(x, &ir.Type{Kind: ir.KindRef, Actor: from.Name, Count: from.Count}), Kind: VarSender, Name: name}
		}
		if sv := c.actor.StateVar(name); sv != nil && sv.Type != nil {
			c.read(c.actor.Name, name)
			return &Var{exprBase: c.base(x, sv.Type), Kind: VarState, Name: name, State: sv, Actor: c.actor}
		}
	}
	if g := c.m.globals[name]; g != nil && g.Type != nil {
		if c.kind == bodyInit {
			c.errorf(x, TypeCheck, "init must be a literal; %s is a variable", name)
			return nil
		}
		c.read("", name)
		return &Var{exprBase: c.base(x, g.Type), Kind: VarGlobal, Name: name, Global: g}
	}
	if k := c.m.consts[name]; k != nil {
		t := Int64
		if k.Kind == ir.ConstBool {
			t = BoolType
		}
		return &Var{exprBase: c.base(x, t), Kind: VarConst, Name: name, Const: k}
	}
	switch name {
	case "true", "false":
		return &BoolLit{exprBase: c.base(x, BoolType), Value: name == "true"}
	case "none":
		if want == nil || (want.Kind != ir.KindRef && want.Kind != ir.KindOpt) {
			c.errorf(x, TypeCheck, "cannot infer the type of none here (it needs a ref or opt context)")
			return nil
		}
		return &NoneLit{exprBase: c.base(x, want)}
	case "self":
		c.errorf(x, TypeCheck, "self is only available in actions and on_restart")
		return nil
	case "sender":
		c.errorf(x, TypeCheck, "sender is only available in receive actions")
		return nil
	}
	if c.m.members[name] {
		return c.enumLit(x, want)
	}
	switch {
	case len(c.m.stateOf[name]) > 0:
		c.errorf(x, TypeCheck, "%s is state of actor %s; read it as %s@inst", name, c.m.stateOf[name][0].Name, name)
	case c.m.types[name] != nil:
		c.errorf(x, TypeCheck, "type %s used as a value", name)
	case c.m.actors[name] != nil:
		c.errorf(x, TypeCheck, "actor %s used as a value; use instances(%s) or count(%s)", name, name, name)
	case c.m.channels[name] != nil:
		c.errorf(x, TypeCheck, "channel %s used as a value", name)
	default:
		c.errorf(x, SafeIdent, "undefined: %s", name)
	}
	return nil
}

func (c *checker) enumLit(x *ast.Ident, want *ir.Type) Expr {
	name := x.Name
	if want != nil && want.Kind == ir.KindEnum {
		for i, m := range want.Members {
			if m == name {
				return &EnumLit{exprBase: c.base(x, want), Name: name, Index: i}
			}
		}
	}
	var found *ir.Type
	idx := -1
	for _, e := range c.m.enums {
		for i, m := range e.Members {
			if m == name {
				if found != nil {
					c.errorf(x, TypeCheck, "enum member %s belongs to several enum types; its type cannot be inferred here", name)
					return nil
				}
				found, idx = e, i
			}
		}
	}
	return &EnumLit{exprBase: c.base(x, found), Name: name, Index: idx}
}

func (c *checker) unary(x *ast.UnaryExpr) Expr {
	if x.Op == token.SUB {
		if lit, ok := x.X.(*ast.BasicLit); ok && lit.Value == "9223372036854775808" {
			return &IntLit{exprBase: c.base(x, Int64), Value: math.MinInt64}
		}
	}
	v := c.expr(x.X, nil)
	if v == nil {
		return nil
	}
	if x.Op == token.NOT {
		if v.Type().Kind != ir.KindBool {
			c.errorf(x, TypeCheck, "operator ! needs a bool, found %s", typeString(v.Type()))
			return nil
		}
		return &Unary{exprBase: c.base(x, BoolType), Op: Not, X: v}
	}
	if v.Type().Kind != ir.KindInt {
		c.errorf(x, TypeCheck, "operator - needs an int, found %s", typeString(v.Type()))
		return nil
	}
	return &Unary{exprBase: c.base(x, Int64), Op: Neg, X: v}
}

var binaryOps = map[token.Token]BinaryOp{
	token.ADD: Add, token.SUB: Sub, token.MUL: Mul, token.QUO: Div, token.REM: Mod,
	token.EQL: Eq, token.NEQ: Ne, token.LSS: Lt, token.LEQ: Le, token.GTR: Gt, token.GEQ: Ge,
	token.LAND: And, token.LOR: Or,
}

func (c *checker) binary(x *ast.BinaryExpr) Expr {
	op := binaryOps[x.Op]
	if op == Eq || op == Ne {
		var l, r Expr
		if c.contextual(x.X) && !c.contextual(x.Y) {
			r = c.expr(x.Y, nil)
			if r == nil {
				return nil
			}
			l = c.expr(x.X, r.Type())
		} else {
			l = c.expr(x.X, nil)
			if l == nil {
				return nil
			}
			r = c.expr(x.Y, l.Type())
		}
		if l == nil || r == nil {
			return nil
		}
		if !Comparable(l.Type(), r.Type()) {
			c.errorf(x, TypeCheck, "cannot compare %s with %s", typeString(l.Type()), typeString(r.Type()))
			return nil
		}
		return &Binary{exprBase: c.base(x, BoolType), Op: op, X: l, Y: r}
	}
	l := c.expr(x.X, nil)
	r := c.expr(x.Y, nil)
	if l == nil || r == nil {
		return nil
	}
	switch op {
	case And, Or:
		if l.Type().Kind != ir.KindBool || r.Type().Kind != ir.KindBool {
			c.errorf(x, TypeCheck, "operator %s needs bool operands, found %s and %s", op, typeString(l.Type()), typeString(r.Type()))
			return nil
		}
		return &Binary{exprBase: c.base(x, BoolType), Op: op, X: l, Y: r}
	case Lt, Le, Gt, Ge:
		if l.Type().Kind != ir.KindInt || r.Type().Kind != ir.KindInt {
			c.errorf(x, TypeCheck, "operator %s orders ints only, found %s and %s", op, typeString(l.Type()), typeString(r.Type()))
			return nil
		}
		return &Binary{exprBase: c.base(x, BoolType), Op: op, X: l, Y: r}
	}
	if l.Type().Kind != ir.KindInt || r.Type().Kind != ir.KindInt {
		c.errorf(x, TypeCheck, "operator %s needs int operands, found %s and %s", op, typeString(l.Type()), typeString(r.Type()))
		return nil
	}
	return &Binary{exprBase: c.base(x, Int64), Op: op, X: l, Y: r}
}

func (c *checker) index(x *ast.IndexExpr) Expr {
	coll := c.expr(x.X, nil)
	if coll == nil {
		return nil
	}
	t := coll.Type()
	switch t.Kind {
	case ir.KindMap:
		k := c.expr(x.Index, t.Key)
		if k == nil {
			return nil
		}
		if !Comparable(k.Type(), t.Key) {
			c.errorf(x.Index, TypeCheck, "map key must be %s, found %s", typeString(t.Key), typeString(k.Type()))
			return nil
		}
		return &Index{exprBase: c.base(x, t.Elem), X: coll, Key: k}
	case ir.KindSeq:
		k := c.expr(x.Index, nil)
		if k == nil {
			return nil
		}
		if k.Type().Kind != ir.KindInt {
			c.errorf(x.Index, TypeCheck, "sequence index must be an int, found %s", typeString(k.Type()))
			return nil
		}
		return &Index{exprBase: c.base(x, t.Elem), X: coll, Key: k}
	}
	c.errorf(x, TypeCheck, "cannot index a value of type %s (only maps and sequences)", typeString(t))
	return nil
}

func (c *checker) recordLit(x *ast.CompositeLit) Expr {
	name := x.Type.(*ast.Ident).Name // allow-list guarantees an Ident
	d := c.m.types[name]
	if d == nil || d.Type == nil || d.Type.Kind != ir.KindRecord {
		c.errorf(x.Type, TypeCheck, "%s is not a declared record type", name)
		return nil
	}
	t := d.Type
	fields := make([]Expr, len(t.Fields))
	ok := true
	for _, el := range x.Elts {
		kv := el.(*ast.KeyValueExpr)
		key := kv.Key.(*ast.Ident).Name
		i := t.FieldIndex(key)
		if i < 0 {
			c.errorf(kv.Key, TypeCheck, "type %s has no field %s", name, key)
			ok = false
			continue
		}
		if fields[i] != nil {
			c.errorf(kv.Key, TypeCheck, "duplicate field %s in record literal", key)
			ok = false
			continue
		}
		v := c.exprAs(kv.Value, t.Fields[i].Type)
		if v == nil {
			ok = false
			continue
		}
		fields[i] = v
	}
	if !ok {
		return nil
	}
	for i := range fields {
		if fields[i] == nil {
			fields[i] = &ZeroLit{exprBase: c.base(x, t.Fields[i].Type)}
		}
	}
	return &RecordLit{exprBase: c.base(x, t), Fields: fields}
}

func (c *checker) actorArg(e ast.Expr, fn string) *ir.Actor {
	id, ok := e.(*ast.Ident)
	if ok && !c.valueName(id.Name) {
		if a := c.m.actors[id.Name]; a != nil {
			return a
		}
	}
	c.errorf(e, TypeCheck, "%s takes an actor name", fn)
	return nil
}

func (c *checker) call(x *ast.CallExpr, want *ir.Type) Expr {
	name := x.Fun.(*ast.Ident).Name // allow-list guarantees an Ident
	args := x.Args
	switch name {
	case "delete", "add", "remove", "send", "fail":
		c.errorf(x, TypePlacement, "%s can only be used as a statement in an effect or on_restart", name)
		return nil
	case "empty":
		if want == nil || (want.Kind != ir.KindSet && want.Kind != ir.KindMap && want.Kind != ir.KindSeq) {
			c.errorf(x, TypeCheck, "cannot infer the type of {} here (it needs a set, map, or sequence context)")
			return nil
		}
		return &EmptyLit{exprBase: c.base(x, want)}
	case "count", "instances":
		a := c.actorArg(args[0], name)
		if a == nil {
			return nil
		}
		if name == "count" {
			return &Call{exprBase: c.base(x, Int64), Builtin: BCount, Actor: a}
		}
		t := &ir.Type{Kind: ir.KindSet, Elem: &ir.Type{Kind: ir.KindRef, Actor: a.Name, Count: a.Count}}
		return &Call{exprBase: c.base(x, t), Builtin: BInstances, Actor: a}
	case "at":
		return c.at(x)
	case rwAll, rwAny:
		return c.quant(x)
	}
	arg := c.expr(args[0], nil)
	if arg == nil {
		return nil
	}
	t := arg.Type()
	bad := func(what string) Expr {
		c.errorf(args[0], TypeCheck, "%s needs %s, found %s", name, what, typeString(t))
		return nil
	}
	switch name {
	case "len":
		if t.Kind != ir.KindSet && t.Kind != ir.KindMap && t.Kind != ir.KindSeq {
			return bad("a set, map, or sequence")
		}
		return &Call{exprBase: c.base(x, Int64), Builtin: BLen, Args: []Expr{arg}}
	case "has":
		var key *ir.Type
		switch t.Kind {
		case ir.KindSet:
			key = t.Elem
		case ir.KindMap:
			key = t.Key
		default:
			return bad("a set or map")
		}
		k := c.expr(args[1], key)
		if k == nil {
			return nil
		}
		if !Comparable(k.Type(), key) {
			c.errorf(args[1], TypeCheck, "has needs a key of type %s, found %s", typeString(key), typeString(k.Type()))
			return nil
		}
		return &Call{exprBase: c.base(x, BoolType), Builtin: BHas, Args: []Expr{arg, k}}
	case "head", "tail":
		if t.Kind != ir.KindSeq {
			return bad("a sequence")
		}
		if name == "head" {
			return &Call{exprBase: c.base(x, t.Elem), Builtin: BHead, Args: []Expr{arg}}
		}
		return &Call{exprBase: c.base(x, t), Builtin: BTail, Args: []Expr{arg}}
	case "isnone":
		if t.Kind != ir.KindOpt && t.Kind != ir.KindRef {
			return bad("an opt or ref")
		}
		return &Call{exprBase: c.base(x, BoolType), Builtin: BIsNone, Args: []Expr{arg}}
	case "some":
		if t.Kind != ir.KindOpt {
			return bad("an opt")
		}
		return &Call{exprBase: c.base(x, t.Elem), Builtin: BSome, Args: []Expr{arg}}
	case "append":
		if t.Kind != ir.KindSeq {
			return bad("a sequence")
		}
		v := c.exprAs(args[1], t.Elem)
		if v == nil {
			return nil
		}
		return &Call{exprBase: c.base(x, t), Builtin: BAppend, Args: []Expr{arg, v}}
	}
	c.errorf(x, SafeCall, "%s is not a builtin function", name)
	return nil
}

func (c *checker) at(x *ast.CallExpr) Expr {
	if c.kind == bodyInit {
		c.errorf(x, TypeCheck, "init must be a literal; x@inst reads a variable")
		return nil
	}
	id, ok := x.Args[0].(*ast.Ident)
	if !ok {
		c.errorf(x.Args[0], TypeCheck, "x@inst needs a state variable name before @")
		return nil
	}
	inst := c.expr(x.Args[1], nil)
	if inst == nil {
		return nil
	}
	it := inst.Type()
	if it.Kind != ir.KindRef {
		c.errorf(x.Args[1], TypeCheck, "the instance after @ must be a ref, found %s", typeString(it))
		return nil
	}
	a := c.m.actors[it.Actor]
	if a == nil {
		return nil
	}
	sv := a.StateVar(id.Name)
	if sv == nil || sv.Type == nil {
		c.errorf(id, TypeCheck, "actor %s has no state variable %s", a.Name, id.Name)
		return nil
	}
	c.read(a.Name, sv.Name)
	return &At{exprBase: c.base(x, sv.Type), Actor: a, Var: sv, Inst: inst}
}

// domain checks the domain D of for, choose, all, and any (§6.8.2): a type
// name, instances(actor), or a set, map (keys), or sequence value.
func (c *checker) domain(e ast.Expr) (Domain, bool) {
	if id, ok := e.(*ast.Ident); ok && !c.valueName(id.Name) {
		if d := c.m.types[id.Name]; d != nil && d.Type != nil {
			return Domain{Kind: DomType, Elem: d.Type, MaxSize: cardinality(d.Type)}, true
		}
		if id.Name == "bool" {
			return Domain{Kind: DomType, Elem: BoolType, MaxSize: 2}, true
		}
	}
	if call, ok := e.(*ast.CallExpr); ok {
		if fn, ok := call.Fun.(*ast.Ident); ok && fn.Name == "instances" {
			a := c.actorArg(call.Args[0], "instances")
			if a == nil {
				return Domain{}, false
			}
			return Domain{Kind: DomInstances, Elem: &ir.Type{Kind: ir.KindRef, Actor: a.Name, Count: a.Count}, Actor: a, MaxSize: int64(a.Count)}, true
		}
	}
	v := c.expr(e, nil)
	if v == nil {
		return Domain{}, false
	}
	t := v.Type()
	switch t.Kind {
	case ir.KindSet:
		return Domain{Kind: DomSet, Elem: t.Elem, X: v, MaxSize: maxCollectionSize(t)}, true
	case ir.KindMap:
		return Domain{Kind: DomMapKeys, Elem: t.Key, X: v, MaxSize: maxCollectionSize(t)}, true
	case ir.KindSeq:
		return Domain{Kind: DomSeq, Elem: t.Elem, X: v, MaxSize: maxCollectionSize(t)}, true
	}
	c.errorf(e, TypeCheck, "cannot iterate over %s; use a type name, a set, a map, a sequence, or instances(actor)", typeString(t))
	return Domain{}, false
}

func (c *checker) quant(x *ast.CallExpr) Expr {
	d, ok := c.domain(x.Args[0])
	if !ok {
		return nil
	}
	c.pushScope()
	defer c.popScope()
	v := c.declare(x.Args[1].(*ast.Ident), d.Elem, true)
	body := c.exprAs(x.Args[2], BoolType)
	if body == nil {
		return nil
	}
	name := x.Fun.(*ast.Ident).Name
	return &Quant{exprBase: c.base(x, BoolType), All: name == rwAll, Var: v, Domain: d, Body: body}
}

// exprString renders a short source form of e for messages.
func exprString(e ast.Expr) string {
	switch x := e.(type) {
	case *ast.Ident:
		return x.Name
	case *ast.SelectorExpr:
		return exprString(x.X) + "." + x.Sel.Name
	case *ast.IndexExpr:
		return exprString(x.X) + "[...]"
	case *ast.CallExpr:
		return exprString(x.Fun) + "(...)"
	}
	return "expression"
}
