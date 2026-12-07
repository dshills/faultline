package explore

import "github.com/dshills/faultline/twinrt"

// maxMaskRedraws is the number of redraws allowed when a mask empties a
// non-empty initial enabled set (§8.3).
const maxMaskRedraws = 8

// drawMask draws a swarm mask with the run's generator: each action kind (in
// declaration order) and then each maskable fault kind (FaultOrder without
// restart) is kept with probability 0.5. The draw is independent of the
// --faults selection, so the run's random stream does not depend on it.
func drawMask(r *twinrt.Rand, numActions int, sm *swarmMask) {
	if cap(sm.actions) < numActions {
		sm.actions = make([]bool, numActions)
	}
	sm.actions = sm.actions[:numActions]
	for i := range sm.actions {
		sm.actions[i] = r.Bool(0.5)
	}
	for i := range sm.faults {
		if i == restartIndex {
			sm.faults[i] = true
			continue
		}
		sm.faults[i] = r.Bool(0.5)
	}
	sm.active = true
}

// chooseMask draws the run's swarm mask given the unmasked initial enabled
// set evs (already filtered by --faults). If evs is empty the run uses no
// mask; if every draw (the first plus maxMaskRedraws) leaves it empty the run
// uses no mask either (§8.3).
func (w *worker) chooseMask(r *twinrt.Rand, evs []twinrt.Event, sm *swarmMask) {
	sm.active = false
	nonEmpty := false
	for i := range evs {
		if evs[i].Type != twinrt.EventGuardError && w.allowed(&evs[i], sm) {
			nonEmpty = true
			break
		}
	}
	if !nonEmpty {
		return
	}
	for draw := 0; draw <= maxMaskRedraws; draw++ {
		drawMask(r, len(w.e.schema.Actions), sm)
		for i := range evs {
			if evs[i].Type != twinrt.EventGuardError && w.allowed(&evs[i], sm) {
				return
			}
		}
	}
	sm.active = false
}
