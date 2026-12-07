# Twin IR reference

`.faultline/twin.yaml` is the source of truth for everything Faultline does
after extraction. Expect to read it, edit it, and commit it.

This page is a practical summary. The normative definition is
[SPEC §6](../specs/SPEC.md#6-twin-ir), and the validation rules are in §7.

## A complete small example

This is the `lost_update` example from [Getting started](getting-started.md),
slightly abridged (the real file in
[`testdata/models/lost_update`](../testdata/models/lost_update) adds `sources`
and a `faults` block):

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

## Top-level keys

| Key | Contents |
|-----|----------|
| `version` | Always `1`. |
| `name` | Matches `[a-z][a-z0-9_]*`, at most 40 characters. |
| `description` | Free text. |
| `sources` | Paths and sha256 hashes of the spec and plan, used to detect drift. |
| `types` | Named finite types (see below). |
| `constants` | Integer or boolean literals, usable in bounds, counts and expressions. |
| `globals` | Shared state, each with a `type`, a `durability` and an optional `init`. |
| `actors` | Each actor has a `count` (1–8 instances), its own `state`, and an optional `on_restart` effect. |
| `channels` | Typed message queues between actors, with a `capacity` (1–16) and `fifo` or `unordered` ordering. |
| `actions` | Atomic steps (see below). |
| `invariants` | Named rules (starting with a capital letter) checked in the initial state and after every event. |
| `terminal` | Optional. When true, a state with no enabled events is a legitimate end, not a deadlock. |
| `faults` | Which failures can happen, and how often (see below). |
| `observe` | The state compared during conformance testing: global names, or `actor.var`. |
| `assumptions` | `{text, refs}` notes recorded by extraction. They are informational only. |

YAML is restricted to plain data: no anchors, tags or duplicate keys. JSON
with the same structure is accepted too.

## Types

| Type | Example |
|------|---------|
| Boolean | `bool` |
| Bounded integer | `int[0..3]`, `int[0..MaxRetries]` |
| Enum | `enum{pending, paid, shipped}` |
| Instance reference | `ref<server>` |
| Record | `record{status: Status, captured: bool}` |
| Set | `set<Id>` |
| Map | `map<Id, Count>` |
| Bounded sequence | `seq<Msg, 4>` |
| Optional | `opt<ref<server>>` |

Every value has a zero value (`false`, the lower bound, the first enum member,
`none`, an empty collection), and state starts there unless `init` says
otherwise.

## Durability

Mark state `durable` only when the spec says it is persisted (a database, a
disk, a log). Everything else is `volatile` and is reset when its instance
crashes. Getting this right is what makes crash bugs show up.

## Actions

```yaml
- name: HandleConfirmation
  actor: service
  receive: { channel: confirmations, as: msg }   # optional: consume a message
  guard: order.status == pending                 # when the action is enabled (omitted = true)
  effect: |                                      # what it does, atomically
    order.status = paid
    order.captured = true
  refs: ["SPEC.md:11-14"]

- name: Pay
  actor: server
  params:                                        # optional: one event per value in the domain
    - { name: id, type: OrderID }
  guard: db_orders[id].status == pending
  effect: |
    let o = db_orders[id]
    o.status = paid
    db_orders[id] = o          # durable write 1
    add(payments, id)          # durable write 2
    return ok
  atomic: false                                  # allows a crash between the two writes
  returns: enum{ok, rejected}                    # optional; compared during conformance
  refs: ["SPEC.md:44-49"]
```

An action whose effect writes to two separate stores should usually be two
actions, with the intermediate value kept in actor state. That split is what
lets Faultline crash or interleave between the two writes.

## Expressions and statements

Guards, effects and invariants use a small, safe subset of Go syntax. Each one
is parsed and checked against an allow-list before any code is generated,
which is the security boundary between LLM output and executed code.

- **Values and operators:** literals, `+ - * / %`, comparisons, `&&`, `||` and
  `!`. `&&` and `||` short-circuit.
- **Access:** indexing (`m[k]`, `s[i]`), field access (`r.f`), and another
  instance's state with `x@inst`.
- **Builtins:** `len`, `has`, `head`, `tail`, `count`, `isnone`, `some` and
  `instances`.
- **Quantifiers:** `all(x in D, expr)` and `any(x in D, expr)`. They stop at
  the first element that decides the result.
- **Statements:** `let`, assignment, `if`/`else`, `for v in D`, `delete`,
  `add`, `remove`, `append`, `send`, `choose`, `return` and `fail`.

Arithmetic outside a type's range, and similar runtime errors, are reported
as `ModelError.<kind>` with a counterexample, because they mean the spec
allows a state the model can't represent.

## Faults

```yaml
faults:
  crash_restart:
    actors: [warehouse]          # which actors may crash; [] disables crash and partial_write
    max_per_run: 3               # shared budget for crash and partial events
  partial_write:
    enabled: true                # applies to atomic: false actions of the actors above
  global_crash:
    enabled: false               # every instance at once; volatile globals reset
    max_per_run: 1
  messages:
    drop: true
    duplicate: true
    reorder: false               # meaningful only for fifo channels
    channels: [confirmations]    # omit for all channels
    max_per_run: 2
    refs: ["SPEC.md:36"]         # why any kind in this group is disabled
```

When you disable a fault kind, add `refs` to the spec sentence that justifies
it. Otherwise `validate` prints warning `V-WARN-7`.

## References

Every action, invariant, global, actor and channel carries `refs` such as
`"SPEC.md:44-49"` or `"PLAN.md:12"`. The validator checks that each one is
within the file, and reports use them to point you to the sentence behind
every step.

## Useful commands while editing

```sh
faultline validate            # fast static check
faultline explain <name>      # an element with its source lines
faultline run --mode exhaustive --depth 12   # prove a small model has no bug within 12 steps
```
