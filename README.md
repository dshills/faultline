# faultline

Faultline turns a `SPEC.md` (and optionally a `PLAN.md`) into a small executable
behavioral model, the **twin**, and attacks it with randomized interleavings,
crash-restarts, partial writes, and message faults before production code
exists. When an invariant breaks it prints a shrunk counterexample, usually
3–10 steps, that points back to the spec lines involved.

Once the twin passes, you **freeze** it. The frozen twin becomes a conformance
oracle: `faultline conform` differential-tests the real implementation against
it step by step.

The full specification is [`specs/SPEC.md`](specs/SPEC.md). This README
summarizes it. Where they differ, the spec wins.

## Contents

- [Install](#install)
- [Requirements](#requirements)
- [Quick start](#quick-start)
- [Where it fits](#where-it-fits)
- [Commands](#commands)
- [Exit codes](#exit-codes)
- [Configuration](#configuration)
- [Twin IR](#twin-ir)
- [Conformance guide](#conformance-guide)
- [Project layout](#project-layout)
- [Determinism, offline use, and security](#determinism-offline-use-and-security)
- [Development](#development)

## Install

```sh
go install github.com/dshills/faultline/cmd/faultline@latest
```

Or from a checkout (version and commit are stamped through ldflags):

```sh
make build        # writes bin/faultline
make dist         # cross-compiles darwin/linux × amd64/arm64 into dist/
```

## Requirements

- **Go toolchain ≥ 1.23** on `PATH`, or set `FAULTLINE_GO` to the `go` binary.
  Faultline compiles each twin into a local harness binary and doesn't bundle a
  compiler. Without a usable toolchain, `compile`, `run`, and `check` exit 4.
- **An LLM API key, for extraction only.** Faultline reads the key only from
  the selected provider's standard environment variable:

  | `llm.provider` | API key variable |
  |----------------|------------------|
  | `anthropic` (default) | `ANTHROPIC_API_KEY` |
  | `openai` | `OPENAI_API_KEY` |
  | `gemini` | `GEMINI_API_KEY` |
  | `openrouter` | `OPENROUTER_API_KEY` |

  No model is built in. You must set `llm.model` in the config, set
  `FAULTLINE_LLM_MODEL`, or pass `--model`. Commands that don't extract need
  neither a key nor a model.

## Quick start

```sh
cd myservice                    # contains specs/SPEC.md (and maybe specs/PLAN.md)
faultline init                  # writes .faultline/config.yaml and .faultline/.gitignore
```

Edit `.faultline/config.yaml` to choose a provider and model:

```yaml
llm:
  provider: anthropic           # anthropic | openai | gemini | openrouter
  model: "<model id>"
```

```sh
export ANTHROPIC_API_KEY=...
faultline check                 # extract (first time only), compile, explore
```

`check` writes `.faultline/twin.yaml` and `.faultline/coverage.json`. Review the
twin, especially the `assumptions` and uncovered spec sections that extraction
reports. Edit it by hand if you need to, then rerun `faultline check`. After the
first extraction, `check` is offline. Running a buggy model (the `lost_update`
reference model from `testdata/models`) looks like this:

```text
$ faultline run --seed 1 --runs 10000
compiled lost_update (ir 17677d52a7c3); harness built
exploring lost_update: mode swarm, seed 1, runs 10000, depth 50
FAIL  invariant NoLostUpdate violated after 4 events
      seed 10451216379200822465 run 0   mode swarm   twin lost_update (ir 17677d52)

  #  event                                         changed state
  0  (init)
  1  server#0  ReadCounter()                       server#0.phase: idle → holding
  2  server#1  ReadCounter()                       server#1.phase: idle → holding
  3  server#1  WriteCounter()                      completed: 0 → 1
                                                   counter: 0 → 1
                                                   server#1.phase: holding → done
  4  server#0  WriteCounter()                      completed: 1 → 2
                                                   server#0.phase: holding → done
     ✗ NoLostUpdate
         NoLostUpdate is false

  Invariant  NoLostUpdate   SPEC.md:23-24
  Actions    ReadCounter SPEC.md:10-11 · WriteCounter SPEC.md:12-13 SPEC.md:26
  Minimal    yes
  Replay     faultline replay .faultline/corpus/c9b8ce41bfc3.trace.json
faultline: violation found: NoLostUpdate
```

Fix the spec, or the twin if extraction got it wrong, and run again. Saved
counterexamples stay in `.faultline/corpus/` and are replayed on every `run` as
regression cases. When the twin passes with enough runs, freeze it:

```sh
faultline run                   # default 100000 runs; freeze needs freeze.min_runs
faultline freeze                # writes .faultline/faultline.lock
```

## Where it fits

From SPEC §1.4:

```
SPEC.md ─► speccritic ─► faultline check ─► PLAN.md ─► plancritic ─► faultline check (with plan) ─► freeze
                                                                                                  │
implement phase N ─► prism ─► realitycheck ─► faultline conform ◄─────────────────────────────────┘
```

`PLAN.md` is optional. When it's present, extraction uses it to refine the model,
for example to add a WAL or retries described in the plan.

## Commands

| Command | Purpose | LLM / network |
|---------|---------|---------------|
| `faultline init` | Create `.faultline/config.yaml` and `.faultline/.gitignore`. | No |
| `faultline extract` | Generate `twin.yaml` from the spec and plan. | **Yes** |
| `faultline validate` | Run static IR checks (SPEC §7). | No |
| `faultline compile` | Validate, generate Go, and build the harness. | No |
| `faultline run` | Compile if needed, replay the corpus, and explore. | No |
| `faultline check` | `extract` (only if `twin.yaml` is missing), then `compile` and `run`. | Only when extracting |
| `faultline replay <trace-file>` | Re-execute a saved trace step by step. | No |
| `faultline shrink <trace-file>` | Re-shrink a saved counterexample into the corpus. | No |
| `faultline freeze` | Record the passing twin as the conformance oracle. | No |
| `faultline status` | Report extraction, freeze, and staleness state. | No |
| `faultline conform` | Differential-test an implementation against the frozen twin. | No |
| `faultline explain <name>` | Print an IR element with its spec/plan source lines. | No |
| `faultline version` | Print the version, commit, and `twinrt` version. | No |

Run `faultline <command> --help` to see each command's full description and
examples.

### Global flags

```text
      --dir string      project root (default ".")
      --format string   output format: text or json (default "text")
      --no-color        disable ANSI color
      --out string      write the report to a file instead of stdout
      --plan string     plan file (default specs/PLAN.md if it exists; --plan="" disables)
      --quiet           suppress progress output on stderr
      --spec string     spec file (default specs/SPEC.md)
      --verbose         verbose diagnostics on stderr
```

Setting the `NO_COLOR` environment variable also disables color.

### Command flags

| Command | Flags |
|---------|-------|
| `init` | `--force` overwrite an existing config |
| `extract` | `--provider`, `--model`, `--force` (overwrite `twin.yaml`, keeping `twin.yaml.bak`), `--no-cache` |
| `run`, `check` | exploration flags below; `check` also takes `--provider` and `--model` |
| `replay` | `--full` print the complete state after each step |
| `freeze` | `--accept-drift` freeze even if the spec or plan changed since extraction |
| `status` | `--strict` exit 5 unless the lock is fresh, counting document drift |
| `conform` | `--cmd`, `--go-test`, `--strict`, `--runs`, `--depth`, `--seed`, `--step-timeout` (see [Conformance guide](#conformance-guide)) |
| `validate`, `compile`, `shrink`, `explain`, `version` | none |

Exploration flags (`run`, `check`):

```text
      --depth int          maximum events per run (default from config)
      --fault-rate float   probability a step is a fault event (default from config) (default -1)
      --faults string      override enabled fault kinds, e.g. crash,partial_write,drop; none disables all
      --max-states int     state cap for exhaustive mode (default 1000000)
      --mode string        random, swarm, or exhaustive (default from config)
      --no-shrink          report counterexamples without shrinking
      --runs int           number of random runs (default from config)
      --seed uint          master seed (default random; always printed)
      --stop-after int     stop after this many distinct violation names; 0 collects all (default 1)
      --timeout duration   wall-clock budget (default from config)
      --workers int        parallel explorer goroutines (default NumCPU)
```

`--faults` accepts `crash`, `partial_write`, `global_crash`, `drop`, `duplicate`,
and `reorder`. `restart` isn't selectable because a down instance can always
restart.

## Exit codes

Exit codes are stable across versions (SPEC §5.4).

| Code | Meaning |
|------|---------|
| 0 | Success: no violation and no divergence, or the command completed. |
| 1 | Invariant violation or deadlock (`run`, `check`, `replay`), or a conformance result other than pass (`conform`). |
| 2 | Usage error: bad flags, missing files, or invalid config. |
| 3 | Extraction failure: LLM unavailable or misconfigured, or the IR still failed validation after all repair attempts. |
| 4 | Model error: IR validation, codegen, or the Go build failed. |
| 5 | Freeze state error: `conform` without a lock or with a stale lock, or `freeze` refused. |
| 6 | Internal error (a bug in Faultline). |
| 7 | External tool failure: `conform --go-test` where `go test` failed for a reason other than a conformance result. |
| 8 | I/O error: a file Faultline must persist (twin, lock, corpus trace, `--out` report, `coverage.json`) could not be written. |

Usage errors are detected before any other work starts. When several other
conditions apply, Faultline exits with the lowest non-zero code.

## Configuration

`.faultline/config.yaml`, as written by `faultline init`:

```yaml
spec: specs/SPEC.md
plan: specs/PLAN.md
llm:
  provider: anthropic
  model: ""
  max_repair_attempts: 2
  timeout: 3m0s
codegen:
  package_dir: internal/faultlinetwin
explore:
  runs: 100000
  depth: 50
  mode: swarm
  fault_rate: 0.05
  timeout: 1m0s
freeze:
  min_runs: 100000
conform:
  runs: 2000
  depth: 30
  step_timeout: 5s
```

Precedence, highest first: command-line flags, then environment variables
(`FAULTLINE_LLM_PROVIDER`, `FAULTLINE_LLM_MODEL`, `FAULTLINE_SEED`), then
`config.yaml`, then built-in defaults. Unknown keys are a usage error.

## Twin IR

`.faultline/twin.yaml` is the source of truth. You can edit it by hand, and you
should commit it. It's YAML 1.2 restricted to the JSON schema (no anchors, tags,
or duplicate keys), and JSON with the same structure is also accepted. Unknown
keys are errors. For the full definition, see
[SPEC §6](specs/SPEC.md#6-twin-ir). The validation rules are in §7.

| Key | Contents |
|-----|----------|
| `version`, `name`, `description` | Schema version (must be `1`). `name` matches `[a-z][a-z0-9_]*` and has at most 40 characters. |
| `sources` | `spec` and `plan` paths with their sha256, used for drift detection. |
| `types` | Named finite types: `bool`, `int[lo..hi]`, `enum{a, b}`, `ref<actor>`, `record{f: T}`, `set<T>`, `map<K, V>`, `seq<T, N>`, `opt<T>`. |
| `constants` | Integer or boolean literals, usable in bounds, counts, and expressions. |
| `globals` | Shared state with a `type`, `durability` (`durable` or `volatile`), and optional `init`. |
| `actors` | `count` instances (1–8), each with its own `state`, plus an optional `on_restart` effect. |
| `channels` | Typed message queues between actors, with `capacity` (1–16) and `fifo` or `unordered` ordering. |
| `actions` | `actor`, `params`, an optional `receive`, a `guard`, an `effect`, `atomic` (default `true`), and optional `returns`. |
| `invariants` | `[A-Z]…`-named boolean expressions, checked in the initial state and after every event. |
| `terminal` | Optional expression. When it's true, a state with no enabled events isn't a deadlock. |
| `faults` | `crash_restart`, `partial_write`, `global_crash`, and `messages` (`drop`, `duplicate`, `reorder`), each with budgets. |
| `observe` | The state that `conform` compares, as globals or `actor.var`. |
| `assumptions` | Informational `{text, refs}` entries recorded by extraction. |

Every action and invariant must carry `refs` such as `"SPEC.md:44-49"`. The
validator checks that each reference falls within the file's line count.
Guards, effects, and invariants use a **restricted subset of Go syntax**. The
validator parses each one with `go/parser` and checks it against an allow-list
of AST node kinds. That allow-list is the security boundary between LLM output
and executed code. It permits literals, arithmetic and comparisons, `&&`, `||`,
and `!`, indexing, field access, `x@inst`, the builtins (`len`, `has`, `head`,
`tail`, `count`, `isnone`, `some`, `instances`), the quantifiers `all` and
`any`, and the statements `let`, assignment, `if`, `for v in D`, `delete`,
`add`, `remove`, `append`, `send`, `choose`, `return`, and `fail`.

Here is a minimal example, taken from `testdata/models/lost_update/buggy.twin.yaml`:

```yaml
version: 1
name: lost_update
types:
  Count: int[0..Servers]
  Phase: enum{idle, holding, done}
constants:
  Servers: 2
globals:
  - { name: counter,   type: Count, durability: durable, refs: ["SPEC.md:5-6"] }
  - { name: completed, type: Count, durability: durable, refs: ["SPEC.md:23-24"] }
actors:
  - name: server
    count: Servers
    state:
      - { name: phase, type: Phase, durability: volatile }
      - { name: local, type: Count, durability: volatile }
actions:
  - name: ReadCounter
    actor: server
    guard: phase == idle
    effect: |
      local = counter
      phase = holding
    refs: ["SPEC.md:10-11"]
  - name: WriteCounter
    actor: server
    guard: phase == holding
    effect: |
      counter = local + 1
      completed = completed + 1
      phase = done
    refs: ["SPEC.md:12-13"]
invariants:
  - name: NoLostUpdate
    expr: counter == completed
    refs: ["SPEC.md:23-24"]
terminal: all(s in instances(server), phase@s == done)
```

The real file also has `sources`, actor `refs`, and a `faults` block. All of its
faults are disabled with spec references, so `validate` reports no warnings.

## Conformance guide

`faultline conform` drives your implementation through an **adapter** that you
write. It replays the corpus first and then runs random traces generated from
the frozen twin's enabled events. At each step, the implementation's return
value and observation must equal those of at least one twin outcome. Only the
state listed under `observe`, plus each instance's `<actor>#<i>.up`, is
compared, so internals can be structured freely.

`conform` requires a fresh lock. Without one, or when `twin.yaml` or the
generated package has changed since `freeze`, it exits 5. If only the spec or
plan has drifted, it prints a warning, and with `--strict` it exits 5.
Divergences are shrunk and saved as `.faultline/corpus/divergence-<id>.trace.json`.

In v1, message faults (`drop`, `duplicate`, `reorder`) and `partial` are never
sent to an implementation. Adapters may also declare `crash`, `restart`, or
`global_crash` unsupported.

### Go adapter

Implement `conformance.Adapter`:

```go
type Adapter interface {
    Reset(ctx context.Context) error                                  // fresh system, initial state
    Apply(ctx context.Context, e twinrt.Event) (*twinrt.Value, error) // perform action; return value if declared
    Crash(ctx context.Context, inst twinrt.InstanceRef) error
    Restart(ctx context.Context, inst twinrt.InstanceRef) error
    GlobalCrash(ctx context.Context) error                            // crash everything; volatile shared state lost
    Observe(ctx context.Context) (twinrt.Observation, error)
}
```

Call `conformance.Run` from an ordinary test, passing the generated twin
package (`faultline compile` writes it to `codegen.package_dir`):

```go
func TestConformance(t *testing.T) {
    conformance.Run(t, twin.New(), newAdapter(), conformance.Options{
        Runs: 300, Depth: 30, Seed: 1,
        Unsupported: []twinrt.EventType{twinrt.EventGlobalCrash},
    })
}
```

`Options` sets `Runs` (default 2000), `Depth` (default 30), `Seed` (0 means
random and is always logged), `FaultRate`, `Unsupported`, `CorpusDir` (default
`.faultline/corpus`), `NoCorpus`, `StepTimeout` (default 5s), and `IRSHA256`.
Every adapter call gets a context with a `StepTimeout` deadline. If a call
doesn't return in time, `Run` records an `adapter_error` and abandons that call.

Run the test directly with `go test`, or through Faultline:

```sh
faultline conform --go-test TestConformance   # runs go test -json -run TestConformance ./...
```

`Run` logs a `FAULTLINE-RESULT {...}` line that Faultline reads. When `--go-test`
is used, `--runs`, `--depth`, `--seed`, and `--step-timeout` have no effect; set
them in `conformance.Options` instead. If the build fails, no test matches, or a
test fails without that line, Faultline exits 7.

### Subprocess adapter (any language)

```sh
faultline conform --cmd "./bin/adapter" [--runs N] [--depth N] [--seed S] [--step-timeout 5s]
```

Faultline splits the command with POSIX shell-word rules and runs it without a
shell. It then exchanges one JSON object per line: requests go to the adapter's
stdin and responses come from its stdout, one request at a time, and each
response echoes the request's `id`. The adapter's stderr is passed through.

| Request | Successful response |
|---------|---------------------|
| `{"id":1,"op":"hello","protocol":1,"twin":"…","ir_sha256":"…"}` (always first) | `{"id":1,"ok":true,"protocol":1,"unsupported":["global_crash"]}` |
| `{"id":N,"op":"reset"}` | `{"id":N,"ok":true}` |
| `{"id":N,"op":"apply","event":{…}}` | `{"id":N,"ok":true,"value":<value or null>}` |
| `{"id":N,"op":"crash","instance":"server#0"}` | `{"id":N,"ok":true}` |
| `{"id":N,"op":"restart","instance":"server#0"}` | `{"id":N,"ok":true}` |
| `{"id":N,"op":"global_crash"}` | `{"id":N,"ok":true}` |
| `{"id":N,"op":"observe"}` | `{"id":N,"ok":true,"observation":{"<path>":<value>,…}}` |

Any request may instead be answered with `{"id":N,"ok":false,"error":"…"}`. All
of the following are adapter errors: an `ok:false` response, a malformed line,
a mismatched `id`, a different `protocol`, the process exiting, or no response
within `--step-timeout`. On a timeout, the process gets SIGTERM and, after a 1 s
grace period, SIGKILL. The JSON Schema is in
[`conformance/protocol.schema.json`](conformance/protocol.schema.json). SPEC
§12.3 is normative.

### Worked example

[`testdata/conform/order_lifecycle`](testdata/conform/order_lifecycle) is a
complete project: a twin with an `observe` list, a Go implementation
(`impl/`), a subprocess adapter (`cmd/adapter`), and a Go adapter test
(`impl/conform_test.go`). Building with `-tags buggy` seeds a bug. To try it,
copy the directory, point its `replace` directive at your faultline checkout,
and lower `freeze.min_runs` so a short run can be frozen:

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
      run 0   seed 1   twin order_lifecycle (ir c1d9e8afd004)

  #  event
  0  (init)
  1  gateway#0  Confirm()
  2  orders#0  HandleConfirm()  <- confirmations gateway#0→orders#0 @0
  3  orders#0  Cancel()
     ✗ captured: twin false, implementation true

  Minimal    yes
  Trace      .faultline/corpus/divergence-5b9251e151ee.trace.json
$ faultline conform --go-test TestConformance
PASS  conformance via go test -run TestConformance: 1 result(s), all pass
```

(The output above is abridged to the verdict lines.)

## Project layout

```
<project root>/
├── specs/SPEC.md, specs/PLAN.md
├── .faultline/
│   ├── config.yaml          # configuration
│   ├── .gitignore           # build/ and cache/
│   ├── twin.yaml            # Twin IR — commit
│   ├── coverage.json        # assumptions and uncovered spec sections from the last extraction
│   ├── faultline.lock       # freeze record — commit
│   ├── corpus/              # counterexamples and divergences (<id>.trace.json) — commit
│   ├── build/               # generated harness module (gitignored)
│   └── cache/               # extraction cache, harness binaries, last-run.json (gitignored)
└── internal/faultlinetwin/  # generated Go twin package (codegen.package_dir) — commit
```

Extraction also writes `.faultline/twin.yaml.bak` when it overwrites a twin
with `--force`, and `.faultline/twin.rejected.yaml` when repair fails. The
generated package lives outside `.faultline/` because Go import paths can't
contain path elements that begin with `.`.

## Determinism, offline use, and security

- **Only extraction uses an LLM.** `extract`, and `check` when `twin.yaml` is
  missing, are the only commands that call a provider or use the network. Every
  other command is offline. The harness is built with `GOPROXY=off` against an
  embedded copy of `twinrt`. CI enforces this by running the non-extracting
  suite inside a Linux network namespace (`unshare -rn`).
- **Reproducible.** Given the same IR, seed, flags, and Faultline version,
  output is byte-identical apart from timing fields (`duration_ms`,
  `runs_per_sec`) and `config.workers`. `--workers` doesn't change results.
  The exception is a run cut short by `--timeout`. The seed is always printed,
  so you can rerun any result with `--seed`. For `conform`, the event sequence
  is deterministic only as long as the implementation's responses are.
- **LLM output is untrusted.** It becomes code only through the validated AST
  allow-list. The generated twin package imports only `twinrt` and does no I/O.
  The harness `main` comes from a fixed template, never from the IR, and runs
  locally with your privileges. Extraction responses are validated and
  repaired, never executed directly.
- **Data handling.** Spec and plan contents are sent only to the configured
  provider, and only during extraction. API keys come from environment variables
  only. They're never written to files, caches, or reports, and `--verbose`
  output redacts them.
- **Adapters run as given.** The `--cmd` adapter runs exactly as you specify it.
  Faultline never builds shell commands from IR or spec content.

See SPEC [§3.2](specs/SPEC.md#32-determinism-boundary) and
[§17](specs/SPEC.md#17-security-and-privacy) for details.

## Development

```sh
make test         # go test ./...
make race         # go test -race ./...
make lint         # golangci-lint run ./...
make e2e          # end-to-end tests against the built binary (-tags e2etest)
make acceptance   # reference models and acceptance criteria (-tags acceptance, up to 60m)
make bench        # benchmarks
make perf         # manual P1–P4 measurement (scripts/perf.sh)
```

CI tests linux/amd64, linux/arm64, darwin/arm64, and darwin/amd64. It also runs
e2e on Linux and macOS, an offline (`unshare -rn`) job, lint, and a short fuzz.
The nightly workflow runs long fuzzing and the acceptance suite.
