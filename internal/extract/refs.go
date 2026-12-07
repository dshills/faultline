package extract

import "github.com/dshills/faultline/internal/ir"

// AllRefs returns every ref in the IR (globals, actors and their state,
// channels, actions, invariants, fault entries, assumptions).
func AllRefs(t *ir.Twin) []ir.Ref {
	var out []ir.Ref
	for _, g := range t.Globals {
		out = append(out, g.Refs...)
	}
	for _, a := range t.Actors {
		out = append(out, a.Refs...)
		for _, v := range a.State {
			out = append(out, v.Refs...)
		}
	}
	for _, c := range t.Channels {
		out = append(out, c.Refs...)
	}
	for _, a := range t.Actions {
		out = append(out, a.Refs...)
	}
	for _, i := range t.Invariants {
		out = append(out, i.Refs...)
	}
	f := t.Faults
	out = append(out, f.CrashRestart.Refs...)
	out = append(out, f.PartialWrite.Refs...)
	out = append(out, f.GlobalCrash.Refs...)
	out = append(out, f.Messages.Refs...)
	for _, a := range t.Assumptions {
		out = append(out, a.Refs...)
	}
	return out
}
