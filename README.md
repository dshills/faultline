# Faultline

**Find the distributed-systems bugs in your design before you write the code.**

Faultline reads your spec (`SPEC.md`, and optionally `PLAN.md`) and builds a
small executable model of it, called the **twin**. It then puts that model
through thousands of interleavings, crashes, partial writes, and lost or
duplicated messages, looking for the moment one of your guarantees breaks.

When something breaks, you get a short, readable story of how it happened,
with every step pointing back to the spec line it came from:

```text
FAIL  invariant NoLostUpdate violated after 4 events

  #  event                                         changed state
  0  (init)
  1  server#0  ReadCounter()                       server#0.phase: idle → holding
  2  server#1  ReadCounter()                       server#1.phase: idle → holding
  3  server#0  WriteCounter()                      completed: 0 → 1
                                                   counter: 0 → 1
                                                   server#0.phase: holding → done
  4  server#1  WriteCounter()                      completed: 1 → 2
                                                   server#1.phase: holding → done
     ✗ NoLostUpdate
         NoLostUpdate is false

  Invariant  NoLostUpdate   SPEC.md:23-24
  Actions    ReadCounter SPEC.md:10-11 · WriteCounter SPEC.md:12-13 SPEC.md:26
  Minimal    yes
  Replay     faultline replay .faultline/corpus/9a91cf791566.trace.json
```

Both servers read `0` and both write `1`. Two increments completed, but the
counter moved only once.

Once your design passes, **freeze** the twin. It becomes an oracle you can run
your real implementation against, step by step.

- 🧩 **Works from your spec.** An LLM drafts the model, and you review and edit
  it as plain YAML.
- 💥 **Breaks things on purpose.** Crashes, restarts, torn writes, and dropped,
  duplicated and reordered messages are all on by default.
- 🔎 **Short counterexamples.** Failures are shrunk to the minimal trace,
  usually 3–10 steps.
- 🔁 **Reproducible and offline.** After the one-time extraction there is no
  network, and every result can be replayed from its seed.
- ✅ **Tests your real code later.** The frozen twin checks your implementation
  through a small adapter, written in Go or in any language.

## Quick start

### 1. Install

You need **Go 1.23+** whichever way you install. Faultline uses it to build
each model locally.

**Option A: download a release binary** (macOS and Linux, amd64 and arm64):

```sh
OS=$(uname -s | tr '[:upper:]' '[:lower:]')
ARCH=$(uname -m); case "$ARCH" in x86_64) ARCH=amd64 ;; aarch64) ARCH=arm64 ;; esac
BIN="faultline-$OS-$ARCH"

curl -fsSLO "https://github.com/dshills/faultline/releases/latest/download/$BIN"
curl -fsSLO "https://github.com/dshills/faultline/releases/latest/download/SHA256SUMS"
grep " $BIN\$" SHA256SUMS | shasum -a 256 -c -    # should print: faultline-…: OK

chmod +x "$BIN"
sudo mv "$BIN" /usr/local/bin/faultline           # or any directory on your PATH
faultline version
```

You can also download a binary for your platform directly from the
[latest release](https://github.com/dshills/faultline/releases/latest):

| Platform | Binary |
|----------|--------|
| macOS (Apple silicon) | [`faultline-darwin-arm64`](https://github.com/dshills/faultline/releases/latest/download/faultline-darwin-arm64) |
| macOS (Intel) | [`faultline-darwin-amd64`](https://github.com/dshills/faultline/releases/latest/download/faultline-darwin-amd64) |
| Linux (x86-64) | [`faultline-linux-amd64`](https://github.com/dshills/faultline/releases/latest/download/faultline-linux-amd64) |
| Linux (ARM64) | [`faultline-linux-arm64`](https://github.com/dshills/faultline/releases/latest/download/faultline-linux-arm64) |

On macOS, a binary downloaded through a browser is quarantined by Gatekeeper.
Clear the flag with `xattr -d com.apple.quarantine faultline`. The `curl`
commands above don't set it.

**Option B: install with Go:**

```sh
go install github.com/dshills/faultline/cmd/faultline@latest
```

### 2. See it find a bug (no API key needed)

The repository ships example models. This one is a counter service with a
classic lost-update race:

```sh
git clone https://github.com/dshills/faultline
mkdir -p demo/specs demo/.faultline && cd demo
cp ../faultline/testdata/models/lost_update/SPEC.md specs/SPEC.md
faultline init
cp ../faultline/testdata/models/lost_update/buggy.twin.yaml .faultline/twin.yaml
faultline check
```

You'll see the four-step failure above in about a second. Your seed and
trace ID will differ. Now try the fixed design, which uses a
conditional write:

```sh
cp ../faultline/testdata/models/lost_update/fixed.twin.yaml .faultline/twin.yaml
faultline check
```

```text
PASS  100000 runs, 451482 states checked, no violations
      seed 13525539203489809927   mode swarm   twin lost_update (ir 9aa1fc60)

  Corpus     1 pass
```

`Corpus 1 pass` means the earlier bug was replayed against the fix as a
regression test.

### 3. Run it on your own spec

```sh
cd myservice                       # with your spec at specs/SPEC.md
faultline init
export ANTHROPIC_API_KEY=...       # or OPENAI_API_KEY, GEMINI_API_KEY, OPENROUTER_API_KEY
faultline check --provider anthropic --model claude-sonnet-5-5
```

The first `check` asks the LLM to draft `.faultline/twin.yaml`, then explores
it. Read the assumptions it prints, adjust the twin if needed, and run
`faultline check` again. From then on, everything runs offline.

When it passes, freeze it:

```sh
faultline run && faultline freeze
```

👉 **New here? Follow [Getting started](docs/getting-started.md).** It walks
through each step and explains how to read a counterexample.

## Documentation

| Guide | What's inside |
|-------|---------------|
| [Getting started](docs/getting-started.md) | Install, the demo, your first spec, reviewing the twin, freezing |
| [Concepts](docs/concepts.md) | Twins, faults, exploration modes, shrinking, the corpus, freezing |
| [Commands](docs/commands.md) | Every command and flag, and the exit codes |
| [Configuration](docs/configuration.md) | `config.yaml`, LLM providers and models, project layout |
| [Twin IR reference](docs/twin-ir.md) | The `twin.yaml` format and its expression language |
| [Conformance testing](docs/conformance.md) | Testing your implementation with a Go or subprocess adapter |
| [Security and determinism](docs/security.md) | What runs offline, how LLM output is contained, your data |
| [Development](docs/development.md) | Building, testing and contributing |
| [Performance](docs/perf.md) | Targets and measurements |

The full specification is [`specs/SPEC.md`](specs/SPEC.md). Where the docs and
the spec disagree, the spec wins.

## How it works

```
SPEC.md ─► extract (LLM) ─► twin.yaml ─► compile ─► explore with faults ─► shrink ─► fix & repeat
                                                                   │
                                                        passes ─► freeze ─► conform (your code)
```

1. **Extract:** an LLM turns your spec into a twin. The output is validated
   against a strict schema and a safe expression language, never executed as
   is.
2. **Explore:** the twin is compiled to Go and run under randomized and
   exhaustive schedules with injected failures. Your invariants are checked
   after every step.
3. **Shrink:** any failure is minimized and saved to `.faultline/corpus/`,
   where it is replayed on every future run.
4. **Freeze and conform:** a passing twin is locked, then used to test your
   implementation event by event.


## License

Faultline is released under the [MIT License](LICENSE).
