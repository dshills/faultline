# Commands

Run `faultline <command> --help` for a command's full description and
examples. Exit codes are listed [at the end](#exit-codes).

| Command | What it does | Uses the LLM |
|---------|--------------|:------------:|
| [`init`](#init) | Create `.faultline/config.yaml` and `.faultline/.gitignore`. | |
| [`check`](#check) | Extract if `twin.yaml` is missing, then compile and run. The everyday command. | First run only |
| [`extract`](#extract) | Generate `twin.yaml` from the spec and plan. | ✓ |
| [`validate`](#validate) | Run the static IR checks. | |
| [`compile`](#compile) | Validate, generate Go, and build the harness. | |
| [`run`](#run) | Replay the corpus, then explore. | |
| [`replay`](#replay) | Re-execute a saved trace step by step. | |
| [`shrink`](#shrink) | Shrink a saved trace again. | |
| [`freeze`](#freeze) | Lock a passing twin as the conformance oracle. | |
| [`status`](#status) | Show extraction, freeze and staleness state. | |
| [`conform`](#conform) | Test an implementation against the frozen twin. | |
| [`explain`](#explain) | Show an IR element next to its source lines. | |
| `version` | Print the Faultline version, commit and runtime version. | |

## Global flags

These work with every command:

```text
      --dir string      project root (default ".")
      --format string   output format: text or json (default "text")
      --no-color        disable ANSI color (or set NO_COLOR)
      --out string      write the report to a file instead of stdout
      --plan string     plan file (default specs/PLAN.md if it exists; --plan="" disables)
      --quiet           suppress progress output on stderr
      --spec string     spec file (default specs/SPEC.md)
      --verbose         verbose diagnostics on stderr (API keys are redacted)
```

`--format json` produces a machine-readable report. Its schema is in
[`schemas/report.schema.json`](../schemas/report.schema.json).

## init

```sh
faultline init [--force]
```

Writes a default `.faultline/config.yaml` (see [Configuration](configuration.md))
and a `.faultline/.gitignore` that ignores `build/` and `cache/`. `--force`
replaces an existing config.

## check

```sh
faultline check [--provider P] [--model M] [exploration flags]
```

The command you will run most. It extracts only when `.faultline/twin.yaml`
doesn't exist, so once the twin exists, `check` never touches the network.
It then compiles and runs, and takes the same [exploration flags](#exploration-flags)
as `run`.

## extract

```sh
faultline extract [--provider P] [--model M] [--force] [--no-cache]
```

Asks the LLM for a twin, validates it, and asks for repairs (up to
`llm.max_repair_attempts`). On success it writes `.faultline/twin.yaml` and
`.faultline/coverage.json` and prints the assumptions and uncovered spec
sections. If every repair fails, it writes `.faultline/twin.rejected.yaml` and
exits 3.

- `--force` replaces an existing twin and keeps the old one as `twin.yaml.bak`.
  Without it, an existing twin is never overwritten.
- `--no-cache` skips the extraction cache. The cache is keyed by the documents,
  provider, model and prompt version.

## validate

```sh
faultline validate
```

Runs every static check on the twin: syntax, types, references to spec lines,
the expression allow-list, and the state-space bound. Errors exit 4. Warnings
(`V-WARN-*`) are printed but exit 0.

## compile

```sh
faultline compile
```

Validates the twin, writes the generated Go package to
`<codegen.package_dir>/twin_gen.go` (and a `doc.go` the first time), and builds
the harness binary. Builds are cached by content, so recompiling an unchanged
twin is nearly instant.

## run

```sh
faultline run [exploration flags]
```

Compiles if needed, replays every saved counterexample in
`.faultline/corpus/`, then explores. New counterexamples are shrunk and saved
to the corpus. A passing run is recorded for `freeze`.

### Exploration flags

Shared by `run` and `check`:

```text
      --mode string        random, swarm, or exhaustive (default from config: swarm)
      --runs int           number of random runs (default from config: 100000)
      --depth int          maximum events per run (default from config: 50)
      --seed uint          master seed (default random; always printed)
      --faults string      override enabled fault kinds, e.g. crash,partial_write,drop; none disables all
      --fault-rate float   probability a step is a fault event (default from config: 0.05)
      --stop-after int     stop after this many distinct violation names; 0 collects all (default 1)
      --max-states int     state cap for exhaustive mode (default 1000000)
      --timeout duration   wall-clock budget (default from config: 1m)
      --workers int        parallel explorer goroutines (default: number of CPUs)
      --no-shrink          report counterexamples without shrinking
```

`--faults` accepts `crash`, `partial_write`, `global_crash`, `drop`,
`duplicate` and `reorder`. You can't select `restart`, because a crashed
instance can always restart.

The result depends only on the twin, the seed and the flags. `--workers`
changes speed, never results.

## replay

```sh
faultline replay <trace-file> [--full]
```

Re-executes a saved trace and prints each step with the state it changed.
`--full` prints the complete state after every step. Exits 1 if the trace still
ends in a violation. If the twin has changed since the trace was recorded,
`replay` warns and continues.

## shrink

```sh
faultline shrink <trace-file>
```

Shrinks a saved counterexample again, for example after you edit the twin, and
saves the result to the corpus.

## freeze

```sh
faultline freeze [--accept-drift]
```

Writes `.faultline/faultline.lock`. It refuses (exit 5) unless the most recent
`run` of this exact twin passed with at least `freeze.min_runs` runs, or
completed an exhaustive search. `--accept-drift` freezes even though the spec
or plan changed after extraction.

## status

```sh
faultline status [--strict]
```

Shows whether a twin exists, whether its generated code is current, and the
freeze state (`fresh`, `not_frozen`, or a `stale: …` reason). `--strict` exits
5 unless the lock is fresh.

## conform

```sh
faultline conform --cmd "<adapter command>" [--runs N] [--depth N] [--seed S] [--step-timeout 5s] [--strict]
faultline conform --go-test <TestName>
```

Tests your implementation against the frozen twin. See
[Conformance testing](conformance.md).

## explain

```sh
faultline explain <name>
```

Prints the YAML for an IR element (a type, constant, global, actor, state
variable, channel, action or invariant) with the spec and plan lines it refers
to. Write an actor's state variable as `actor.var` when the bare name is
ambiguous.

## Exit codes

Exit codes are stable across versions.

| Code | Meaning |
|------|---------|
| 0 | Success. No violation or divergence was found, or the command completed. |
| 1 | An invariant was violated or a deadlock was found (`run`, `check`, `replay`), or conformance didn't pass (`conform`). |
| 2 | Usage error: bad flags, missing files, or an invalid config. |
| 3 | Extraction failed: the LLM is unavailable or misconfigured, or the twin still failed validation after every repair. |
| 4 | Model error: validation, code generation or the Go build failed. |
| 5 | Freeze state error: no lock or a stale lock for `conform`, or `freeze` refused. |
| 6 | Internal error, which is a bug in Faultline. Please report it. |
| 7 | External tool failure: `go test` failed for a reason other than a conformance result. |
| 8 | I/O error: a file Faultline must write could not be written. |

When several conditions apply, Faultline exits with the lowest non-zero code.
