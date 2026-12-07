package codegen

import (
	"strconv"
	"strings"
)

// Observation. Observe (§12.2: the observe entries plus every instance's
// up flag), Inspect (§12.1: the full state), Encode (§8.1), Invariants,
// and Terminal are implemented by twinrt.Machine from the ModelSpec;
// codegen emits the observe list and one predicate function per invariant
// and for terminal (schema.go).

func (g *gen) observe(b *strings.Builder) {
	if len(g.t.Observe) == 0 {
		return
	}
	parts := make([]string, len(g.t.Observe))
	for i, o := range g.t.Observe {
		parts[i] = strconv.Quote(o.Text)
	}
	b.WriteString("Observe: []string{" + strings.Join(parts, ", ") + "},\n")
}
