package codegen

import (
	"fmt"
	"regexp"
	"strconv"
	"strings"

	"github.com/dshills/faultline/internal/expr"
	"github.com/dshills/faultline/internal/ir"
)

// State layout. twinrt.Store holds every variable in one flat slice:
// globals first (declaration order), then for each actor (declaration
// order) each instance's state variables. Generated code reads globals as
// x.V[<index>], the executing instance's state as x.V[x.Base+<j>], and
// another instance's state as x.V[x.At(<actor>, <j>, inst)]; twinrt
// computes the same layout from the ModelSpec. Up flags, channel queues,
// and fault counters live in the Store too and are handled by twinrt.

// gen generates one twin.
type gen struct {
	t     *ir.Twin
	c     *expr.Checked
	types *typeTable

	globalIx map[*ir.Variable]int
	actorIx  map[*ir.Actor]int
	stateIx  map[*ir.Variable]int
	chanIx   map[*ir.Channel]int
	idents   map[string]bool

	// Per generated function.
	out    strings.Builder
	params map[*ir.Param]int
	used   map[*expr.Local]bool
}

func newGen(t *ir.Twin, c *expr.Checked) *gen {
	g := &gen{
		t: t, c: c, types: newTypeTable(t),
		globalIx: map[*ir.Variable]int{}, actorIx: map[*ir.Actor]int{}, stateIx: map[*ir.Variable]int{},
		chanIx: map[*ir.Channel]int{}, idents: map[string]bool{"spec": true, "New": true},
	}
	for i := range t.Globals {
		g.globalIx[&t.Globals[i]] = i
	}
	for i := range t.Actors {
		g.actorIx[&t.Actors[i]] = i
		for j := range t.Actors[i].State {
			g.stateIx[&t.Actors[i].State[j]] = j
		}
	}
	for i := range t.Channels {
		g.chanIx[&t.Channels[i]] = i
	}
	return g
}

// globalIndex returns the flat index of a global.
func (g *gen) globalIndex(v *ir.Variable) int {
	if i, ok := g.globalIx[v]; ok {
		return i
	}
	for i := range g.t.Globals {
		if g.t.Globals[i].Name == v.Name {
			return i
		}
	}
	panic("codegen: unknown global " + v.Name)
}

// actorIndex returns an actor's declaration index.
func (g *gen) actorIndex(a *ir.Actor) int {
	if i, ok := g.actorIx[a]; ok {
		return i
	}
	return g.actorNamed(a.Name)
}

func (g *gen) actorNamed(name string) int {
	for i := range g.t.Actors {
		if g.t.Actors[i].Name == name {
			return i
		}
	}
	panic("codegen: unknown actor " + name)
}

// stateIndex returns the index of a state variable within its actor.
func (g *gen) stateIndex(a *ir.Actor, v *ir.Variable) int {
	if j, ok := g.stateIx[v]; ok {
		return j
	}
	act := &g.t.Actors[g.actorIndex(a)]
	for j := range act.State {
		if act.State[j].Name == v.Name {
			return j
		}
	}
	panic("codegen: unknown state variable " + v.Name)
}

// channelIndex returns a channel's declaration index.
func (g *gen) channelIndex(c *ir.Channel) int {
	if i, ok := g.chanIx[c]; ok {
		return i
	}
	for i := range g.t.Channels {
		if g.t.Channels[i].Name == c.Name {
			return i
		}
	}
	panic("codegen: unknown channel " + c.Name)
}

var identRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// ident returns a unique Go identifier prefix+Name; IR names that are not
// identifiers (impossible after validation) fall back to prefix+index.
func (g *gen) ident(prefix, name string, index int) string {
	base := prefix + strconv.Itoa(index)
	if identRE.MatchString(name) {
		base = prefix + strings.ToUpper(name[:1]) + name[1:]
	}
	id := base
	for k := 2; g.idents[id]; k++ {
		id = base + strconv.Itoa(k)
	}
	g.idents[id] = true
	return id
}

// varSpecs renders a []twinrt.VarSpec literal.
func (g *gen) varSpecs(vars []ir.Variable, inits []expr.Expr) string {
	var b strings.Builder
	b.WriteString("[]twinrt.VarSpec{\n")
	for j := range vars {
		v := &vars[j]
		fmt.Fprintf(&b, "{Name: %q, Type: %s", v.Name, g.types.ref(v.Type))
		if v.Durability == ir.Durable {
			b.WriteString(", Durable: true")
		}
		if j < len(inits) && inits[j] != nil && !isZeroLit(inits[j]) {
			g.used = map[*expr.Local]bool{}
			fmt.Fprintf(&b, ", Init: func(x *twinrt.Exec) twinrt.Value { return %s }", g.val(inits[j], v.Type))
		}
		b.WriteString("},\n")
	}
	b.WriteString("}")
	return b.String()
}

// isZeroLit reports whether an init literal is trivially the zero value
// (twinrt uses the zero value when VarSpec.Init is nil).
func isZeroLit(e expr.Expr) bool {
	switch e.(type) {
	case *expr.EmptyLit, *expr.NoneLit, *expr.ZeroLit:
		return true
	}
	return false
}
