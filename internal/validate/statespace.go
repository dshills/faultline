package validate

import (
	"fmt"
	"math/big"

	"github.com/dshills/faultline/internal/ir"
)

// StateSpace returns an upper bound on the number of distinct model states
// (SPEC.md §6.3.4), the product of:
//
//   - each global's domain size;
//   - for each actor, (product of its state domain sizes × 2 up/down)^count;
//   - for each channel and destination instance, the number of in-flight
//     configurations: at most capacity messages, each a (sender, message)
//     pair, bounded by (senders × |message| + 1)^capacity;
//   - the fault counters: (budget + 1) for each enabled budgeted group.
//
// Domain sizes saturate as in twinrt.TypeRef.Cardinality. Declarations
// with unresolved types contribute a factor of 1.
func StateSpace(t *ir.Twin) *big.Int {
	b := big.NewInt(1)
	card := func(ty *ir.Type) *big.Int {
		if ty == nil {
			return big.NewInt(1)
		}
		return ty.RuntimeType().Cardinality()
	}
	for i := range t.Globals {
		b.Mul(b, card(t.Globals[i].Type))
	}
	for i := range t.Actors {
		a := &t.Actors[i]
		if a.Count < ir.MinCount || a.Count > ir.MaxCount {
			continue // reported by the loader; keep the exponent bounded
		}
		inst := big.NewInt(2)
		for j := range a.State {
			inst.Mul(inst, card(a.State[j].Type))
		}
		b.Mul(b, new(big.Int).Exp(inst, big.NewInt(int64(a.Count)), nil))
	}
	for i := range t.Channels {
		c := &t.Channels[i]
		from, to := t.Actor(c.From), t.Actor(c.To)
		if from == nil || to == nil || c.Capacity < ir.MinCapacity || c.Capacity > ir.MaxCapacity ||
			to.Count < ir.MinCount || to.Count > ir.MaxCount {
			continue
		}
		per := new(big.Int).Mul(big.NewInt(int64(from.Count)), card(c.Message))
		per.Add(per, big.NewInt(1))
		per.Exp(per, big.NewInt(int64(c.Capacity)), nil)
		b.Mul(b, per.Exp(per, big.NewInt(int64(to.Count)), nil))
	}
	f := &t.Faults
	counter := func(n int) { b.Mul(b, big.NewInt(int64(n)+1)) }
	if len(t.CrashActors()) > 0 {
		counter(f.CrashRestart.MaxPerRun)
	}
	if f.GlobalCrash.Enabled {
		counter(f.GlobalCrash.MaxPerRun)
	}
	if (f.Messages.Drop || f.Messages.Duplicate || f.Messages.Reorder) && len(t.MessageFaultChannels()) > 0 {
		counter(f.Messages.MaxPerRun)
	}
	return b
}

// FormatBound renders a bound exactly when it has at most 30 digits and
// as "~2^N" (N = bit length - 1) otherwise.
func FormatBound(b *big.Int) string {
	if b == nil {
		return "unknown"
	}
	if s := b.String(); len(s) <= 30 {
		return s
	}
	return fmt.Sprintf("~2^%d", b.BitLen()-1)
}
