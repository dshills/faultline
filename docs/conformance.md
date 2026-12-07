# Conformance testing

Once a twin passes and is frozen, it becomes an **oracle**: a precise,
executable statement of how your system should behave. `faultline conform`
drives your real implementation through the same events as the twin and
checks every step.

```
          frozen twin ──► generate event ──► twin outcome(s)
                                │                  │
                                ▼                  ▼
your code ◄── adapter ◄── same event      compare return value + observed state
```

At each step, the implementation's return value and observed state must match
at least one outcome the twin allows. The first mismatch, a **divergence**,
is shrunk to a minimal trace and saved as
`.faultline/corpus/divergence-<id>.trace.json`.

## Before you start

- **Freeze first.** `conform` needs a fresh lock, so run `faultline run` and
  then `faultline freeze`. If `twin.yaml` or the generated code has changed
  since the freeze, `conform` exits 5. If only the spec or plan has drifted, it
  warns, and with `--strict` it exits 5.
- **Choose what to compare.** Only the state listed under the twin's `observe`
  key is compared, plus whether each instance is up (`<actor>#<i>.up`). Your
  implementation's internals can be organized however you like.

## What gets sent

`conform` replays the corpus first, then generates random traces from the
twin. Your adapter receives actions plus `crash`, `restart` and
`global_crash`. An adapter may declare any of those three unsupported.

Message faults (`drop`, `duplicate`, `reorder`) and partial writes are never
sent to an implementation, because they need hooks inside your code. Explore
them in the twin instead.

## Option 1: Go adapter

If your system is written in Go, implement `conformance.Adapter`:

```go
type Adapter interface {
    Reset(ctx context.Context) error                                  // fresh system, initial state
    Apply(ctx context.Context, e twinrt.Event) (*twinrt.Value, error) // perform the action; return its value if it has one
    Crash(ctx context.Context, inst twinrt.InstanceRef) error
    Restart(ctx context.Context, inst twinrt.InstanceRef) error
    GlobalCrash(ctx context.Context) error                            // crash everything; volatile shared state is lost
    Observe(ctx context.Context) (twinrt.Observation, error)
}
```

Then call `conformance.Run` from an ordinary Go test, passing the generated
twin package (`faultline compile` writes it to `codegen.package_dir`):

```go
import (
    "testing"

    "github.com/dshills/faultline/conformance"
    "github.com/dshills/faultline/twinrt"

    twin "example.com/myservice/internal/faultlinetwin"
)

func TestConformance(t *testing.T) {
    conformance.Run(t, twin.New(), newAdapter(), conformance.Options{
        Runs: 300, Depth: 30, Seed: 1,
        Unsupported: []twinrt.EventType{twinrt.EventGlobalCrash},
    })
}
```

`Options`:

| Field | Default | Meaning |
|-------|---------|---------|
| `Runs` | 2000 | Number of random traces. |
| `Depth` | 30 | Maximum events per trace. |
| `Seed` | random | 0 picks a random seed, which is always logged. |
| `FaultRate` | engine default | Chance that a step is a crash or restart. |
| `Unsupported` | none | Event types your adapter can't perform. |
| `StepTimeout` | 5s | Deadline for each adapter call. |
| `CorpusDir` | `.faultline/corpus` | Where traces are read and written. |
| `NoCorpus` | false | Skip replaying the corpus. |
| `IRSHA256` | | Twin hash recorded in saved traces. |

Run it with `go test`, or through Faultline to get the standard report and
exit codes:

```sh
faultline conform --go-test TestConformance
```

With `--go-test`, set runs, depth and seed in `conformance.Options`. The CLI
flags for them have no effect. Faultline exits 7 if the build fails, no test
matches, or a test fails without reporting a conformance result.

## Option 2: Subprocess adapter (any language)

Write a small program that reads JSON requests on stdin and writes one JSON
response per line on stdout:

```sh
faultline conform --cmd "./bin/adapter" --runs 2000 --depth 30 --seed 1
```

| Request | Successful response |
|---------|---------------------|
| `{"id":1,"op":"hello","protocol":1,"twin":"…","ir_sha256":"…"}` (always first) | `{"id":1,"ok":true,"protocol":1,"unsupported":["global_crash"]}` |
| `{"id":N,"op":"reset"}` | `{"id":N,"ok":true}` |
| `{"id":N,"op":"apply","event":{…}}` | `{"id":N,"ok":true,"value":<value or null>}` |
| `{"id":N,"op":"crash","instance":"server#0"}` | `{"id":N,"ok":true}` |
| `{"id":N,"op":"restart","instance":"server#0"}` | `{"id":N,"ok":true}` |
| `{"id":N,"op":"global_crash"}` | `{"id":N,"ok":true}` |
| `{"id":N,"op":"observe"}` | `{"id":N,"ok":true,"observation":{"<path>":<value>,…}}` |

Rules:

- One request at a time. Each response echoes the request's `id`.
- Report a failure with `{"id":N,"ok":false,"error":"…"}`.
- Your program's stderr is passed through, so use it for logging.
- A malformed line, a mismatched `id`, the process exiting, or no reply within
  `--step-timeout` counts as an adapter error. On a timeout the process gets
  SIGTERM, then SIGKILL one second later.
- The command is split with shell-word rules and run **without** a shell.

The full message schema is in
[`conformance/protocol.schema.json`](../conformance/protocol.schema.json).

## A worked example

[`testdata/conform/order_lifecycle`](../testdata/conform/order_lifecycle) is a
complete project with both adapter styles: a twin with an `observe` list, a Go
implementation (`impl/`), a subprocess adapter (`cmd/adapter/`), and a Go
adapter test (`impl/conform_test.go`). Building with `-tags buggy` seeds a
bug, so you can watch a divergence get caught.

To try it, copy the directory somewhere and point the `replace` directive in
its `go.mod` at your Faultline checkout. Then lower `freeze.min_runs` so a
short run can be frozen:

```text
$ printf 'freeze:\n  min_runs: 200\n' > .faultline/config.yaml
$ faultline run --seed 1 --runs 300 --depth 20
PASS  300 runs, 2880 states checked, no violations
$ faultline freeze
frozen order_lifecycle (ir c1d9e8afd004) in .faultline/faultline.lock
$ go build -o adapter ./cmd/adapter && go build -tags buggy -o adapter-buggy ./cmd/adapter
$ faultline conform --cmd ./adapter --seed 1 --runs 300
PASS  conformance: 300 runs, 7692 steps, no divergence
$ faultline conform --cmd ./adapter-buggy --seed 1 --runs 300
FAIL  divergence on captured after 3 events (shrunk from 9)

  #  event
  0  (init)
  1  gateway#0  Confirm()
  2  orders#0  HandleConfirm()  <- confirmations gateway#0→orders#0 @0
  3  orders#0  Cancel()
     ✗ captured: twin false, implementation true

  Minimal    yes
  Trace      .faultline/corpus/divergence-5b9251e151ee.trace.json
```

The buggy build forgets to refund the payment when an order is cancelled.
Faultline found that within three steps.
