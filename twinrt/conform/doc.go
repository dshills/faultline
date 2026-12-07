// Package conform is the conformance engine shared by the conformance package
// and the harness's conform mode (SPEC.md §12).
//
// Run drives an Adapter through corpus traces and then seeded random runs
// generated from the twin's enabled set, matching every implementation
// result (return value plus observation) against the twin's outcomes modulo
// choose bindings, continuing from the first matching outcome in canonical
// order (§12.4). Divergences are shrunk with twinrt/shrink using the
// implementation as the reproduction oracle.
//
// Client implements Adapter over the subprocess JSONL protocol (§12.3) on a
// pair of pipes; process management (start, SIGTERM/SIGKILL) belongs to the
// caller, which passes a kill function. This package never imports os or
// os/exec.
package conform
