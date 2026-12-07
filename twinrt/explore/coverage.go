package explore

import "github.com/dshills/faultline/twinrt"

// coverage accumulates §8.8 counts by action declaration index and fault
// kind (twinrt.FaultOrder index). It is plain data so per-run and per-level
// deltas can be merged and snapshots restored.
type coverage struct {
	actEnabled, actFired     []int64
	faultEnabled, faultFired [numFaultKinds]int64
	invChecked               int64 // every invariant is checked in every checked state
}

func newCoverage(numActions int) coverage {
	return coverage{actEnabled: make([]int64, numActions), actFired: make([]int64, numActions)}
}

func (c *coverage) add(o *coverage) {
	for i := range c.actEnabled {
		c.actEnabled[i] += o.actEnabled[i]
		c.actFired[i] += o.actFired[i]
	}
	for i := range c.faultEnabled {
		c.faultEnabled[i] += o.faultEnabled[i]
		c.faultFired[i] += o.faultFired[i]
	}
	c.invChecked += o.invChecked
}

func (c *coverage) clone() coverage {
	out := *c
	out.actEnabled = append([]int64(nil), c.actEnabled...)
	out.actFired = append([]int64(nil), c.actFired...)
	return out
}

// fire records one firing.
func (c *coverage) fire(actIdx map[string]int, e *twinrt.Event) {
	if fi := faultIndex(e.Type); fi >= 0 {
		c.faultFired[fi]++
		return
	}
	if ai, ok := actIdx[e.Action]; ok {
		c.actFired[ai]++
	}
}

// enable records one enabled event.
func (c *coverage) enable(actIdx map[string]int, e *twinrt.Event) {
	if fi := faultIndex(e.Type); fi >= 0 {
		c.faultEnabled[fi]++
		return
	}
	if ai, ok := actIdx[e.Action]; ok {
		c.actEnabled[ai]++
	}
}

// report renders the coverage section and the unreached list (§8.8).
func (c *coverage) report(s *twinrt.Schema) Coverage {
	out := Coverage{
		Actions:    make(map[string]Count, len(s.Actions)),
		Faults:     make(map[string]Count, numFaultKinds),
		Invariants: make(map[string]InvariantCount, len(s.Invariants)),
		Unreached:  []string{},
	}
	for i, a := range s.Actions {
		out.Actions[a.Name] = Count{Enabled: c.actEnabled[i], Fired: c.actFired[i]}
		if c.actFired[i] == 0 {
			out.Unreached = append(out.Unreached, a.Name)
		}
	}
	for i, k := range twinrt.FaultOrder {
		out.Faults[string(k)] = Count{Enabled: c.faultEnabled[i], Fired: c.faultFired[i]}
	}
	for _, inv := range s.Invariants {
		out.Invariants[inv] = InvariantCount{Checked: c.invChecked}
	}
	return out
}
