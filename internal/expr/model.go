package expr

import (
	"fmt"
	"go/token"

	"github.com/dshills/faultline/internal/ir"
)

// Checked is the typed form of every expression and statement block of a
// twin. Slices are parallel to the corresponding ir.Twin lists. It is the
// input to code generation.
type Checked struct {
	Twin       *ir.Twin
	Actions    []*ActionBody // parallel to Twin.Actions
	OnRestart  []*Body       // parallel to Twin.Actors; nil when absent
	Invariants []Expr        // parallel to Twin.Invariants
	Terminal   Expr          // nil when absent (false)
	// GlobalInits and StateInits hold typed init literals (already coerced
	// to the variable type); nil means the zero value.
	GlobalInits []Expr
	StateInits  [][]Expr // [actor][state var]
	Usage       Usage
}

// Body is a checked statement block with its local-variable count (local
// IDs are 0..Locals-1).
type Body struct {
	Block  *Block
	Locals int
}

// ActionBody is a checked action. Guard is nil when omitted (true).
type ActionBody struct {
	Action *ir.Action
	Guard  Expr
	Effect *Body
}

// VarRef names a model variable: Actor is "" for globals.
type VarRef struct {
	Actor string
	Name  string
}

func (r VarRef) String() string {
	if r.Actor == "" {
		return r.Name
	}
	return r.Actor + "." + r.Name
}

// Usage records which variables are read and written, for warnings.
type Usage struct {
	// Read holds variables read by any guard, effect, on_restart,
	// invariant, or terminal.
	Read map[VarRef]bool
	// Written holds variables written by any effect or on_restart.
	Written map[VarRef]bool
	// InvariantReads is parallel to Twin.Invariants.
	InvariantReads []map[VarRef]bool
}

type bodyKind int

const (
	bodyGuard bodyKind = iota + 1
	bodyEffect
	bodyOnRestart
	bodyInvariant
	bodyTerminal
	bodyInit
)

// modelInfo indexes the twin's declarations for name resolution.
type modelInfo struct {
	twin     *ir.Twin
	types    map[string]*ir.TypeDecl
	consts   map[string]*ir.Constant
	globals  map[string]*ir.Variable
	actors   map[string]*ir.Actor
	channels map[string]*ir.Channel
	enums    []*ir.Type
	// stateOf maps a state-variable name to the actors declaring it.
	stateOf map[string][]*ir.Actor
	members map[string]bool // enum member names
}

func newModelInfo(t *ir.Twin) *modelInfo {
	m := &modelInfo{
		twin:     t,
		types:    map[string]*ir.TypeDecl{},
		consts:   map[string]*ir.Constant{},
		globals:  map[string]*ir.Variable{},
		actors:   map[string]*ir.Actor{},
		channels: map[string]*ir.Channel{},
		stateOf:  map[string][]*ir.Actor{},
		members:  map[string]bool{},
	}
	for i := range t.Types {
		if _, dup := m.types[t.Types[i].Name]; !dup {
			m.types[t.Types[i].Name] = &t.Types[i]
		}
	}
	for i := range t.Constants {
		if _, dup := m.consts[t.Constants[i].Name]; !dup {
			m.consts[t.Constants[i].Name] = &t.Constants[i]
		}
	}
	for i := range t.Globals {
		if _, dup := m.globals[t.Globals[i].Name]; !dup {
			m.globals[t.Globals[i].Name] = &t.Globals[i]
		}
	}
	for i := range t.Actors {
		a := &t.Actors[i]
		if _, dup := m.actors[a.Name]; !dup {
			m.actors[a.Name] = a
		}
		for j := range a.State {
			m.stateOf[a.State[j].Name] = append(m.stateOf[a.State[j].Name], a)
		}
	}
	for i := range t.Channels {
		if _, dup := m.channels[t.Channels[i].Name]; !dup {
			m.channels[t.Channels[i].Name] = &t.Channels[i]
		}
	}
	m.enums = enumTypes(t)
	for _, e := range m.enums {
		for _, mem := range e.Members {
			m.members[mem] = true
		}
	}
	return m
}

// Check parses and type-checks every expression and statement block of t
// (guards, effects, on_restart, invariants, terminal, init literals). It
// returns the typed program and all diagnostics (V-SAFE-*, V-TYPE-1 for
// locals, V-TYPE-3..6). t must have loaded without errors.
func Check(t *ir.Twin) (*Checked, []Diagnostic) {
	m := newModelInfo(t)
	out := &Checked{
		Twin:       t,
		Actions:    make([]*ActionBody, len(t.Actions)),
		OnRestart:  make([]*Body, len(t.Actors)),
		Invariants: make([]Expr, len(t.Invariants)),
		Usage: Usage{
			Read:           map[VarRef]bool{},
			Written:        map[VarRef]bool{},
			InvariantReads: make([]map[VarRef]bool, len(t.Invariants)),
		},
		GlobalInits: make([]Expr, len(t.Globals)),
		StateInits:  make([][]Expr, len(t.Actors)),
	}
	var diags []Diagnostic
	newChecker := func(kind bodyKind, path string, src *ir.Expr) *checker {
		return &checker{m: m, kind: kind, path: path, src: src, diags: &diags, reads: map[VarRef]bool{}, writes: map[VarRef]bool{}}
	}
	merge := func(c *checker) {
		for r := range c.reads {
			out.Usage.Read[r] = true
		}
		for r := range c.writes {
			out.Usage.Written[r] = true
		}
	}

	for i := range t.Globals {
		v := &t.Globals[i]
		if v.Init != nil && v.Type != nil {
			c := newChecker(bodyInit, fmt.Sprintf("globals[%d].init", i), v.Init)
			out.GlobalInits[i] = c.checkInit(v)
		}
	}
	for i := range t.Actors {
		a := &t.Actors[i]
		out.StateInits[i] = make([]Expr, len(a.State))
		for j := range a.State {
			v := &a.State[j]
			if v.Init != nil && v.Type != nil {
				c := newChecker(bodyInit, fmt.Sprintf("actors[%d].state[%d].init", i, j), v.Init)
				out.StateInits[i][j] = c.checkInit(v)
			}
		}
		if a.OnRestart != nil {
			c := newChecker(bodyOnRestart, fmt.Sprintf("actors[%d].on_restart", i), a.OnRestart)
			c.actor = a
			if b := c.checkBlock(); b != nil {
				out.OnRestart[i] = &Body{Block: b, Locals: c.nlocals}
			}
			merge(c)
		}
	}
	for i := range t.Actions {
		a := &t.Actions[i]
		ab := &ActionBody{Action: a}
		out.Actions[i] = ab
		actor := m.actors[a.Actor]
		var recv *ir.Channel
		if a.Receive != nil {
			recv = m.channels[a.Receive.Channel]
		}
		if actor == nil || (a.Receive != nil && recv == nil) {
			continue // reported by the structural checks (V-TYPE-2)
		}
		// Params and the receive binding are shared by guard and effect.
		setup := func(c *checker) {
			c.actor, c.action, c.recv = actor, a, recv
			c.pushScope()
			for j := range a.Params {
				p := &a.Params[j]
				if p.Type != nil {
					c.bind(p.Name, &binding{kind: VarParam, param: p, typ: p.Type})
				}
			}
			if recv != nil && recv.Message != nil {
				c.bind(a.Receive.As, &binding{kind: VarMessage, typ: recv.Message})
			}
		}
		if a.Guard != nil {
			c := newChecker(bodyGuard, fmt.Sprintf("actions[%d].guard", i), a.Guard)
			setup(c)
			ab.Guard = c.checkBool()
			merge(c)
		}
		c := newChecker(bodyEffect, fmt.Sprintf("actions[%d].effect", i), &a.Effect)
		setup(c)
		if b := c.checkBlock(); b != nil {
			ab.Effect = &Body{Block: b, Locals: c.nlocals}
			c.checkReturns(b)
		}
		merge(c)
	}
	for i := range t.Invariants {
		c := newChecker(bodyInvariant, fmt.Sprintf("invariants[%d].expr", i), &t.Invariants[i].Expr)
		out.Invariants[i] = c.checkBool()
		out.Usage.InvariantReads[i] = c.reads
		merge(c)
	}
	if t.Terminal != nil {
		c := newChecker(bodyTerminal, "terminal", t.Terminal)
		out.Terminal = c.checkBool()
		merge(c)
	}
	SortDiagnostics(diags)
	return out, diags
}

// CheckSnippet parses and checks a single expression or block against t in
// the context of action actionIndex (guard when mode is ModeExpr, effect
// when ModeBlock), or of an invariant when actionIndex < 0. It is used by
// tests and fuzzing.
func CheckSnippet(t *ir.Twin, actionIndex int, text string, mode Mode) (any, []Diagnostic) {
	m := newModelInfo(t)
	var diags []Diagnostic
	src := &ir.Expr{Text: text, Pos: ir.Pos{Line: 1, Col: 1}}
	kind := bodyInvariant
	switch {
	case actionIndex >= 0 && mode == ModeBlock:
		kind = bodyEffect
	case actionIndex >= 0:
		kind = bodyGuard
	case mode == ModeBlock:
		kind = bodyOnRestart
	}
	c := &checker{m: m, kind: kind, path: "snippet", src: src, diags: &diags, reads: map[VarRef]bool{}, writes: map[VarRef]bool{}}
	if actionIndex >= 0 {
		a := &t.Actions[actionIndex]
		c.actor, c.action = m.actors[a.Actor], a
		if a.Receive != nil {
			c.recv = m.channels[a.Receive.Channel]
		}
		c.pushScope()
		for j := range a.Params {
			c.bind(a.Params[j].Name, &binding{kind: VarParam, param: &a.Params[j], typ: a.Params[j].Type})
		}
		if c.recv != nil {
			c.bind(a.Receive.As, &binding{kind: VarMessage, typ: c.recv.Message})
		}
	} else if mode == ModeBlock && len(t.Actors) > 0 {
		c.actor = &t.Actors[0]
	}
	var res any
	if mode == ModeBlock {
		if b := c.checkBlock(); b != nil {
			res = b
			if kind == bodyEffect {
				c.checkReturns(b)
			}
		}
	} else {
		res = c.checkBool()
	}
	SortDiagnostics(diags)
	return res, diags
}

// ReservedNames are identifiers that IR declarations may not use: Go
// keywords and predeclared identifiers, the builtins, and the words of the
// expression language.
var ReservedNames = func() map[string]bool {
	r := map[string]bool{}
	for t := token.BREAK; t <= token.VAR; t++ {
		if t.IsKeyword() {
			r[t.String()] = true
		}
	}
	for _, n := range []string{
		"bool", "byte", "complex64", "complex128", "error", "float32", "float64", "int", "int8", "int16",
		"int32", "int64", "rune", "string", "uint", "uint8", "uint16", "uint32", "uint64", "uintptr",
		"true", "false", "iota", "nil", "append", "cap", "clear", "close", "complex", "copy", "delete",
		"imag", "len", "make", "max", "min", "new", "panic", "print", "println", "real", "recover",
		"any", "comparable",
		"has", "head", "tail", "count", "isnone", "some", "instances", "at", "empty", "add", "remove",
		"send", "fail", "all", "self", "sender", "none", "let", "in", "choose",
	} {
		r[n] = true
	}
	return r
}()
