package codegen

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/dshills/faultline/internal/expr"
	"github.com/dshills/faultline/internal/ir"
)

// typeTable assigns one package-level *twinrt.TypeRef variable to each
// distinct IR type used by the generated code (named types keep their
// name), in order of first use.
type typeTable struct {
	twin  *ir.Twin
	names map[string]string // structural key -> variable
	decls []string
	n     int
}

func newTypeTable(t *ir.Twin) *typeTable {
	tt := &typeTable{twin: t, names: map[string]string{}}
	// Declared types first, in declaration order, so their variables have
	// stable, readable names.
	for i := range t.Types {
		if t.Types[i].Type != nil {
			tt.ref(t.Types[i].Type)
		}
	}
	return tt
}

// key renders t structurally, names included at every level. Every name
// (type, member, field, actor) is quoted, so no name can mimic key syntax
// and two distinct types never share a key.
func key(t *ir.Type) string {
	var b strings.Builder
	writeKey(&b, t)
	return b.String()
}

func writeKey(b *strings.Builder, t *ir.Type) {
	if t.Name != "" {
		b.WriteString(strconv.Quote(t.Name) + "=")
	}
	switch t.Kind {
	case ir.KindBool:
		b.WriteString("bool")
	case ir.KindInt:
		fmt.Fprintf(b, "int[%d..%d]", t.Lo, t.Hi)
	case ir.KindEnum:
		b.WriteString("enum{")
		for i, m := range t.Members {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(strconv.Quote(m))
		}
		b.WriteByte('}')
	case ir.KindRef:
		fmt.Fprintf(b, "ref<%q,%d>", t.Actor, t.Count)
	case ir.KindRecord:
		b.WriteString("record{")
		for i, f := range t.Fields {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteString(strconv.Quote(f.Name) + ":")
			writeKey(b, f.Type)
		}
		b.WriteByte('}')
	case ir.KindSet, ir.KindOpt:
		b.WriteString(string(t.Kind) + "<")
		writeKey(b, t.Elem)
		b.WriteByte('>')
	case ir.KindMap:
		b.WriteString("map<")
		writeKey(b, t.Key)
		b.WriteByte(',')
		writeKey(b, t.Elem)
		b.WriteByte('>')
	case ir.KindSeq:
		b.WriteString("seq<")
		writeKey(b, t.Elem)
		fmt.Fprintf(b, ",%d>", t.MaxLen)
	}
}

// ref returns the variable holding t's runtime type, declaring it (and its
// components) on first use.
func (tt *typeTable) ref(t *ir.Type) string {
	if t.Kind == ir.KindRef {
		// Refs built by the checker carry the actor's count; fill it in
		// defensively from the twin.
		if a := tt.twin.Actor(t.Actor); a != nil && t.Count != a.Count {
			c := *t
			c.Count = a.Count
			t = &c
		}
	}
	k := key(t)
	if v, ok := tt.names[k]; ok {
		return v
	}
	var rhs string
	switch t.Kind {
	case ir.KindBool:
		rhs = "twinrt.BoolType()"
	case ir.KindInt:
		rhs = fmt.Sprintf("twinrt.IntType(%d, %d)", t.Lo, t.Hi)
	case ir.KindEnum:
		parts := make([]string, len(t.Members))
		for i, m := range t.Members {
			parts[i] = strconv.Quote(m)
		}
		rhs = "twinrt.EnumType(" + strings.Join(parts, ", ") + ")"
	case ir.KindRef:
		rhs = fmt.Sprintf("twinrt.RefType(%q, %d)", t.Actor, t.Count)
	case ir.KindRecord:
		parts := make([]string, len(t.Fields))
		for i, f := range t.Fields {
			parts[i] = fmt.Sprintf("twinrt.FieldRef{Name: %q, Type: *%s}", f.Name, tt.ref(f.Type))
		}
		rhs = "twinrt.RecordType(" + strings.Join(parts, ", ") + ")"
	case ir.KindSet:
		rhs = "twinrt.SetType(" + tt.ref(t.Elem) + ")"
	case ir.KindMap:
		rhs = "twinrt.MapType(" + tt.ref(t.Key) + ", " + tt.ref(t.Elem) + ")"
	case ir.KindSeq:
		rhs = fmt.Sprintf("twinrt.SeqType(%s, %d)", tt.ref(t.Elem), t.MaxLen)
	case ir.KindOpt:
		rhs = "twinrt.OptType(" + tt.ref(t.Elem) + ")"
	default:
		panic("codegen: invalid type kind " + string(t.Kind))
	}
	// Variable names: "t_<Name>" for named types and "t<n>" for anonymous
	// ones. Neither form can be a Go keyword or predeclared identifier,
	// the import name (twinrt), or another generated identifier (spec,
	// New, and functions named guard*/effect*/onRestart*/inv*/isTerminal),
	// and the two forms cannot collide with each other.
	var name string
	if t.Name != "" && identRE.MatchString(t.Name) {
		name = "t_" + t.Name
		rhs += fmt.Sprintf(".Named(%q)", t.Name)
	} else {
		if t.Name != "" {
			rhs += fmt.Sprintf(".Named(%q)", t.Name)
		}
		name = "t" + strconv.Itoa(tt.n)
		tt.n++
	}
	for taken(tt.names, name) {
		name += "_"
	}
	tt.names[k] = name
	tt.decls = append(tt.decls, name+" = "+rhs)
	return name
}

func taken(m map[string]string, name string) bool {
	for _, v := range m {
		if v == name {
			return true
		}
	}
	return false
}

// block renders the type variable declarations.
func (tt *typeTable) block() string {
	if len(tt.decls) == 0 {
		return ""
	}
	return "// Runtime types.\nvar (\n" + strings.Join(tt.decls, "\n") + "\n)\n\n"
}

// program renders the ModelSpec and every generated function.
func (g *gen) program() string {
	var fns strings.Builder
	t := g.t

	guards := make([]string, len(t.Actions))
	effects := make([]string, len(t.Actions))
	for i := range t.Actions {
		guards[i], effects[i] = g.action(&fns, i)
	}
	restarts := make([]string, len(t.Actors))
	for i := range t.Actors {
		restarts[i] = g.onRestart(&fns, i)
	}
	invs := make([]string, len(t.Invariants))
	for i := range t.Invariants {
		invs[i] = g.predicate(&fns, g.ident("inv", t.Invariants[i].Name, i), "invariant "+t.Invariants[i].Name, g.c.Invariants[i])
	}
	term := ""
	if g.c.Terminal != nil {
		term = g.predicate(&fns, g.ident("is", "terminal", 0), "terminal", g.c.Terminal)
	}

	var b strings.Builder
	b.WriteString("var spec = &twinrt.ModelSpec{\n")
	fmt.Fprintf(&b, "Name: %q,\n", t.Name)
	if len(t.Globals) > 0 {
		fmt.Fprintf(&b, "Globals: %s,\n", g.varSpecs(t.Globals, g.c.GlobalInits))
	}
	g.actors(&b, restarts)
	g.channels(&b)
	g.actionSpecs(&b, guards, effects)
	g.invariantSpecs(&b, invs)
	if term != "" {
		fmt.Fprintf(&b, "Terminal: %s,\n", term)
	}
	g.faults(&b)
	g.observe(&b)
	g.namedTypes(&b)
	b.WriteString("}\n\n")
	b.WriteString(fns.String())
	return b.String()
}

func (g *gen) actors(b *strings.Builder, restarts []string) {
	if len(g.t.Actors) == 0 {
		return
	}
	crash := map[string]bool{}
	for _, a := range g.t.CrashActors() {
		crash[a] = true
	}
	b.WriteString("Actors: []twinrt.ActorSpec{\n")
	for i := range g.t.Actors {
		a := &g.t.Actors[i]
		fmt.Fprintf(b, "{Name: %q, Count: %d", a.Name, a.Count)
		if crash[a.Name] {
			b.WriteString(", Crash: true")
		}
		if restarts[i] != "" {
			fmt.Fprintf(b, ", OnRestart: %s", restarts[i])
		}
		if len(a.State) > 0 {
			fmt.Fprintf(b, ", State: %s", g.varSpecs(a.State, g.c.StateInits[i]))
		}
		b.WriteString("},\n")
	}
	b.WriteString("},\n")
}

func (g *gen) actionSpecs(b *strings.Builder, guards, effects []string) {
	if len(g.t.Actions) == 0 {
		return
	}
	b.WriteString("Actions: []twinrt.ActionSpec{\n")
	for i := range g.t.Actions {
		a := &g.t.Actions[i]
		fmt.Fprintf(b, "{Name: %q, Actor: %d", a.Name, g.actorNamed(a.Actor))
		if len(a.Params) > 0 {
			ps := make([]string, len(a.Params))
			for k := range a.Params {
				ps[k] = fmt.Sprintf("{Name: %q, Type: *%s}", a.Params[k].Name, g.types.ref(a.Params[k].Type))
			}
			fmt.Fprintf(b, ", Params: []twinrt.FieldRef{%s}", strings.Join(ps, ", "))
		}
		recv := -1
		if a.Receive != nil {
			recv = g.channelIndex(g.t.Channel(a.Receive.Channel))
		}
		fmt.Fprintf(b, ", Receive: %d", recv)
		if guards[i] != "" {
			fmt.Fprintf(b, ", Guard: %s", guards[i])
		}
		fmt.Fprintf(b, ", Effect: %s", effects[i])
		if a.Atomic {
			b.WriteString(", Atomic: true")
		}
		if a.Returns != nil {
			fmt.Fprintf(b, ", Returns: %s", g.types.ref(a.Returns))
		}
		fmt.Fprintf(b, ", Refs: %s},\n", refList(a.Refs))
	}
	b.WriteString("},\n")
}

func (g *gen) invariantSpecs(b *strings.Builder, fns []string) {
	if len(g.t.Invariants) == 0 {
		return
	}
	b.WriteString("Invariants: []twinrt.InvariantSpec{\n")
	for i := range g.t.Invariants {
		inv := &g.t.Invariants[i]
		fmt.Fprintf(b, "{Name: %q, Refs: %s, Check: %s},\n", inv.Name, refList(inv.Refs), fns[i])
	}
	b.WriteString("},\n")
}

func (g *gen) namedTypes(b *strings.Builder) {
	if len(g.t.Types) == 0 {
		return
	}
	b.WriteString("Types: map[string]*twinrt.TypeRef{\n")
	for i := range g.t.Types {
		if g.t.Types[i].Type != nil {
			fmt.Fprintf(b, "%q: %s,\n", g.t.Types[i].Name, g.types.ref(g.t.Types[i].Type))
		}
	}
	b.WriteString("},\n")
}

func refList(refs []ir.Ref) string {
	if len(refs) == 0 {
		return "nil"
	}
	parts := make([]string, len(refs))
	for i, r := range refs {
		parts[i] = strconv.Quote(r.String())
	}
	return "[]string{" + strings.Join(parts, ", ") + "}"
}

// predicate emits a bool function over an expression (invariant, terminal).
func (g *gen) predicate(w *strings.Builder, name, what string, e expr.Expr) string {
	g.begin(nil)
	g.markExpr(e)
	fmt.Fprintf(w, "// %s evaluates %s.\nfunc %s(x *twinrt.Exec) bool { return %s }\n\n", name, sanitizeComment(what), name, unparen(g.expr(e)))
	return name
}

// sanitizeComment keeps IR names on one comment line.
func sanitizeComment(s string) string { return oneLine(s) }
