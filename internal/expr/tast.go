package expr

import (
	"github.com/dshills/faultline/internal/ir"
)

// Typed AST
//
// The checker turns every IR expression and statement block into the typed
// AST below. It is the only input to code generation (§7.1, G6): every
// identifier is resolved, every node carries its resolved type (an
// *ir.Type; ir.Type.RuntimeType converts to *twinrt.TypeRef), builtins are
// explicit node kinds, implicit conversions are explicit Coerce nodes, and
// no source text survives except the fail(...) message.
//
// Conventions for code generation:
//   - Int-typed expressions evaluate in int64. Arithmetic (Binary with
//     Add..Mod, Unary Neg) has type Int64 and must check int64 overflow
//     (model error "overflow") and division by zero ("div_zero").
//   - A value is range-checked (model error "range") exactly where the
//     checker inserted a Coerce with CoerceRange; Coerce with CoerceSome
//     wraps a value into an opt.
//   - Values have value semantics (§6.8.2): Let and Assign copy.
//   - Index on a map reads the zero value for an absent key; Index on a
//     sequence raises "index" when out of range.
//   - Pos fields are 1-based positions within the expression text.

// Int64 is the type of unbounded integer intermediates: arithmetic results,
// integer constants, len and count. It is assignable to every int type
// (with a range check).
var Int64 = &ir.Type{Kind: ir.KindInt, Lo: -1 << 63, Hi: 1<<63 - 1}

// BoolType is the bool type.
var BoolType = &ir.Type{Kind: ir.KindBool}

// IsInt64 reports whether t is the unbounded integer type.
func IsInt64(t *ir.Type) bool {
	return t != nil && t.Kind == ir.KindInt && t.Lo == Int64.Lo && t.Hi == Int64.Hi
}

// Pos is a 1-based position within an expression's text.
type Pos struct{ Line, Col int }

// Expr is a typed expression node.
type Expr interface {
	Type() *ir.Type
	Position() Pos
	exprNode()
}

type exprBase struct {
	T *ir.Type
	P Pos
}

// Type returns the node's resolved type.
func (b *exprBase) Type() *ir.Type { return b.T }

// Position returns the node's position in the expression text.
func (b *exprBase) Position() Pos { return b.P }
func (*exprBase) exprNode()       {}

// IntLit is an integer literal (type Int64).
type IntLit struct {
	exprBase
	Value int64
}

// BoolLit is true or false.
type BoolLit struct {
	exprBase
	Value bool
}

// EnumLit is an enum member of enum type T; Index is its declaration index.
type EnumLit struct {
	exprBase
	Name  string
	Index int
}

// NoneLit is `none` of type T (a ref or opt type).
type NoneLit struct{ exprBase }

// EmptyLit is `{}` of type T (a set, map, or seq type).
type EmptyLit struct{ exprBase }

// ZeroLit is the zero value of T (§6.3.1); it fills record-literal fields
// that were omitted.
type ZeroLit struct{ exprBase }

// VarKind classifies a resolved identifier.
type VarKind int

// Identifier kinds.
const (
	VarGlobal  VarKind = iota + 1 // Global
	VarState                      // the executing instance's state variable State
	VarParam                      // action parameter Param
	VarMessage                    // receive binding (the received message)
	VarLocal                      // let local, for/choose/quantifier variable (Local)
	VarSelf                       // self: the executing instance (ref<actor>)
	VarSender                     // sender of the received message (ref<channel.from>)
	VarConst                      // constant Const (Int64 or bool)
)

func (k VarKind) String() string {
	switch k {
	case VarGlobal:
		return "global"
	case VarState:
		return "state variable"
	case VarParam:
		return "parameter"
	case VarMessage:
		return "received message"
	case VarLocal:
		return "local"
	case VarSelf:
		return "self"
	case VarSender:
		return "sender"
	case VarConst:
		return "constant"
	}
	return "unknown"
}

// Var is a resolved identifier. Exactly one of Global, State, Param,
// Local, Const is set according to Kind (none for self, sender, message).
type Var struct {
	exprBase
	Kind   VarKind
	Name   string
	Global *ir.Variable
	State  *ir.Variable // with Actor
	Actor  *ir.Actor    // VarState, VarSelf: the executing actor
	Param  *ir.Param
	Local  *Local
	Const  *ir.Constant
}

// Local is a local variable: a let binding or a for/choose/quantifier
// variable. ID is unique within one checked body (codegen can name locals
// by ID); ReadOnly is true for loop and quantifier variables.
type Local struct {
	Name     string
	ID       int
	Type     *ir.Type
	ReadOnly bool
}

// At is `x@inst`: state variable Var of actor Actor read on instance Inst
// (a ref<Actor>; none raises model error "none_ref").
type At struct {
	exprBase
	Actor *ir.Actor
	Var   *ir.Variable
	Inst  Expr
}

// UnaryOp is a unary operator.
type UnaryOp int

// Unary operators.
const (
	Not UnaryOp = iota + 1 // bool
	Neg                    // int, result Int64
)

// Unary is a unary operation.
type Unary struct {
	exprBase
	Op UnaryOp
	X  Expr
}

// BinaryOp is a binary operator.
type BinaryOp int

// Binary operators. Add..Mod take ints and produce Int64; Lt..Ge take ints;
// Eq and Ne compare two values of the same type structurally (ints of any
// bounds compare numerically); And and Or short-circuit.
const (
	Add BinaryOp = iota + 1
	Sub
	Mul
	Div
	Mod
	Eq
	Ne
	Lt
	Le
	Gt
	Ge
	And
	Or
)

var binaryNames = map[BinaryOp]string{Add: "+", Sub: "-", Mul: "*", Div: "/", Mod: "%", Eq: "==", Ne: "!=", Lt: "<", Le: "<=", Gt: ">", Ge: ">=", And: "&&", Or: "||"}

func (o BinaryOp) String() string { return binaryNames[o] }

// Binary is a binary operation.
type Binary struct {
	exprBase
	Op   BinaryOp
	X, Y Expr
}

// Index is X[Key] on a map (X.Type().Kind == KindMap; absent keys read as
// the zero value) or a sequence (KindSeq; Key is an int, out of range
// raises "index").
type Index struct {
	exprBase
	X   Expr
	Key Expr
}

// Field is record field X.Name; Index is the field's declaration index.
type Field struct {
	exprBase
	X     Expr
	Name  string
	Index int
}

// RecordLit is a record literal of record type T. Fields has one entry per
// declared field, in declaration order (omitted fields are ZeroLit).
type RecordLit struct {
	exprBase
	Fields []Expr
}

// Builtin identifies a builtin function.
type Builtin int

// Expression builtins.
const (
	BLen       Builtin = iota + 1 // len(set|map|seq) Int64
	BHas                          // has(set|map, key) bool
	BHead                         // head(seq) elem; "seq_empty" when empty
	BTail                         // tail(seq) seq without its first element; "seq_empty" when empty
	BCount                        // count(actor) Int64 (Actor set)
	BIsNone                       // isnone(opt|ref) bool
	BSome                         // some(opt) elem; "none" when none
	BInstances                    // instances(actor) set<ref<actor>> (Actor set)
	BAppend                       // append(seq, elem) seq; "seq_full" beyond N
)

var builtinNames = map[Builtin]string{BLen: "len", BHas: "has", BHead: "head", BTail: "tail", BCount: "count", BIsNone: "isnone", BSome: "some", BInstances: "instances", BAppend: "append"}

func (b Builtin) String() string { return builtinNames[b] }

// Call is a builtin call. For BCount and BInstances, Actor names the actor
// and Args is empty.
type Call struct {
	exprBase
	Builtin Builtin
	Args    []Expr
	Actor   *ir.Actor
}

// DomainKind is the kind of an iteration domain (§6.3.3).
type DomainKind int

// Domain kinds.
const (
	DomType      DomainKind = iota + 1 // every value of Elem, in value order (lazy; immutable)
	DomSet                             // elements of the set X, in value order (snapshot)
	DomMapKeys                         // keys of the map X, in value order (snapshot)
	DomSeq                             // elements of the sequence X, in index order (snapshot)
	DomInstances                       // instances of Actor, by index
)

// Domain is what for, choose, all, and any iterate over. Elem is the type
// of the bound variable. X is the collection for DomSet/DomMapKeys/DomSeq;
// Actor for DomInstances. MaxSize is an upper bound on the number of
// values (the type's cardinality, the collection's maximum size, or the
// instance count), saturated at 2^31.
type Domain struct {
	Kind    DomainKind
	Elem    *ir.Type
	X       Expr
	Actor   *ir.Actor
	MaxSize int64
}

// Quant is all(v in D, Body) or any(v in D, Body); type bool.
type Quant struct {
	exprBase
	All    bool
	Var    *Local
	Domain Domain
	Body   Expr
}

// CoerceOp is an explicit conversion inserted at a store site.
type CoerceOp int

// Coercions.
const (
	CoerceRange CoerceOp = iota + 1 // int value stored into int type T: model error "range" if out of [T.Lo, T.Hi]
	CoerceSome                      // value wrapped into opt type T
)

// Coerce converts X to type T.
type Coerce struct {
	exprBase
	Op CoerceOp
	X  Expr
}

// Stmt is a typed statement node.
type Stmt interface {
	Position() Pos
	stmtNode()
}

type stmtBase struct{ P Pos }

// Position returns the statement's position in the block text.
func (s *stmtBase) Position() Pos { return s.P }
func (*stmtBase) stmtNode()       {}

// Block is a statement list with its own scope.
type Block struct {
	stmtBase
	Stmts []Stmt
}

// Let declares local Var = Value.
type Let struct {
	stmtBase
	Var   *Local
	Value Expr
}

// Target is an assignable location: Root (a VarGlobal, VarState, or
// VarLocal Var) followed by Path steps. Durable is true when Root is a
// durable variable; executing a write to it is a durable write (§6.8.3).
type Target struct {
	Root    *Var
	Path    []Step
	Type    *ir.Type // type of the location
	Durable bool
}

// Step is one step of a Target path: a record field (Key nil) or a map/seq
// index (Key set; On is the indexed collection's type).
type Step struct {
	Field int // field index when Key == nil
	Name  string
	Key   Expr
	On    *ir.Type
}

// Assign stores Value (already coerced to Target.Type) into Target.
type Assign struct {
	stmtBase
	Target Target
	Value  Expr
}

// CollOp is a set/map mutation.
type CollOp int

// Collection mutations.
const (
	OpAdd    CollOp = iota + 1 // add(set, Arg): Arg coerced to the element type
	OpRemove                   // remove(set, Arg)
	OpDelete                   // delete(map, Arg)
)

// Mutate is add/remove/delete on Target.
type Mutate struct {
	stmtBase
	Op     CollOp
	Target Target
	Arg    Expr
}

// If is a conditional; Else is nil, *Block, or *If.
type If struct {
	stmtBase
	Cond Expr
	Then *Block
	Else Stmt
}

// For iterates Var over a snapshot of Domain (§6.8.2).
type For struct {
	stmtBase
	Var    *Local
	Domain Domain
	Body   *Block
}

// Choose binds Var to an explorer-chosen value of Domain (§8.2) and runs
// Body once. Ordinal numbers the choose statements of one body in source
// order. An empty domain means no event exists for that path.
type Choose struct {
	stmtBase
	Var     *Local
	Domain  Domain
	Body    *Block
	Ordinal int
}

// Send appends Msg (coerced to the channel's message type) to the
// (self, Dest) queue of Channel. Dest is a ref<Channel.To>.
type Send struct {
	stmtBase
	Channel *ir.Channel
	Dest    Expr
	Msg     Expr
}

// Fail stops execution with a `fail` violation carrying Message.
type Fail struct {
	stmtBase
	Message string
}

// Return sets the action's result (coerced to its returns type) and stops
// execution.
type Return struct {
	stmtBase
	Value Expr
}
