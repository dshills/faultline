# Concepts

Faultline is built around one idea: before you write a distributed system,
write down **what it must never do**, then let a machine try every nasty
interleaving and failure until one of those rules breaks.

## The pipeline

```
 SPEC.md ─┐
          ├─► extract ─► twin.yaml ─► compile ─► explore ─► counterexample ─► fix ─┐
 PLAN.md ─┘    (LLM)    (you review)                ▲                              │
                                                    └──────────────────────────────┘
                                                    passes ─► freeze ─► conform (your code)
```

| Stage | What happens | Network |
|-------|--------------|---------|
| **Extract** | An LLM reads your spec (and plan) and writes the twin. Output is validated and repaired, never executed directly. | Yes, the only stage that uses it |
| **Compile** | The twin is checked, turned into Go, and built into a local harness program. | No |
| **Explore** | The harness runs thousands of randomized or exhaustive executions with injected faults, checking invariants after every step. | No |
| **Shrink** | A failing execution is cut down to the shortest trace that still fails. | No |
| **Freeze** | A passing twin is locked as the reference. | No |
| **Conform** | Your implementation is driven through the same events as the twin, and every step must match. | No |

## The twin

The twin is a small, finite model of your system. It holds:

- **State:** shared globals, plus per-instance state for each actor (each
  `server`, `client` or `worker`). Every value is marked `durable` (it
  survives a crash) or `volatile` (it is lost).
- **Actions:** atomic steps that an instance can take when a guard holds, such
  as "read the counter" or "handle a payment message".
- **Channels:** typed message queues between actors.
- **Invariants:** rules that must hold in every reachable state, each tied to
  the spec sentence that states it.
- **Faults:** which failures the environment can produce.

The twin is deliberately small: two or three instances per actor and a few
values per domain. Most concurrency bugs need only a handful of participants,
and small models can be explored deeply.

It lives in `.faultline/twin.yaml`. It is meant to be read, edited by hand and
committed. See the [Twin IR reference](twin-ir.md).

## Events and faults

At every step the explorer looks at which events are enabled and picks one.
An event is one of:

| Event | Meaning |
|-------|---------|
| action | An instance takes one atomic step. |
| `crash` / `restart` | An instance goes down and loses its volatile state, then comes back and runs its `on_restart` logic. |
| `partial` | A non-atomic action is cut off partway through, leaving only its first writes. |
| `global_crash` | Every instance crashes at once, and volatile globals are reset. |
| `drop` / `duplicate` / `reorder` | A message is lost, delivered twice, or overtaken. |

Every fault kind is **on by default**. Extraction turns one off only when the
spec says the environment cannot produce it ("the network never drops
messages"). A guarantee the system itself provides, such as "each request is
processed exactly once", stays an invariant to be tested, not a fault to
switch off.

## Exploration modes

| Mode | How it explores | Use it when |
|------|-----------------|-------------|
| `swarm` (default) | Random runs, each with a random subset of action and fault kinds switched off. This reaches deep, unusual states far more often than plain random runs. | Almost always |
| `random` | Random runs choosing uniformly among enabled events. | Comparing against swarm |
| `exhaustive` | Breadth-first search over every reachable state up to `--depth`. Counterexamples are the shortest possible. | Small models, or proving there is no bug within a depth |

Choose a mode with `--mode`. Runs are reproducible: the master seed is always
printed, and `--seed` repeats a result exactly, whatever the number of workers.

## Deadlock and `terminal`

If no event is enabled, the run has stopped. That counts as success only when
the twin's `terminal` expression is true, for example "every order is shipped
or cancelled". Otherwise Faultline reports a `Deadlock` violation, because the
system has got stuck somewhere it shouldn't.

## Counterexamples and shrinking

When an invariant breaks, the failing trace is shrunk. Shrinking deletes
events (in blocks too), simplifies faults and values, and renames instances,
until no smaller trace still fails. The result is usually 3–10 steps. Each
step shows only the state that changed, and the report points to the spec
lines for the invariant and every action involved.

## The corpus

Every counterexample is saved as `.faultline/corpus/<id>.trace.json`. Each
`faultline run` replays the whole corpus before exploring, so a fixed bug
stays fixed. If you later rename an action, traces that no longer fit are
reported as `obsolete` and skipped, not treated as failures.

Replay any trace with `faultline replay <file>`. Shrink it again after editing
the twin with `faultline shrink <file>`.

## Freezing

`faultline freeze` records the twin and the hashes of the twin, the generated
code and your documents in `.faultline/faultline.lock`. It refuses unless the
last run of this exact twin passed with enough runs (`freeze.min_runs`).

`faultline status` tells you whether the lock is still **fresh**:

| State | Meaning |
|-------|---------|
| `fresh` | Nothing has changed since `freeze`. |
| `not_frozen` | There is no lock yet. |
| `stale: twin changed` | `twin.yaml` changed. Run and freeze again. |
| `stale: generated code edited` | Someone edited `twin_gen.go` by hand. Run `faultline compile` to regenerate it. |
| `stale: documents changed` | Only the spec or plan changed. `conform` warns but still runs, unless you pass `--strict`. |

## Conformance

The frozen twin acts as an **oracle** for your real implementation.
`faultline conform` generates traces from the twin, sends each event to your
code through a small adapter, and compares the results step by step. The
first mismatch is shrunk and saved like any other counterexample. See
[Conformance testing](conformance.md).

## Where it fits in a workflow

Faultline is designed to run between writing a spec and writing code, and
again once code exists:

```
SPEC.md ─► review ─► faultline check ─► PLAN.md ─► review ─► faultline check (with plan) ─► freeze
                                                                                             │
implement ─► code review ─► faultline conform ◄──────────────────────────────────────────────┘
```

`PLAN.md` is optional. When it's present, extraction uses it to refine the
model, for example to add the write-ahead log or retry loop the plan
describes.
