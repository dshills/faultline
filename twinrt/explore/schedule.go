package explore

import (
	"fmt"
	"strings"

	"github.com/dshills/faultline/twinrt"
)

// numFaultKinds is the number of fault event types (twinrt.FaultOrder).
const numFaultKinds = 7

// faultIndex returns the position of fault event type t in
// twinrt.FaultOrder, or -1 for action and guard_error events.
func faultIndex(t twinrt.EventType) int {
	switch t {
	case twinrt.EventCrash:
		return 0
	case twinrt.EventRestart:
		return 1
	case twinrt.EventPartial:
		return 2
	case twinrt.EventGlobalCrash:
		return 3
	case twinrt.EventDrop:
		return 4
	case twinrt.EventDuplicate:
		return 5
	case twinrt.EventReorder:
		return 6
	}
	return -1
}

const restartIndex = 1

// faultSet says which fault event types are enabled, indexed like
// twinrt.FaultOrder. all is true when no --faults override was given.
type faultSet struct {
	on  [numFaultKinds]bool
	all bool
}

// baseMask translates the --faults selection (§5.3). restart is always on.
func baseMask(kinds []string) (faultSet, error) {
	var fs faultSet
	fs.on[restartIndex] = true
	if kinds == nil {
		fs.all = true
		for i := range fs.on {
			fs.on[i] = true
		}
		return fs, nil
	}
	for _, k := range kinds {
		var t twinrt.EventType
		switch k {
		case FaultCrash:
			t = twinrt.EventCrash
		case FaultPartialWrite:
			t = twinrt.EventPartial
		case FaultGlobalCrash:
			t = twinrt.EventGlobalCrash
		case FaultDrop:
			t = twinrt.EventDrop
		case FaultDuplicate:
			t = twinrt.EventDuplicate
		case FaultReorder:
			t = twinrt.EventReorder
		case "none":
			if len(kinds) != 1 {
				return fs, fmt.Errorf("explore options: fault kind none cannot be combined with others")
			}
			continue
		default:
			return fs, fmt.Errorf("explore options: unknown fault kind %q (want none or one of %s)", k, strings.Join(FaultKinds, ", "))
		}
		fs.on[faultIndex(t)] = true
	}
	return fs, nil
}

// mask returns the twinrt.Mask passed to Model.Enabled: it encodes only the
// --faults selection. Mask keys are event type names (twinrt.Mask.FaultOn).
func (fs faultSet) mask() twinrt.Mask {
	if fs.all {
		return twinrt.Mask{}
	}
	m := twinrt.Mask{Faults: map[string]bool{}}
	for i, on := range fs.on {
		if on {
			m.Faults[string(twinrt.FaultOrder[i])] = true
		}
	}
	return m
}

// swarmMask is a drawn swarm mask (§8.3); nil slices mean "no mask".
type swarmMask struct {
	actions []bool              // by action declaration index
	faults  [numFaultKinds]bool // by FaultOrder index; restart always true
	active  bool
}

// allowed reports whether event e passes the --faults selection and the
// swarm mask. actIdx resolves action names to declaration indexes.
func (w *worker) allowed(e *twinrt.Event, sm *swarmMask) bool {
	fi := faultIndex(e.Type)
	if fi < 0 {
		if !sm.active {
			return true
		}
		ai, ok := w.e.actIdx[e.Action]
		return !ok || sm.actions[ai]
	}
	if !w.e.base.on[fi] {
		return false
	}
	if !sm.active {
		return true
	}
	if !sm.faults[fi] {
		return false
	}
	if e.Type == twinrt.EventPartial {
		if ai, ok := w.e.actIdx[e.Action]; ok && !sm.actions[ai] {
			return false
		}
	}
	return true
}

// filter fills w.eff, w.acts and w.flts with the events of evs that pass the
// --faults selection and sm. acts and flts index into w.eff.
func (w *worker) filter(evs []twinrt.Event, sm *swarmMask) {
	w.eff, w.acts, w.flts = w.eff[:0], w.acts[:0], w.flts[:0]
	for i := range evs {
		if evs[i].Type == twinrt.EventGuardError || !w.allowed(&evs[i], sm) {
			continue
		}
		n := int32(len(w.eff))
		w.eff = append(w.eff, evs[i])
		if evs[i].Type == twinrt.EventAction {
			w.acts = append(w.acts, n)
		} else {
			w.flts = append(w.flts, n)
		}
	}
}

// choose picks the next event from w.eff per §8.4: a fault with probability
// rate when both classes are non-empty, otherwise from the only non-empty
// class; uniform within the class. w.eff must be non-empty.
func (w *worker) choose(r *twinrt.Rand, rate float64) twinrt.Event {
	class := w.acts
	switch {
	case len(w.acts) > 0 && len(w.flts) > 0:
		if r.Float64() < rate {
			class = w.flts
		}
	case len(w.acts) == 0:
		class = w.flts
	}
	return w.eff[class[r.Pick(len(class))]]
}

// isGuardError reports the §12.1 guard-error convention.
func isGuardError(evs []twinrt.Event) bool {
	return len(evs) == 1 && evs[0].Type == twinrt.EventGuardError
}
