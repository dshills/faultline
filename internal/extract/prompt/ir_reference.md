# Twin IR reference

### 6.2 Top-Level Structure

```yaml
version: 1                       # IR schema version; must be 1
name: orderservice               # [a-z][a-z0-9_]*, ≤ 40 chars
description: "Order lifecycle with replicated servers"
sources:
  spec: { path: specs/SPEC.md, sha256: "<hex>" }
  plan: { path: specs/PLAN.md, sha256: "<hex>" }   # omitted if no plan
types: { ... }        # §6.3
constants: { ... }    # §6.4
globals: [ ... ]      # §6.5 shared variables
actors: [ ... ]       # §6.6
channels: [ ... ]     # §6.7
actions: [ ... ]      # §6.8
invariants: [ ... ]   # §6.9
terminal: <expr>      # optional, §8.6
faults: { ... }       # §6.10
observe: [ ... ]      # §12.2, observable projection
assumptions: [ ... ]  # §14.4, informational: [{text, refs}]; not used by codegen
```

Every `actions`, `invariants`, `globals`, actor `state`, and `channels` entry carries an optional `refs` list (§6.11). Validation requires `refs` on every action and invariant (§7.3).

### 6.3 Types

All types are finite.

| Type | Syntax | Notes |
|------|--------|-------|
| Boolean | `bool` | |
| Bounded int | `int[lo..hi]` | Inclusive; `-2^20 ≤ lo ≤ hi ≤ 2^20` and `hi - lo ≤ 1024`. See §6.3.2 for arithmetic. |
| Enum | `enum{a, b, c}` | ≤ 64 members; identifiers `[a-z][a-z0-9_]*`. |
| Instance ref | `ref<actor>` | Refers to an instance of `actor`; also allows the value `none`. |
| Record | `record{field: T, ...}` | ≤ 16 fields. |
| Set | `set<T>` | `T` must be bool, bounded int, enum, or ref. |
| Map | `map<K, V>` | `K` as for sets; absent keys read as `V`'s zero value (§6.3.1). |
| Sequence | `seq<T, N>` | Ordered list, max length `N ≤ 32`. Appending beyond `N` is a model error. |
| Option | `opt<T>` | Value or `none`. |

Named types are declared under `types:` and referenced by name:

```yaml
types:
  Status: enum{pending, paid, shipped, cancelled}
  OrderID: int[0..2]
  Order: "record{status: Status, amount: int[0..3]}"
```

#### 6.3.1 Zero Values

`bool` → `false`; `int[lo..hi]` → `lo` if `lo ≥ 0` else `0` if 0 is in range else `lo`; enum → first member; ref → `none`; record → each field's zero value; set/map/seq → empty; opt → `none`.

#### 6.3.2 Integer Arithmetic

All bounded-int types are mutually compatible in expressions. Intermediate results are computed as Go `int64`; `/` and `%` truncate toward zero as in Go. Range is checked only when a value is **stored**: assigned to a variable, map element, record field, or sequence element; inserted with `add` or `append`; used as a map key in an assignment; bound to a param; or placed in a message or record literal. Storing a value outside the target type's range is a model error (`range`). Thus `x + 1 - 1` never fails, while `x = x + 1` fails when `x == hi`. An `int64` overflow in an intermediate result is a model error (`overflow`); division or modulo by zero is a model error (`div_zero`).

#### 6.3.3 Canonical Orders

Every ordering Faultline relies on is defined here; nothing depends on Go map iteration order.

- **Values:** `false < true`; ints numerically; enum members in declaration order; refs by actor declaration order then index, with `none` first; records lexicographically by field in declaration order; sets, sequences, and maps lexicographically by their canonical element/pair lists; opt with `none` first.
- **Domains** (`for`, `all`, `any`, `choose`, param enumeration): a type name iterates its values in value order; a set iterates elements in value order; map keys in value order; a sequence in index order; `instances(a)` by index.
- **Events** (enabled-set order, exhaustive successor order): first all action events, ordered by action declaration order, then instance, then params (in param declaration order, by value order), then message (channel declaration order, sender, destination, position), then choice vectors (lexicographic by value order); then fault events ordered `crash`, `restart`, `partial`, `global_crash`, `drop`, `duplicate`, `reorder`, each by instance, action, params, message, and cut in the same way.
- **Canonical JSON** (trace IDs, hashes): UTF-8, no insignificant whitespace, object keys sorted by byte order, integers without exponent or leading zeros, values encoded per §15.3.

#### 6.3.4 State-Space Bound


The validator computes an upper bound on the number of distinct states (product of domain sizes). It is reported in `validate` output. It is not an error for it to be large; exhaustive mode simply caps at `--max-states`.

### 6.4 Constants

```yaml
constants:
  MaxOrders: 3
  Replicas: 2
```

Integer or boolean literals only. Constants may appear in type bounds (`int[0..MaxOrders-1]`), actor counts, and expressions. Constant expressions in type bounds allow `+ - *` only.

### 6.5 Globals

Shared state not owned by any instance (e.g., a database, a shared file).

```yaml
globals:
  - name: db_orders
    type: map<OrderID, Order>
    durability: durable          # durable | volatile
    init: {}                     # literal; omitted means zero value
    refs: ["SPEC.md:40-52"]
  - name: payments
    type: set<OrderID>
    durability: durable
    refs: ["SPEC.md:44-49"]
```

Volatile globals are reset only by a **global crash** fault (§6.10), never by an instance crash.

### 6.6 Actors

```yaml
actors:
  - name: server
    count: Replicas              # integer 1..8, or a constant
    state:
      - name: cache
        type: map<OrderID, Status>
        durability: volatile
      - name: wal
        type: seq<OrderID, 8>
        durability: durable
    on_restart: |                # optional effect run when an instance restarts (§6.8.2 syntax)
      for id in wal { cache[id] = db_orders[id].status }
    refs: ["SPEC.md:60-75", "PLAN.md:110-118"]
```

Each instance has its own copy of the actor's `state`. Inside an action of actor `A`, the bare name of a state variable refers to the executing instance's copy; `self` is the executing instance's ref; another instance's copy is read (never written) as `x@inst`.

### 6.7 Channels

Message passing between instances.

```yaml
channels:
  - name: requests
    from: client
    to: server
    message: "record{op: enum{pay, ship}, id: OrderID, reply_to: ref<client>}"
    capacity: 4                  # 1..16 messages per destination instance; see "Capacity" below
    ordering: fifo               # fifo | unordered
    refs: ["SPEC.md:80-88"]
```

A channel holds in-flight messages per destination instance, organized as one queue per (sender, destination) pair. `send(ch, dest, msg)` appends a message to the tail of the (self, dest) queue; a receive action (§6.8.1) consumes one. With `fifo` ordering only the head of each (sender, destination) queue may be received; with `unordered` any message may.

**Capacity.** `capacity` bounds the total number of in-flight messages per destination instance across all senders. A fully bound action event (§8.2) is enabled only if executing its whole effect from the pre-state, counting the effect's own earlier sends, never sends to a destination that is already at capacity. Enabledness is therefore decided by executing the effect (without committing it) once per candidate event; a blocked event is simply absent from the enabled set and has no partial effects. If this speculative execution hits a model error (§8.7) before any capacity-blocked send, the event is treated as enabled; when the explorer picks it, applying it reports that model error attributed to the event. A `fail` statement reached during speculative execution is treated the same way.

**Message identity.** In traces, a message is identified by (channel, sender, destination, position), where position is its 0-based index in the (sender, destination) queue at the moment the event executes.

### 6.8 Actions

```yaml
actions:
  - name: Pay
    actor: server
    params:
      - { name: id, type: OrderID }
    guard: db_orders[id].status == pending
    effect: |
      let o = db_orders[id]
      o.status = paid
      db_orders[id] = o          # durable write 1
      add(payments, id)          # durable write 2 (payments is a durable global)
      return ok
    atomic: false                # default true; see §6.8.3
    returns: enum{ok, rejected}  # optional, used by conformance (§12)
    refs: ["SPEC.md:44-49"]
```

- `actor` names the actor whose instances may perform the action. Every instance is a candidate.
- `params` are chosen by the explorer from their full (finite) type domain.
- `guard` is an expression (§6.8.2) evaluated in the pre-state; the action is enabled only when it is `true`. Omitted means `true`.
- `effect` is a statement block (§6.8.2) applied to produce the post-state.
- `returns` declares the action's result type; the effect sets it with `return <expr>`. If declared, every path through the effect must execute `return` exactly once (checked statically, §7.2).

#### 6.8.1 Receive Actions

```yaml
  - name: HandleRequest
    actor: server
    receive: { channel: requests, as: m }
    guard: m.op == pay
    effect: |
      ...
```

A receive action is enabled once per deliverable message satisfying the guard; `m` binds the message and `sender` binds the sending instance ref. Executing it removes that message from the channel **before** the effect runs, so the freed slot counts for the capacity check of sends in the same effect.

#### 6.8.2 Expression and Statement Language

The language is a **restricted subset of Go syntax**, parsed with `go/parser` and then checked against an allow-list of AST node kinds (§7.1). This allow-list is the security boundary between LLM output and executed code.

**Expressions** (allowed):

- Literals: integers, `true`, `false`, enum members, `none`, `{}` (empty set/map/seq; rewritten to the builtin call `empty()` before parsing, and typed from its context — a `{}` whose type cannot be inferred from the assignment target or comparison operand is a V-TYPE-3 error), record literals `Order{status: paid, amount: 1}`.
- Identifiers: variables in scope, params, constants, `self`, `sender`, the receive binding.
- Operators: `+ - * / %` (ints), `== != < <= > >=`, `&& || !`, `in` (written as builtin `has`). `==` and `!=` accept any two operands of the same type (structural equality). `< <= > >=` accept only ints; enums, refs, and collections are not ordered in expressions (their canonical order, §6.3.3, is internal). The result of integer arithmetic is an unbounded (int64) integer; a `let` local bound to such an expression has that type, and range is checked only when the value is stored (§6.3.2). A `let` local bound to an expression of a declared type keeps that type. `&&` and `||` short-circuit, as in Go: the right operand is evaluated only if the left does not decide the result, so `isnone(x) || some(x) == v` never raises a `none` model error. Quantifiers likewise stop at the first element (in domain order) that decides the result: `all` at the first false body, `any` at the first true one.
- Indexing `m[k]`, field access `r.f`, instance access `x@inst` (written `at(x, inst)` in the Go-syntax encoding; the YAML form `x@inst` is rewritten before parsing).
- Builtins: `len(x)`, `has(setOrMap, key)`, `head(seq)`, `tail(seq)`, `count(actor)`, `isnone(opt)`, `some(opt)`, `instances(actor)`.
- Quantifiers: `all(v in D, expr)`, `any(v in D, expr)` where `D` is a type name, a set/map-keys value, a sequence, or `instances(actor)`. Rewritten before parsing into a call form.

**Statements** (allowed, in effects and `on_restart`):

- `let x = expr` (local, block-scoped) — rewritten to `x := expr`.
- **Value semantics:** every IR value, including records, sets, maps, and sequences, behaves as an immutable value. Assignment and `let` copy; there is no aliasing. Mutating a local obtained from a global, from `x@inst`, or from another local never changes the source. Generated code must preserve this (e.g., by copy-on-write or deep copy).
- Assignment `target = expr` where target is a state variable, global, local, map element, record field, or a combination (`db[id].status = paid`).
- `if cond { ... } else { ... }`.
- `for v in D { ... }` with `D` as in quantifiers — rewritten to a range loop. No other loops. The domain is evaluated once, at loop entry, and iterated as that snapshot in canonical order (§6.3.3); writes in the body to the collection being iterated do not change which values the loop visits.
- `delete(map, key)`, `add(set, v)`, `remove(set, v)`, `x = append(seq, v)`.
- `send(channel, dest, msgExpr)`.
- `choose v in D { ... }` — nondeterministic choice; the explorer picks `v` (§8.2). Disallowed in guards and invariants.
- `return expr` — only when `returns` is declared.
- `fail("message")` — marks a path the spec says must never be taken. Execution of the effect stops immediately; no later statement runs, and the post-state is the state at the point of `fail` (writes before it applied). The run then ends with a violation of kind `fail`, named `<action>.fail` in an action effect or `<actor>.on_restart.fail` in `on_restart`; the message is reported in `detail`.

Anything else — function literals, calls other than the builtins, goroutines, channels (Go's), `defer`, `select`, `goto`, labels, pointers, imports, package selectors, type conversions, string literals outside `fail(...)` — is rejected by the validator.

Writes to another instance's state (`x@inst = ...`) are rejected. Instances communicate only through globals or channels.

#### 6.8.3 Atomicity and Partial Writes

An action with `atomic: true` (the default) applies its whole effect as one indivisible step.

An action with `atomic: false` models an operation whose durable writes can be torn by a crash. A **durable write** is the execution of an assignment, `delete`, `add`, `remove`, or `append` whose target is a durable variable (local durable state or a durable global).

Durable writes are counted **dynamically**: for a fully bound event (instance, params, message, and `choose` values — see §8.1), *n* is the number of durable writes the effect executes, in execution order, on the path determined by the pre-state and those bindings. A write inside a loop counts once per iteration; two writes to the same variable count twice. Because the event's bindings fix the path, *n* is well defined.

A partial-write fault on such an event applies the effect up to and including durable write *k* (1 ≤ *k* < *n*, chosen by the explorer), discards everything after it, and then crashes the executing instance. Volatile writes before the cut are applied and then lost in the crash. Channel sends before the cut are delivered; later sends are not. A partial fault is enabled for an event only if that event is enabled as an action and its *n* ≥ 2.

The validator computes the maximum *n* over all paths (loops counted at their domain size). If that maximum is < 2, warning V-WARN-1 is emitted because no partial write is possible.

### 6.9 Invariants

```yaml
invariants:
  - name: NoShipWithoutPayment
    expr: all(id in OrderID, db_orders[id].status != shipped || has(payments, id))
    refs: ["SPEC.md:101"]
  - name: AtMostOnePrimary
    expr: len(primaries) <= 1
    refs: ["SPEC.md:130-133"]
```

Invariants are checked in the initial state and after every event, including fault events. An invariant may read any state, including every instance's state via `x@inst` and quantifiers over `instances(actor)`. Invariant names are unique, `[A-Z][A-Za-z0-9]*`.

### 6.10 Faults

```yaml
faults:
  crash_restart:
    actors: [server]             # which actors may crash; [] disables crash and partial_write
    max_per_run: 3               # budget shared by crash and partial events
  partial_write:
    enabled: true                # applies only to atomic:false actions of actors listed above
  global_crash:
    enabled: false               # crash every instance and reset volatile globals
    max_per_run: 1               # separate budget
  messages:
    drop: true
    duplicate: true
    reorder: false               # meaningful only for fifo channels
    channels: [requests]         # which channels; omitted = all
    max_per_run: 4               # shared by drop, duplicate, reorder
    refs: ["SPEC.md:80-88"]      # each fault group (crash_restart, partial_write, global_crash, messages) may carry refs
```

| Fault | Effect |
|-------|--------|
| `crash(inst)` | Enabled only for an up instance of a listed actor. Instance stops: volatile state reset to its initial value, instance marked down. Down instances perform no actions and messages to them are retained. |
| `restart(inst)` | Instance marked up, then `on_restart` runs as one atomic step. Only enabled for down instances. |
| `partial(action, inst, params, k)` | §6.8.3. Leaves the instance down. |
| `global_crash` | Every instance crashes and volatile globals reset. |
| `drop(ch, msg)` | Removes one in-flight message. |
| `duplicate(ch, msg)` | Appends a copy of one in-flight message to the tail of the same (sender, destination) queue. Enabled only if the destination is below capacity. |
| `reorder(ch, msg)` | For fifo channels, moves one message that is not already at the head to the front of its (sender, destination) queue. Never enabled for the head message or for unordered channels. |

**Budgets.** Each `crash` and each `partial` event consumes one unit of `crash_restart.max_per_run` (shared across all instances in the run). Each `global_crash` event consumes one unit of `global_crash.max_per_run` and does not consume crash budget. `restart` events have no budget: a down instance — however it went down — can be restarted even after budgets are exhausted. Like an action event, a `restart` event is enabled only if executing its `on_restart` effect would not send to a destination at capacity (§6.7); otherwise it becomes enabled again once capacity frees. Message faults (`drop`, `duplicate`, `reorder`) each have a per-run budget `messages.max_per_run` (default 4) shared across the three kinds.

The extractor sets defaults from the spec text: guarantees the spec states (e.g., "messages are delivered exactly once", "the store is transactional") disable the corresponding fault, and the IR records the spec reference in the `refs` list of that fault group (`crash_restart`, `partial_write`, `global_crash`, or `messages`). One group's `refs` justify every kind disabled within that group; V-WARN-7 fires for a group that disables at least one kind and has empty `refs`. Without such a statement, faults default to enabled. Users override in `twin.yaml` or with `--faults`.

### 6.11 Source References

A reference has the form `<FILE>:<line>` or `<FILE>:<start>-<end>`, where `<FILE>` is `SPEC.md` or `PLAN.md` (matching the basename of the configured spec or plan path). Lines are 1-based and inclusive. The validator checks that each reference is within the file's line count (§7.3).

---

