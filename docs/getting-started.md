# Getting started

This guide takes you from nothing to a frozen twin in about ten minutes. You
will:

1. Install Faultline.
2. Run a bundled example that needs no API key, watch it find a bug, and see
   the fix pass.
3. Point Faultline at your own spec.
4. Freeze the result so you can test your implementation against it later.

## 1. Install

You need **Go 1.23 or newer** on your `PATH`. Faultline compiles each model
into a small local program, so it uses your Go toolchain even though you never
write Go yourself.

```sh
go install github.com/dshills/faultline/cmd/faultline@latest
faultline version
```

Prefer a prebuilt binary? Download one for macOS or Linux from the
[latest release](https://github.com/dshills/faultline/releases/latest). The
[README](../README.md#1-install) has copy-and-paste commands that also verify
the checksum.

To build from a checkout instead:

```sh
git clone https://github.com/dshills/faultline
cd faultline
make build            # writes bin/faultline
```

If `go` isn't on your `PATH`, set `FAULTLINE_GO` to the full path of the `go`
binary.

## 2. Try it without an API key

The repository ships hand-written example models in
[`testdata/models`](../testdata/models). Each one comes in a `buggy` and a
`fixed` variant. Because the model already exists, no LLM is involved, so you
can see the whole loop offline.

The `lost_update` example is a counter service in which two servers each read
the counter and then write back `value + 1`.

```sh
mkdir -p demo/specs demo/.faultline && cd demo
cp ../faultline/testdata/models/lost_update/SPEC.md specs/SPEC.md
faultline init
cp ../faultline/testdata/models/lost_update/buggy.twin.yaml .faultline/twin.yaml
faultline check --seed 1 --runs 10000
```

(Adjust the `../faultline` paths to wherever you cloned the repository.)

Faultline finds the classic lost update in four steps:

```text
FAIL  invariant NoLostUpdate violated after 4 events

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
```

How to read this:

- **Each row is one atomic step.** Both servers read `0`, then both write `1`.
  Two increments completed, but the counter only went up once.
- **`Invariant` and `Actions` point back to spec lines,** so you can see which
  sentence was broken and which steps were involved.
- **`Minimal yes`** means no shorter trace reproduces the failure.
- **`Replay`** is the saved trace. It now lives in `.faultline/corpus/` and is
  replayed on every future run as a regression test.

The spec actually describes a conditional write, which the buggy model leaves
out. The fixed variant writes only if the counter still holds the value it
read, and retries otherwise:

```sh
cp ../faultline/testdata/models/lost_update/fixed.twin.yaml .faultline/twin.yaml
faultline check --seed 1 --runs 10000
```

```text
PASS  10000 runs, 45258 states checked, no violations
      seed 1   mode swarm   twin lost_update (ir 9aa1fc60)

  Corpus     1 pass
```

`Corpus 1 pass` is the earlier counterexample being replayed against the fix.

## 3. Use your own spec

Put your spec at `specs/SPEC.md` (and, if you have one, a plan at
`specs/PLAN.md`), then create the Faultline project files:

```sh
cd myservice
faultline init
```

Pick an LLM provider and export its key. Only the first step, *extraction*,
uses the LLM. Everything after it runs offline.

```sh
export ANTHROPIC_API_KEY=...                         # or OPENAI_API_KEY, GEMINI_API_KEY, OPENROUTER_API_KEY
faultline check --provider anthropic --model claude-sonnet-5-5
```

To avoid passing `--provider` and `--model` every time, set them once in
`.faultline/config.yaml`:

```yaml
llm:
  provider: anthropic
  model: claude-sonnet-5-5
```

See [Configuration](configuration.md#llm-providers) for every provider and the
models we have tested.

On its first run, `check`:

1. **Extracts** `.faultline/twin.yaml` from your documents and validates it.
   When validation fails, it sends the errors back to the LLM and asks for a
   repair, up to `llm.max_repair_attempts` times.
2. **Writes** `.faultline/coverage.json`, which lists the assumptions the model
   made and any spec sections no part of the model refers to.
3. **Compiles** the model and **explores** it with crashes, partial writes and
   message faults.

### Review the twin

The extracted twin is meant to be read and edited. Before you trust a verdict:

- Read the `assumptions` that extraction printed. Each one is a gap the LLM
  filled in for you.
- Check any **uncovered** spec sections. They may hold rules the model left out.
- Use `faultline explain <name>` to see any action, invariant or variable next
  to the spec lines it came from:

  ```sh
  faultline explain ShipOrder
  ```

Edit `.faultline/twin.yaml` by hand when the model is wrong. Run
`faultline validate` for a quick check, then run `faultline check` again. Once
`twin.yaml` exists, `check` never calls the LLM. Use `faultline extract --force`
to regenerate the twin from scratch.

The [Twin IR reference](twin-ir.md) explains the file format.

### When it finds a bug

Every failure is either a real design problem or a modeling mistake. Decide
which:

- **Design problem:** the spec allows a bad outcome. Fix the spec (add a lock,
  a version check, an idempotency key), update the twin to match, and rerun.
- **Modeling mistake:** the twin doesn't say what the spec says. Fix the twin.

To dig into a trace:

```sh
faultline replay .faultline/corpus/<id>.trace.json --full   # every step with the full state
```

## 4. Freeze it

When the twin passes enough runs (`freeze.min_runs`, 100,000 by default),
record it as the reference your implementation will be tested against:

```sh
faultline run          # 100,000 runs by default
faultline freeze       # writes .faultline/faultline.lock
faultline status       # confirms the lock is fresh
```

Commit `.faultline/twin.yaml`, `.faultline/faultline.lock`,
`.faultline/corpus/` and the generated package in `internal/faultlinetwin/`.

## Next steps

- [Conformance testing](conformance.md): check that your real implementation
  behaves like the frozen twin.
- [Concepts](concepts.md): how exploration, faults, shrinking and freezing work.
- [Commands](commands.md): every command, flag and exit code.
