package codegen

import (
	"fmt"
	"strings"

	"github.com/dshills/faultline/internal/ir"
)

// Actions. Each action becomes a guard function (when the IR has a guard)
// and an effect function over a *twinrt.Exec. twinrt.Machine computes the
// enabled set from them (§8.1, §8.2, §6.3.3): it enumerates instances,
// params, and deliverable messages, evaluates the guard on the pre-state
// (a guard model error yields the single guard_error event of §12.1), and
// runs the effect speculatively once per choose vector on a scratch copy of
// the state with the received message already removed (§6.8.1), which
// decides capacity blocking (§6.7) and counts the durable writes n that
// enable partial(k) faults (§6.8.3). Apply re-runs the same effect with the
// event's choices: in full, or up to durable write k for a partial fault.

// action emits the guard and effect functions of action i and returns
// their names (guard is "" when absent).
func (g *gen) action(w *strings.Builder, i int) (guard, effect string) {
	a := &g.t.Actions[i]
	ab := g.c.Actions[i]
	params := map[*ir.Param]int{}
	for k := range a.Params {
		params[&a.Params[k]] = k
	}
	if ab.Guard != nil {
		guard = g.ident("guard", a.Name, i)
		g.begin(params)
		g.markExpr(ab.Guard)
		fmt.Fprintf(w, "// %s is the guard of action %s.\nfunc %s(x *twinrt.Exec) bool { return %s }\n\n",
			guard, oneLine(a.Name), guard, unparen(g.expr(ab.Guard)))
	}
	effect = g.ident("effect", a.Name, i)
	g.begin(params)
	g.markBlock(ab.Effect.Block)
	g.out.Reset()
	g.block(ab.Effect.Block, a.Returns)
	fmt.Fprintf(w, "// %s is the effect of action %s.\nfunc %s(x *twinrt.Exec) {\n%s}\n\n", effect, oneLine(a.Name), effect, g.out.String())
	return guard, effect
}

// onRestart emits actor i's on_restart function, or returns "" when the
// actor has none. It runs as one atomic step after the instance is marked
// up; a restart event exists per choose vector whose sends fit (§6.10).
func (g *gen) onRestart(w *strings.Builder, i int) string {
	body := g.c.OnRestart[i]
	if body == nil {
		return ""
	}
	a := &g.t.Actors[i]
	name := g.ident("onRestart", a.Name, i)
	g.begin(nil)
	g.markBlock(body.Block)
	g.out.Reset()
	g.block(body.Block, nil)
	fmt.Fprintf(w, "// %s is the on_restart effect of actor %s.\nfunc %s(x *twinrt.Exec) {\n%s}\n\n", name, oneLine(a.Name), name, g.out.String())
	return name
}
