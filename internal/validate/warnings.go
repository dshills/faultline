package validate

import (
	"fmt"
	"slices"

	"github.com/dshills/faultline/internal/expr"
	"github.com/dshills/faultline/internal/ir"
)

// MaxGeneratedLines is the V-WARN-6 threshold on generated Go lines.
const MaxGeneratedLines = 600

// GeneratedSize returns the V-WARN-6 diagnostic when the generated Go for
// the twin has more than MaxGeneratedLines lines, and nil otherwise.
// Codegen (Phase 5) calls it with the line count of the generated file.
func GeneratedSize(lines int) *Diagnostic {
	if lines <= MaxGeneratedLines {
		return nil
	}
	return &Diagnostic{
		ID: expr.WarnGenSize, Severity: expr.Warning, Path: "(generated)",
		Msg: fmt.Sprintf("generated Go is %d lines, above %d (target 150-300); consider simplifying the twin", lines, MaxGeneratedLines),
	}
}

// warnings emits V-WARN-1..5 and V-WARN-7. The usage warnings (1-4) need a
// fully checked program and are skipped when errors were found.
func (v *validator) warnings(c *expr.Checked, hasErrors bool) {
	v.stale()
	v.faultRefs()
	if hasErrors || c == nil {
		return
	}
	t := v.t
	warn := func(id, p string, pos ir.Pos, format string, args ...any) {
		v.add(id, expr.Warning, p, pos, format, args...)
	}
	for i := range t.Actions {
		a := &t.Actions[i]
		ab := c.Actions[i]
		if a.Atomic || ab == nil || ab.Effect == nil {
			continue
		}
		if n := expr.MaxDurableWrites(ab.Effect.Block); n < 2 {
			warn(expr.WarnPartial, fmt.Sprintf("actions[%d].atomic", i), a.Pos,
				"action %s is atomic: false but performs at most %d durable write(s) on any path, so no partial write is possible", a.Name, n)
		}
	}
	vars := func(fn func(p string, ref expr.VarRef, pos ir.Pos)) {
		for i := range t.Globals {
			fn(fmt.Sprintf("globals[%d]", i), expr.VarRef{Name: t.Globals[i].Name}, t.Globals[i].Pos)
		}
		for i := range t.Actors {
			for j := range t.Actors[i].State {
				s := &t.Actors[i].State[j]
				fn(fmt.Sprintf("actors[%d].state[%d]", i, j), expr.VarRef{Actor: t.Actors[i].Name, Name: s.Name}, s.Pos)
			}
		}
	}
	vars(func(p string, r expr.VarRef, pos ir.Pos) {
		if !c.Usage.Read[r] {
			warn(expr.WarnUnread, p, pos, "variable %s is never read by any guard, effect, or invariant", r)
		}
		if !c.Usage.Written[r] {
			warn(expr.WarnUnwritten, p, pos, "variable %s is never written (it keeps its initial value)", r)
		}
	})
	for i := range t.Invariants {
		reads := c.Usage.InvariantReads[i]
		changes := false
		for r := range reads {
			if c.Usage.Written[r] {
				changes = true
				break
			}
		}
		if !changes {
			warn(expr.WarnConstInv, fmt.Sprintf("invariants[%d]", i), t.Invariants[i].Pos,
				"invariant %s reads no variable that any action writes, so its truth value never changes", t.Invariants[i].Name)
		}
	}
}

// stale emits V-WARN-5 when a recorded source hash differs from the
// current document.
func (v *validator) stale() {
	s := v.t.Sources
	check := func(p, which string, src *ir.Source, doc *Document) {
		switch {
		case src == nil && doc != nil:
			if which == "plan" {
				v.add(expr.WarnStale, expr.Warning, p, ir.Pos{}, "a plan (%s) is configured but the twin records no sources.plan; re-extract to include it", doc.Name)
			}
		case src == nil || src.SHA256 == "":
			// Missing hashes are V-REF-3.
		case doc == nil:
			v.add(expr.WarnStale, expr.Warning, p, src.Pos, "the twin was extracted with a %s (%s) that is not configured now", which, src.Path)
		case ir.HashBytes(doc.Data) != src.SHA256:
			v.add(expr.WarnStale, expr.Warning, p, src.Pos, "%s %s changed since the twin was extracted (sha256 differs); the twin may be stale", which, doc.Name)
		}
	}
	check("sources.spec.sha256", "spec", s.Spec, v.in.Spec)
	check("sources.plan.sha256", "plan", s.Plan, v.in.Plan)
}

// faultRefs emits V-WARN-7 for each fault group that disables at least one
// fault kind (wholly or for some actors or channels) and has no refs.
func (v *validator) faultRefs() {
	t := v.t
	f := &t.Faults
	warn := func(group string, refs []ir.Ref, what string) {
		if len(refs) == 0 {
			v.add(expr.WarnFaultsRefs, expr.Warning, "faults."+group, ir.Pos{},
				"%s, but faults.%s has no refs citing the spec guarantee that justifies it", what, group)
		}
	}
	if d := disabledCrash(t); d != "" {
		warn("crash_restart", f.CrashRestart.Refs, d)
	}
	if !f.PartialWrite.Enabled {
		warn("partial_write", f.PartialWrite.Refs, "partial writes are disabled")
	}
	if !f.GlobalCrash.Enabled || f.GlobalCrash.MaxPerRun == 0 {
		warn("global_crash", f.GlobalCrash.Refs, "global crashes are disabled")
	}
	if d := disabledMessages(t); d != "" {
		warn("messages", f.Messages.Refs, d)
	}
}

func disabledCrash(t *ir.Twin) string {
	f := &t.Faults.CrashRestart
	if f.MaxPerRun == 0 || (f.Actors != nil && len(f.Actors) == 0) {
		return "crash/restart faults are disabled"
	}
	if f.Actors != nil {
		for i := range t.Actors {
			if !slices.Contains(f.Actors, t.Actors[i].Name) {
				return fmt.Sprintf("crash/restart faults are disabled for actor %s", t.Actors[i].Name)
			}
		}
	}
	return ""
}

func disabledMessages(t *ir.Twin) string {
	f := &t.Faults.Messages
	var off []string
	if !f.Drop {
		off = append(off, "drop")
	}
	if !f.Duplicate {
		off = append(off, "duplicate")
	}
	if !f.Reorder {
		off = append(off, "reorder")
	}
	switch {
	case len(off) > 0:
		return fmt.Sprintf("message faults %v are disabled", off)
	case f.MaxPerRun == 0 || (f.Channels != nil && len(f.Channels) == 0):
		return "message faults are disabled"
	}
	if f.Channels != nil {
		for i := range t.Channels {
			if !slices.Contains(f.Channels, t.Channels[i].Name) {
				return fmt.Sprintf("message faults are disabled for channel %s", t.Channels[i].Name)
			}
		}
	}
	return ""
}
