// Package explore runs random, swarm, and exhaustive exploration of a twin
// (SPEC.md §8).
//
// Run takes a model factory and Options and returns a Report whose
// deterministic parts depend only on the model, the seed, and the options,
// never on the worker count or goroutine scheduling (§8.5).
//
// # Contracts with generated models
//
// Beyond twinrt.Model, the explorer relies on these conventions:
//
//   - Enabled(s, mask) returns events in canonical order (§6.3.3). The
//     explorer passes a mask that encodes only the --faults selection; swarm
//     masks are applied by the explorer itself, because it also needs the
//     unmasked set to tell a deadlock from a masked end (§8.6) and to decide
//     mask redraws (§8.3). The explorer filters the returned events by the
//     --faults selection again, so a model may ignore the mask.
//   - Guard errors (§8.7, §12.1): when Enabled returns a single guard_error
//     event, the explorer calls Apply(s, thatEvent) to learn the error kind.
//     Apply must return one Outcome whose Err is the guard's ModelError
//     (Context "guard") and whose State is s.
//   - Apply returns exactly one Outcome; Err and Fail end the run at the
//     outcome's state without checking invariants there.
//   - Cancellation: if the model implements twinrt.Abortable, each worker's
//     model gets its own AbortFlag, set when the timeout expires or when
//     in-flight work becomes irrelevant (§8.5). Results computed while the
//     flag is set are discarded.
//
// # Counting
//
// Coverage (§8.8) counts, per action and per fault kind, every fully bound
// event in the effective enabled set (after the --faults selection and the
// swarm mask) of each state whose enabled set is computed, and every event
// that fires. Per invariant, "checked" counts states whose invariants were
// evaluated. States at the depth limit are checked against invariants but
// their enabled set is not computed, so traces never exceed --depth events.
//
// The report lists one violation per distinct violation name: the first
// occurrence in run-index order (random, swarm) or in BFS commit order
// (exhaustive, where it is therefore a shortest counterexample).
package explore
