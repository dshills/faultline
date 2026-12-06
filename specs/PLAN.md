# Faultline — Implementation Plan

**Spec:** `specs/SPEC.md` (Draft v1, 2026-12-06)
**Module:** `github.com/dshills/faultline`
**Go:** `go.mod` declares `go 1.23`; development and CI use the current stable toolchain (1.27.x) plus a 1.23 job to prove the floor.
**Date:** 2026-12-06

---

## 0. How to Read This Plan

- Phases are ordered by dependency. Each phase ends in a state where `go build ./...`, `go test ./...`, and `golangci-lint run ./...` pass, and the phase's acceptance criteria are checked by automated tests unless marked *(manual)*.
- "§x.y" refers to `specs/SPEC.md`.
- Every phase lists: goals, files, key decisions, tasks, acceptance criteria, risks.
- Advisory phase review (from the developer's workflow in `~/.claude/CLAUDE.md`, not from the spec): after each phase, run `prism review`, `realitycheck check`, and `verifier analyze` if they are installed, and address their findings. These tools are not prerequisites: a phase is complete when its acceptance criteria pass. This repo keeps no generated docs, so `clarion pack` is skipped.
- Runtime packages — the whole `twinrt/...` subtree (including `twinrt/internal/...`) and `conformance` — may import only the Go standard library and other runtime packages (§3.1, §10.1). They must never import external modules or the CLI's `internal/...` packages. Enforced by `internal/archtest` (Phase 1).

### 0.1 Phase Overview

| # | Phase | Depends on | Main spec sections |
|---|-------|-----------|--------------------|
| 1 | Repository scaffolding, CLI skeleton, config, exit codes | — | §4, §5.1–5.4, §13 |
| 2 | `twinrt` core: values, types, ordering, encoding, hashing | 1 | §6.3, §6.3.1–6.3.3, §8.1, §12.1, §15.3 |
| 3 | Twin IR: data model, YAML/JSON parsing, hashing | 1, 2 | §6.1–6.11 |
| 4 | Expression language and validator | 3 | §6.8.2, §7 |
| 5 | Code generation | 2, 4 | §6.7, §6.8, §6.10, §8.2, §8.7, §10.1 |
| 6 | Explorer: random, swarm, exhaustive; faults; coverage | 2, 5 | §8 |
| 7 | Shrinker, trace files, corpus, replay | 6 | §9, §11.2, §15.3 |
| 8 | Harness build, `compile`/`run`, reports | 5, 6, 7 | §10.2, §5.3, §15.1–15.2 |
| 9 | Reference models, determinism and performance acceptance | 8 | §8.9, §16.1–16.2 |
| 10 | LLM providers and extraction; `extract`/`check` | 3, 4, 8 | §14, §3.2, §17 |
| 11 | Freeze, status, explain | 8 | §11, §5.1 |
| 12 | Conformance: Go adapter, subprocess protocol, `conform` | 7, 11 | §12 |
| 13 | End-to-end, cross-platform, release hardening | all | §16.3–16.4, §17 |

Phases 10 and 11 are independent of each other and may be done in either order after Phase 8.

### 0.2 Cross-Cutting Decisions

| ID | Decision | Rationale |
|----|----------|-----------|
| D1 | Single Go module `github.com/dshills/faultline`. `twinrt` is a package of it, versioned by a constant `twinrt.Version` (semver, starts `1.0.0`). | Spec §10.1 requires a versioned, dependency-free runtime; one module keeps development simple. |
| D2 | YAML library: `go.yaml.in/yaml/v3` (maintained fork of `gopkg.in/yaml.v3`), used only to produce a `yaml.Node` tree. Faultline then applies its own scalar resolution, matching the YAML 1.2 JSON schema, before typed decoding (Phase 3): plain scalars resolve to integers only if they match `-?(0\|[1-9][0-9]*)` (so `0777`, `0o17`, `0x1F`, `1_000` are rejected as integers), to booleans only for `true`/`false`, to null only for `null`, and to strings otherwise (so `on`, `yes`, `no`, `off` are strings). Explicit tags other than `!!str !!int !!bool !!null !!map !!seq` are rejected; duplicate mapping keys are rejected; anchors/aliases are rejected. JSON input is decoded through the same node-level resolver so YAML and JSON forms of one IR load identically. | Library defaults include YAML 1.1 compatibility behaviors; owning resolution makes §6.1's YAML 1.2 requirement testable. |
| D3 | xxh3-128 implemented inside `twinrt/internal/xxh3` (stdlib only), verified against test vectors checked into `twinrt/internal/xxh3/testdata/vectors.json` (generated once from the reference C implementation, script in `scripts/gen-xxh3-vectors/` with its own `go.mod` so its dependency never enters the main module). | `twinrt` must have no non-stdlib imports (§3.1). |
| D4 | `twinrt` source is embedded for offline harness builds via `twinrt/source.go` in package `twinrt`: `//go:embed *.go explore/*.go shrink/*.go conform/*.go internal` (`conform/doc.go` exists from Phase 1; the `SourceFS` completeness test in Phase 2 covers all four directories) exposed as `twinrt.SourceFS`. Test files are excluded by a filter when writing the copy. | `//go:embed` cannot reach parent directories, so the embed must live in `twinrt` itself (§10.2). |
| D5 | Errors carry an exit-code category: `internal/exitcode` defines `type Error struct{ Code int; Err error }`. Commands never return early on a categorized condition that is not fatal to the remaining work; they collect every condition with `errors.Join`, and `exitcode.FromError` is the **sole** place that turns the joined error into an exit code (lowest non-zero, §5.4). | One selector; matches the precedence rule and lets e.g. a violation (1) and a corpus write failure (8) both be reported. |
| D5a | Error wrapping: every package boundary and external operation (file I/O, `go` invocations, HTTP, subprocess) wraps with context via `fmt.Errorf("<operation> <subject>: %w", err)`; `exitcode.Error` implements `Unwrap`. Sentinel/typed errors (`twinrt.ErrAborted`, `*twinrt.ModelError`, `fs.ErrPermission`) stay reachable with `errors.Is`/`errors.As` through context wrappers, categorized errors, and nested joins — tested in `internal/exitcode/exitcode_test.go`. | Readable messages without losing programmatic checks. |
| D11 | Diagnostics logging: `log/slog` with a text handler on stderr, injected via `internal/logging.New(w io.Writer, level)` (level from `--verbose`/`--quiet`). Standard fields: `cmd`, `op`, plus `seed` and `run` for exploration, `provider` and `attempt` for LLM calls/repairs, `path` for file operations. A redacting `slog.Handler` wrapper (`internal/redact`) scrubs API keys before any record is written. Logs go only to stderr, never into reports, traces, locks, or other deterministic artifacts, and carry no session IDs or timestamps when `--format json` is used for stdout. | Correlatable diagnostics without polluting deterministic outputs. |
| D6 | All randomness goes through the public facade `twinrt.Rand` (`twinrt/rand.go`: `NewRand(seed uint64)`, `ForRun(master uint64, i int) *Rand`, `Uint64`, `Intn`, `Float64`, `Pick(n int) int`), backed by the generator in `twinrt/internal/rng` (splitmix64 seeding + PCG-style generator implemented locally). `twinrt/explore`, `twinrt/shrink`, and `conformance` all use the facade; only `twinrt` itself imports `internal/rng`. Never `math/rand` global state. | Determinism across Go versions (§3.2, §8.5); `math/rand/v2` algorithms are stable, but owning the generator removes any doubt. |
| D7 | JSON output uses `encoding/json` with explicit struct field order; canonical JSON (§6.3.3) is produced by `twinrt.CanonicalJSON`. | Byte-identical reports. |
| D8 | LLM clients are hand-written thin HTTP clients in `internal/llm/<provider>` on `net/http`; no vendor SDKs. | Keeps the dependency set small; only one call shape (single prompt → structured JSON) is needed. |
| D9 | CLI framework: `github.com/spf13/cobra`. | Consistent with the sibling tools; subcommands + global flags. |
| D10 | The generated twin carries no reflection; every operation is straight-line generated code calling small `twinrt` helpers. | Meets P1/P4 throughput (§8.9). |

---

## Phase 1 — Repository Scaffolding, CLI Skeleton, Config, Exit Codes

### Goals
A buildable `faultline` binary with every command from §5.1 registered (unimplemented ones return exit 6 with "not implemented in this build" until their phase lands), global flags (§5.2), config loading and precedence (§13), `init` and `version` fully working, and the exit-code mechanism (§5.4).

### Files
- `go.mod`, `go.sum`, `.gitignore`, `.golangci.yml`, `Makefile` (`build`, `test`, `lint`, `bench`, `e2e`)
- `.github/workflows/ci.yml` — matrix: {ubuntu, macos} × {stable Go, 1.23}; runs build, test, lint.
- `cmd/faultline/main.go`
- `internal/cli/root.go`, `internal/cli/{init,version,extract,validate,compile,run,check,replay,shrink,freeze,status,conform,explain}.go`
- `internal/exitcode/exitcode.go`, `exitcode_test.go`
- `internal/config/config.go`, `config_test.go`, `testdata/`
- `internal/version/version.go` (set via `-ldflags`; defaults `dev`)
- `internal/archtest/imports_test.go`
- `conformance/doc.go` (package placeholder so the arch test covers it from Phase 1; implemented in Phase 12)
- `twinrt/explore/doc.go`, `twinrt/shrink/doc.go`, `twinrt/conform/doc.go` (placeholders created here, before the Phase 2 embed directive references them; implemented in Phases 6, 7, and 12)
- `internal/project/paths.go` — resolves `--dir`, `.faultline/` paths, spec/plan defaults.

### Key Decisions
- Config file schema exactly as §13; unknown keys are an error (exit 2).
- Precedence: flags > env (`FAULTLINE_LLM_PROVIDER`, `FAULTLINE_LLM_MODEL`, `FAULTLINE_SEED`) > `config.yaml` > defaults. Implemented by building a defaults struct, overlaying file, env, then flags whose `Changed()` is true.
- `--plan` default: `specs/PLAN.md` if it exists; `--plan=""` disables (§5.2). Distinguish "flag set to empty" from "unset" via `cmd.Flags().Changed("plan")`.
- `NO_COLOR` honored (§5.2).
- Usage errors are detected in `PersistentPreRunE` before any work, satisfying the "2 never coexists" rule (§5.4).

### Tasks
1. Initialize module, cobra root with global flags `--dir --spec --plan --format --out --quiet --no-color`.
2. `exitcode`: codes 0–8 as constants (§5.4, incl. 8 = I/O error); `Wrap(code, err)`; `FromError(err) int` walks the full `errors.Join` tree and picks the lowest non-zero code; uncategorized errors map to 6.
7. `internal/fsutil.WriteFileAtomic` (temp file + rename) used for every persisted file; failures are wrapped with code 8, cache writes are downgraded to warnings.
3. `config.Load(dir)`; `config.Resolve(flags, env)` returns an immutable `Settings`.
4. `faultline init`: creates `.faultline/config.yaml` (defaults from §13 with `llm.model: ""`) and `.faultline/.gitignore` (`build/`, `cache/`); refuses to overwrite an existing config unless `--force` (exit 2).
5. `faultline version`: prints `faultline <version> (<commit>) twinrt <twinrt.Version>` — `twinrt.Version` is a constant added in this phase in `twinrt/version.go`.
6. Arch test: walks `go list -deps -json` for `twinrt/...` and `conformance`. Allowed: stdlib, `github.com/dshills/faultline/twinrt/...` (incl. `twinrt/internal/...`), `github.com/dshills/faultline/conformance`. Forbidden: any other module, and `github.com/dshills/faultline/internal/...`. Fixture packages under `internal/archtest/testdata/` (one allowed, one importing an external module, one importing CLI `internal/`) prove the checker accepts and rejects correctly.

### Acceptance Criteria
- `faultline --help` lists exactly the 13 commands of §5.1.
- `faultline init` in an empty temp dir creates both files; second run exits 2; `--force` overwrites.
- Table test: every precedence combination for `llm.provider`, `llm.model`, and seed resolves as §13 states.
- Unknown config key → exit 2 with the key name in the message.
- `exitcode.FromError(errors.Join(Wrap(4,..), Wrap(1,..)))` == 1; `errors.Join(Wrap(1,..), Wrap(8,..))` == 1 with both messages printed; a nested join is fully walked.
- A write into a read-only directory yields exit 8 with path and OS error.
- CI workflow runs green on both OSes and both Go versions.

### Risks
- Cobra flag "changed" semantics for `--plan=""` — covered by a dedicated test.

---

## Phase 2 — `twinrt` Core

### Goals
The runtime types and algorithms every later phase depends on: `Value`, `TypeRef`, canonical ordering, canonical binary encoding, canonical JSON, xxh3-128, the `Model` interface and all public types of §12.1, the RNG, and `ModelError`.

### Files
- `twinrt/version.go` (from Phase 1), `twinrt/types.go` (`TypeRef`, `FieldRef`, `ActionSchema`, `Schema`)
- `twinrt/value.go` — `Value` (tagged union: kind + int64 + small slice of children; zero-allocation for scalars), constructors, accessors, `Compare`, `Equal`
- `twinrt/order.go` — canonical value order (§6.3.3), domain enumeration for a `TypeRef`
- `twinrt/encode.go` — canonical binary encoding of values and states; `Hash128`
- `twinrt/json.go` — `MarshalJSON`, `ParseValue(TypeRef, []byte)` per §15.3 (including `opt` as `{"some": …}`), `CanonicalJSON`
- `twinrt/event.go` — `Event`, `EventType`, `MessageRef`, `InstanceRef`, event canonical ordering (§6.3.3)
- `twinrt/model.go` — `Model`, `State`, `Mask`, `Outcome`, `Violation`, `ModelError`, `Observation`
- `twinrt/internal/xxh3/xxh3.go`, `xxh3_test.go`, `testdata/vectors.json`
- `twinrt/internal/rng/rng.go`, `rng_test.go`
- `twinrt/rand.go`, `rand_test.go` — public `Rand` facade (D6); `twinrt/testdata/rand-vectors.json` holds the first 64 outputs of `ForRun(m, i)` for 4 (m, i) pairs; the same vectors are asserted by tests in `twinrt/explore` and `conformance` (Phase 12) so both consumers provably draw identical sequences
- `twinrt/abort.go` — `AbortFlag` (wraps `sync/atomic.Bool`), `Abortable`, `ErrAborted` (§12.1)
- `twinrt/source.go` (embed, D4)
- `scripts/gen-xxh3-vectors/` (separate module)

### Key Decisions
- `Value` representation: `struct{ t *TypeRef; i int64; s []Value }`. Every value carries a pointer to its immutable, model-owned `TypeRef`, so `MarshalJSON` can render enum member names and `actor#i` refs without global state; two models with identical numeric indexes but different declarations serialize independently. Enums and refs are stored as small ints (member index; instance index with `-1` for `none`). Records, sets (sorted), maps (sorted pairs), sequences are child slices. Values are immutable after construction; mutation helpers return new values (copy-on-write) — this is how value semantics (§6.8.2) are guaranteed.
- State encoding is a byte string produced by the generated code calling `twinrt.Encoder` methods in field order; `twinrt` defines the encoding of each value kind (length-prefixed, varint ints, zig-zag for negatives).
- `ModelError` kinds are string constants: `range overflow div_zero seq_full seq_empty index none none_ref channel_full` (§8.7).
- Per-run RNG: `rng.ForRun(master, i) = New(splitmix64(master + i))` (§5.3).

### Tasks
1. Implement `Value` + `TypeRef` + zero values (§6.3.1, including the int rule `lo if lo ≥ 0 else 0 if in range else lo`).
2. Canonical order; `Cardinality(t) *big.Int` computed arithmetically (never by enumeration); `Domain(t) iter.Seq[Value]` enumerates **lazily** in canonical order without materializing the domain. Property test (restricted to generated types with cardinality ≤ 10,000): enumeration is strictly increasing under `Compare` and its length equals `Cardinality`. Loop snapshots (§6.8.2) materialize only collection *values* (bounded by their max size), never type domains.
3. Binary encoding; property test: `Equal(a,b) ⇔ encode(a)==encode(b)` over random values.
4. JSON encode/parse round trip for every kind; golden file `twinrt/testdata/values.golden.json`.
5. xxh3-128 port; vectors for lengths 0–256 and 1 KiB, 4 KiB, 1 MiB.
6. Event ordering comparator matching §6.3.3 exactly (actions before faults, fault kind order `crash restart partial global_crash drop duplicate reorder`).
7. `CanonicalJSON` (sorted keys, no whitespace, integers plain).
8. `twinrt/source.go` embed + test that `SourceFS` contains every non-test `.go` file of `twinrt`, `twinrt/explore`, `twinrt/shrink` (those dirs get placeholder `doc.go` in this phase).

### Acceptance Criteria
- All property tests run 10,000 iterations without failure.
- xxh3 matches all vectors.
- JSON golden test covers bool, int (negative), enum, ref, `none` ref, record, set, map, seq, `opt` none, `opt` some, `opt<ref>` holding `none` (`{"some": null}`).
- Concurrency test: two schemas with different enum/actor declarations serialize values with the same numeric indexes concurrently (`-race`) to their own names.
- `go list -deps ./twinrt/...` shows only stdlib (arch test).
- Benchmark: encoding a 40-field state ≤ 1 µs on the dev machine *(recorded, not gated until Phase 9)*.

### Risks
- xxh3 port bugs → mitigated by vectors. Fallback if blocked: keep the API (`Hash128`) and temporarily use a stdlib hash (`hash/maphash` is not stable across processes, so use FNV-128a) — would require a spec change note, so only as last resort.

---

## Phase 3 — Twin IR: Data Model, Parsing, Hashing

### Goals
Load, represent, and serialize `twin.yaml` (§6), including the type-expression grammar, constants, reference parsing, and canonical IR hashing.

### Files
- `internal/ir/ir.go` — `Twin`, `Sources`, `TypeDecl`, `Global`, `Actor`, `StateVar`, `Channel`, `Action`, `Param`, `Receive`, `Invariant`, `Faults`, `Assumption`, `Ref`
- `internal/ir/typeexpr.go` — parser for `bool`, `int[lo..hi]`, `enum{…}`, `ref<a>`, `record{…}`, `set<T>`, `map<K,V>`, `seq<T,N>`, `opt<T>`, named types; constant expressions with `+ - *`
- `internal/ir/load.go` — YAML and JSON loading (strict), source positions for diagnostics
- `internal/ir/write.go` — deterministic YAML writer in the field order of §6.2
- `internal/ir/hash.go` — IR hash
- `internal/ir/refs.go` — `FILE:line[-end]` parsing
- `schemas/ir.schema.json` — JSON Schema of the IR (also used by extraction, Phase 10)
- tests + `internal/ir/testdata/*.yaml`

### Key Decisions
- **IR hash definition** (closes the open speccritic warning on hashing): the IR is loaded, defaults are made explicit (e.g., `atomic: true`, `durability` required, zero `init` filled), and the resulting `Twin` is serialized with `CanonicalJSON` where *declaration-ordered lists stay lists* (actions, params, fields, enum members) and only mapping keys are sorted. `ir_sha256 = sha256(that JSON)`. Comments and formatting in `twin.yaml` therefore do not change the hash. Implements the definition already in SPEC.md §6.1.
- `x@inst` syntax stays in strings at this layer; expression parsing is Phase 4.
- `sources.*.sha256` is computed over raw file bytes.

### Tasks
1. Type-expression lexer/parser with positions; resolves constants; enforces §6.3 limits (`hi-lo ≤ 1024`, `|lo|,|hi| ≤ 2^20`, enum ≤ 64, record ≤ 16 fields, seq N ≤ 32, capacity 1..16, count 1..8).
2. Strict YAML/JSON load; unknown keys → error with path.
3. Writer: round trip `load → write → load` yields an equal `Twin`; writer output is stable (golden).
4. IR hash + tests: reformatting/comment changes keep the hash; any semantic change alters it.
5. JSON Schema for the IR; test that every `testdata` IR validates against it (test-only dependency `github.com/santhosh-tekuri/jsonschema/v6`).

### Acceptance Criteria
- Parsing the full example IR assembled from §6.2–6.10 succeeds and round-trips.
- Each §6.3 limit has a failing-case test.
- Hash stability tests pass (whitespace, comments, key order in mappings).

### Risks
- YAML 1.1/1.2 differences — handled by D2's resolver. Tests: enum members `on`, `off`, `yes`, `no`; integers `0`, `-5`, rejected `0777`, `0o17`, `0x1F`, `1_000`; explicit `!!binary` and custom tags rejected; duplicate keys rejected; anchors rejected; each testdata IR in YAML and its JSON form produce equal `Twin` values and the same IR hash.

---

## Phase 4 — Expression Language and Validator

### Goals
Parse, rewrite, safety-check, and type-check every guard, effect, invariant, `terminal`, and `on_restart` (§6.8.2), and implement every diagnostic of §7 plus `faultline validate`.

### Files
- `internal/expr/rewrite.go` — source rewrites before `go/parser`: `x@inst` → `at(x, inst)`, `let x = e` → `x := e`, `for v in D {` → `for v := range in(D) {`, `all(v in D, e)`/`any(…)` → `all(D, func(v) e)`-style call forms encoded as `__all(D, v, e)` with `v` as an identifier argument, `choose v in D {` → `for v := range __choose(D) {` marker, `{}` → `empty()`. A position map translates diagnostics back to original columns.
- `internal/expr/allow.go` — AST allow-list walker (V-SAFE-1..4)
- `internal/expr/check.go` — scope resolution and type checker producing a typed AST (`internal/expr/tast.go`)
- `internal/expr/paths.go` — return-path analysis (V-TYPE-6), durable-write max count (V-WARN-1)
- `internal/validate/validate.go` — runs all checks, collects `Diagnostic{ID, Severity, Path, Line, Col, Msg}`
- `internal/validate/warnings.go` — V-WARN-1..5 and V-WARN-7 implemented and tested here; V-WARN-6 needs the generated line count, so its rule and tests land in Phase 5 (the hook exists here)
- `internal/validate/statespace.go` — state-space bound (§6.3.4), reported as big.Int
- `internal/cli/validate.go`
- `internal/expr/fuzz_test.go`

### Key Decisions
- Typed AST is the only input to codegen; codegen never sees source strings (§7.1, G6).
- Expression typing rules (as specified in SPEC.md §6.8.2):
  - `== !=` allowed on any two values of the same type (structural).
  - `< <= > >=` allowed only on ints (any bounds). Enums/refs/collections are not ordered in expressions (their canonical order is internal only).
  - Arithmetic results and `let` locals bound to arithmetic have type "unbounded int" (int64); range is checked when stored into a bounded location (§6.3.2). A `let` local bound to a bounded-typed expression keeps that type.
- Diagnostics are sorted by IR path then line/col for deterministic output.

### Tasks
1. Rewriter with round-trip position mapping; tests for each rewrite.
2. Allow-list: enumerate permitted `ast.Node` types explicitly; everything else → V-SAFE-2. Permitted calls → table of builtin names/arity (V-SAFE-3). Identifier resolution (V-SAFE-4).
2a. V-TYPE-9 binding-count bound (computed with `math/big`), with positive/negative tests.
3. Type checker: scopes (globals, actor state, `self`, `sender`, receive binding, params, locals, constants, enum members, quantifier vars); V-TYPE-1..8.
4. Writes-only-to-own-state (V-TYPE-4), placement rules for `choose/send/fail/return` (V-TYPE-5), return analysis with `fail` exemption (V-TYPE-6).
5. Refs checks V-REF-1..3 against actual spec/plan line counts.
6. Warnings V-WARN-1..5.
7. `faultline validate`: text and JSON output; exit 4 on any error, 0 otherwise; prints state-space bound.
8. Fuzz test: arbitrary strings in guard/effect/invariant positions never panic and never yield an accepted program containing a disallowed node (checked by re-walking the accepted AST with an independent deny-list).

### Acceptance Criteria
- One positive and one negative test per diagnostic ID (§16.1), for every ID except V-WARN-6, whose tests are a Phase 5 acceptance criterion.
- Fuzz target runs 5 minutes in CI nightly *(and 30 s in normal CI)* with no failures.
- Examples from §6.8 and §6.9 type-check without errors.
- Injection corpus (`internal/expr/testdata/injection/*.txt`: function literals, `os.Exit`, imports via selectors, goroutines, `unsafe`, string building, type conversions, labels, `defer`) is fully rejected.

### Risks
- Rewrites that change Go's tokenization (e.g., `@`) — rewrite on a token stream from `go/scanner` with a custom pre-pass for `@`, not on raw strings.
- Type checker scope bugs → large table-driven suite.

---

## Phase 5 — Code Generation

### Goals
Deterministic IR → Go generator producing `twin_gen.go` implementing `twinrt.Model` with exact semantics for guards, effects, value semantics, receive, channels and capacity, `choose` binding enumeration, dynamic durable-write counting and partial cuts, `on_restart`, model errors, `fail`, `return`, invariants, `terminal`, and observation.

### Files
- `internal/codegen/gen.go` — driver, package naming (§4), header comment (§10.1)
- `internal/codegen/state.go` — `State` struct, `Encode`, init
- `internal/codegen/expr.go`, `stmt.go` — typed-AST lowering
- `internal/codegen/events.go` — `Enabled` (binding enumeration, speculative execution for capacity, guard-error detection), `Apply` (incl. partial)
- `internal/codegen/faults.go` — crash/restart/global_crash/message fault code
- `internal/codegen/observe.go`, `schema.go`
- `twinrt/exec.go` — helpers used by generated code: `Exec` context (mode: speculative | commit | partial(k)), durable-write counter, choice cursor, send buffer, model-error raising via return values, never panics
- `internal/codegen/testdata/golden/*.go.golden`
- `internal/codegen/semantics_test.go`

### Key Decisions
- **Single execution routine per action**: generated `func (m *model) execPay(x *twinrt.Exec, s *State, p PayParams)` runs the effect against a copy-on-write state. The same routine is used in three modes via `Exec`:
  1. *Enumerate*: choices are drawn from a "choice cursor" that records each `choose` domain; the enumerator does depth-first over choice vectors (domains snapshot at `choose` time) — yields fully bound events (§8.2).
  2. *Speculative*: decides capacity-blocking (§6.7) and records durable-write count *n* for partial enablement (§6.8.3).
  3. *Commit / Partial(k)*: applies; in Partial(k) the k-th durable write is applied and execution stops, then the instance crashes.
  Enumerate and speculative are fused: one pass per binding vector.
- Durable writes counted at runtime by the generated code incrementing `x.Durable++` at each durable write site (inside loops too) — matches dynamic counting (§6.8.3).
- Loop domains (§6.8.2): when `D` is a collection value (set, map keys, sequence, `instances(a)`), generated code copies it into a slice at loop entry (bounded by the collection's max size: ≤ 32 elements for sequences, ≤ domain size for sets/maps, which are themselves limited by §6.3). When `D` is a type name, the domain is immutable, so the loop iterates `twinrt.Domain(t)` lazily with no snapshot. Quantifiers, `choose`, and param enumeration use the same rule.
- Cost control: V-TYPE-9 (§7.2, implemented in Phase 4) rejects any action whose binding-count bound exceeds 2^20, so one enabled set holds at most 2^20 events per action (≈ 100 bytes per event, so ≤ ~100 MiB per action at the extreme; the reference models stay below 10,000 events per state). Codegen allocates the enabled slice incrementally rather than pre-sizing it from the bound, and Phase 9 records peak RSS for every reference model in `docs/perf.md`. Cancellation uses the optional `twinrt.Abortable` interface (§12.1): the generated model struct holds `abort *twinrt.AbortFlag` set by `SetAbort`; `Enabled` and `Apply` (via `Exec`) poll it every 1,024 bindings or loop iterations and return early (`Apply` returns `twinrt.ErrAborted`). Each worker calls `New()` for its own model instance, so the flag is never shared across workers and never enters `State` or its encoding. The explorer discards any run or level interrupted this way (§8.5). A test with a 1,025-value `int` param and a 64-member enum choose verifies memory stays below 64 MiB and the run respects `--timeout`.
- Receive removal happens before the effect (§6.8.1).
- Model errors and `fail` are returned as values through `Exec`, giving the post-state "at the point of the error" (§8.7) without panics.
- Messages: per-destination storage of (sender, dest) FIFO queues inside `State`; position indexing as §6.7.
- `Apply` always returns a 1-element `[]Outcome` (§12.1).
- Output is formatted with `go/format`; determinism ensured by iterating IR lists only (never maps).

### Tasks
1. `State` layout: globals, per-instance structs (arrays sized by `count`), `up` flags, channels, fault counters; `Encode` in fixed field order.
2. Expression lowering for all builtins and quantifiers; arithmetic in int64 with overflow checks (`twinrt.AddChecked`, `SubChecked`, `MulChecked`, `DivChecked`, `ModChecked`); range checks at store sites.
3. Statement lowering incl. value semantics via `twinrt` copy-on-write helpers.
4. `Enabled(s, mask)`: canonical event order (§6.3.3). Guards are evaluated for every candidate before the mask is applied; on the first failing guard (canonical order) `Enabled` returns exactly `[]Event{{Type: guard_error, ...}}` per the §12.1 guard-error convention.
5. Faults: crash (up instances of listed actors, budget), restart (down instances, capacity check of `on_restart`, choice bindings), partial (per (binding, k) pair), global_crash (separate budget), drop/duplicate/reorder (shared budget, reorder not on head, duplicate capacity).
6. Invariants (including model errors during invariant evaluation), `Terminal`, `Observe` (keys per §12.2 incl. `<actor>#<i>.up`), `Inspect` (full state per §12.1 Inspector), `Describe`.
7. Line count of generated file → V-WARN-6 (> 600 lines).
7a. `doc.go` is written only when absent (first generation); later generations never touch it, even if edited — tested by generating twice after modifying `doc.go`.
8. Golden tests for 3 small IRs; compile-and-vet test that builds generated code in a temp module using a `replace` to the repo's `twinrt`.
9. **Semantics test suite** (`semantics_test.go`): ~60 micro-IRs, each with expected enabled-event lists and post-states, covering: value semantics/no aliasing, loop snapshot, capacity counting own sends and freed receive slot, choose enumeration incl. empty domain, partial cut points across branches/loops, model error post-state, fail post-state, restart choices, guard errors, reorder/duplicate rules, budgets.

### Acceptance Criteria
- Generated code for every testdata IR is gofmt-clean, passes `go vet`, and is byte-identical across two generations.
- All semantics tests pass.
- Generated code imports exactly one package, `github.com/dshills/faultline/twinrt` (checked by parsing imports) — the same policy as the Phase 13 check (a); atomics are reached through `twinrt.AbortFlag`.
- V-WARN-6 positive (> 600 generated lines) and negative tests.
- For the §6.2–6.10 example IR, generated file ≤ 300 lines excluding blank/comment lines *(target from §18.3; a test records the count, failure only above 600)*.

### Risks
- Highest-complexity phase. Mitigation: the semantics suite is written first (test-first) from the spec text, then codegen is implemented against it.
- Performance of copy-on-write values → profile in Phase 9; generated code may use mutable scratch copies inside one `Apply` as long as the input state is never mutated (tested by an "input state unchanged" assertion — comparing `Encode` before and after — on every semantics test).

---

## Phase 6 — Explorer

### Goals
`twinrt/explore`: random, swarm, exhaustive modes; fault scheduling; budgets; deadlock; model-error and guard-error handling; coverage statistics; parallel workers with the deterministic prefix rules of §8.5; corpus pre-replay hook (used in Phase 7).

### Files
- `twinrt/explore/explore.go` — `Options`, `Run(newModel func() twinrt.Model, opts Options) Report`. `Run` calls `newModel` once per worker (and once for the consumer's bookkeeping), so every worker owns an independent model and `AbortFlag`; the harness passes the generated `New`. Tests pass factories over fake models.
- `twinrt/explore/random.go`, `swarm.go`, `exhaustive.go`
- `twinrt/explore/schedule.go` — fault-rate selection (§8.4)
- `twinrt/explore/prefix.go` — run-index prefix accounting for `--stop-after`/timeout
- `twinrt/explore/coverage.go`
- `twinrt/explore/report.go` — report structs mirroring §15.2
- tests using hand-written `twinrt.Model` fakes and generated models from Phase 5 testdata

### Key Decisions
- Per-run trace recorded as `[]twinrt.Event` (append-only, reused buffers).
- **Coverage counting unit** (closes speccritic warning): `enabled` counts fully bound events present in the enabled set at each visited state; `fired` counts executed events; per invariant, `checked` counts states. Documented in the report schema and SPEC.md §8.8 clarification.
- Swarm mask: drawn with the run's RNG before step 0; redraw up to 8 times; `restart` never masked; masking an action masks its partials (§8.3).
- Exhaustive: level-synchronous BFS; visited set keyed by `Hash128` with full encoding compare on collision (§8.1); parent pointers to reconstruct shortest trace. Within a level, the frontier is split into fixed **batches of 256 states in canonical frontier order**; at most `workers × 2` batches are in flight. Workers generate each batch's successors into a per-batch buffer; a single committer consumes batches strictly in batch order, dedupes against the visited set, and appends new states to the next frontier in canonical order — so peak buffered successors are bounded by `workers × 2 × 256 × max fan-out`; in addition, in-flight successor encodings of batches *other than the next one to commit* are capped at 256 MiB in total; the next-to-commit batch is always admitted regardless of the cap (reserved capacity), so the committer can always make progress and the protocol cannot deadlock. Workers waiting on the cap select on the run context, so waits are cancellable. The visited set is bounded by `--max-states`. Memory estimate is advisory only: before starting, the CLI prints a warning (no exit-code change) when `--max-states × average encoded state size of the first level` exceeds 75% of physical memory where the platform reports it (macOS `hw.memsize`, Linux `/proc/meminfo`); elsewhere it skips the estimate. Results do not depend on worker count. The committer stops dispatching as soon as committing would exceed `--max-states` (the cap point is therefore deterministic: the first state, in commit order, beyond the cap); in-flight batches are discarded. `stop_reason` max_states|timeout.
- Timeout via `context.WithDeadline`, checked **before every event** inside a run and **before expanding each state** in exhaustive mode. A run interrupted by the deadline is discarded (it is not part of the reported prefix, §8.5). In exhaustive mode, the partially expanded level is discarded and the report covers fully completed levels only (`stop_reason: timeout`). Work per check is bounded: one enabled-set computation, whose size is bounded by the binding count the validator reports (§6.3.4 bound per action). Non-timeout behavior is unaffected, so determinism holds.
- `--faults` override semantics (closes speccritic warning): the list names fault kinds to enable among `crash, partial_write, global_crash, drop, duplicate, reorder`; `restart` is not a selectable kind and is always available for down instances. Clarified in SPEC.md §5.3.

### Tasks
1. Random run loop: compute enabled set → choose class (fault vs action, §8.4) → uniform pick → apply → check invariants → stop conditions.
2. Swarm masks.
3. Deadlock / terminal / masked_ends (§8.6).
4. Violation naming and `--stop-after` counting of distinct names, multiple invariants per state (§5.3).
5. Worker pool + prefix rules (§8.5): runs dispatched by index within a **bounded window** — at most `workers × 64` run indexes ahead of the consumer's committed prefix; workers block (backpressure) when the window is full, so buffered results never exceed `workers × 64`; results stored in an index-ordered buffer. A single **consumer** advances through results strictly in run-index order, accumulating distinct violation names; only when the consumer reaches the run index *f* at which the count of distinct names reaches `--stop-after` (never, when it is 0) does it stop dispatch of indexes > *f* and discard any already-finished results > *f*. Workers never decide the cutoff themselves.
6. Exhaustive BFS with depth limit, max-states, completeness flag, batched commit as above.
7. Coverage stats and `unreached` list.

### Acceptance Criteria
- Determinism: for 5 testdata models, reports (minus timing fields and `config.workers`) are byte-identical for workers ∈ {1,4,8}, with and without `--stop-after`.
- A model with a known violation at a specific run index reports exactly that run regardless of worker count.
- `--stop-after` cases: the same name repeated in earlier runs before a new name (stop-after 2 stops at the run introducing the second distinct name); two invariants failing in one state (both reported, both count); stop-after 0 runs all `--runs`.
- A model whose invariant fails in the initial state reports a violation with an empty trace (length 0) at run 0.
- Timeout test with an artificially slow model: reported prefix is contiguous and every reported run replays identically.
- Backpressure test: run 0 is held blocked by a test hook while later runs complete immediately; the result buffer never holds more than `workers × 64` entries.
- Abort tests: a model whose single enabled-set computation enumerates 10⁷ bindings stops within `--timeout` + 1 s; a model whose single `Apply` runs nested loops of 10⁷ iterations likewise stops; with 8 workers aborting concurrently under `-race`, no data race is reported and the `Encode` of states produced before the abort is unchanged.
- Exhaustive mode on a model with a known shortest counterexample of length 3 returns length 3; on a 1,200-state model returns `complete: true` and `states_checked == 1200`.
- Hash-collision test: injected colliding hash function (test hook) still visits all distinct states.
- Quota tests: with the cap set to 1 MiB (test hook), a delayed first batch, later batches filling the cap, and a first batch whose own output exceeds the cap — BFS completes with the same result as an uncapped run; cancelling during a cap wait returns within 1 s.
- High-fan-out test: a level whose states each have ~500 successors, mostly duplicates — buffered successors never exceed the batch bound; the `--max-states` cut point and report are identical for workers ∈ {1,4,8}; a deadline during the level stops within 1 s and reports only completed levels.
- Fault budgets, restart-without-budget, masking rules each covered by a unit test.

### Risks
- Determinism bugs from goroutine scheduling → the index-ordered result buffer is the only shared structure; race detector in CI (`go test -race`).

---

## Phase 7 — Shrinker, Trace Files, Corpus, Replay

### Goals
`twinrt/shrink` (§9), trace file format (§15.3), corpus management (§11.2), and the `replay` and `shrink` commands' core logic (CLI wiring completes in Phase 8).

### Files
- `twinrt/shrink/shrink.go` — ddmin, fault simplification, parameter simplification, instance relabeling, truncation; replay budget; `minimal` flag
- `twinrt/trace.go` — `Trace` struct, `MarshalTrace`/`UnmarshalTrace`, trace ID
- `twinrt/replay.go` — `Replay(model, trace) ReplayResult` (validity, reproduction, per-step diffs)
- `twinrt/diff.go` — state diff over `Inspector.Inspect` paths (§12.1) for the "changed state" column and `replay --full`
- `internal/corpus/corpus.go` — read/write `.faultline/corpus`, dispositions `pass|fail|obsolete|unsupported`
- `schemas/trace.schema.json`

### Key Decisions
- Validity check uses the model's `Enabled` membership test (event equality on all bound fields) plus the `guard_error` exception (§8.7).
- Reproduction compares violation names (§9).
- Instance relabeling is applied as a permutation over instance indexes within each actor, then re-validated.
- Trace ID = first 12 hex of sha256(CanonicalJSON(trace)); divergence traces prefixed `divergence-` (§12.4).
- **Corpus and divergence traces** (closes speccritic warning): `run` replays only `kind: counterexample` traces; `divergence-*` traces are replayed only by `conform`. Step-zero divergences are stored with an empty event list and reproduction defined as "initial observation mismatch on the same path"; they are not shrunk. Clarified in SPEC.md §11.2/§12.4.

### Tasks
1. ddmin over events with replay oracle; budget 10,000 replays; `minimal` flag semantics.
2. Simplification passes 2–5 in order; fixed-point loop.
3. Exhaustive-mode path: steps 2–4 only.
4. Trace (de)serialization + schema; round-trip tests.
5. Corpus writer (dedupe by ID) and loader with obsolete detection (unknown action/param/type → obsolete).
6. Replay with per-step diff.

### Acceptance Criteria
- For every shrunk result with `minimal: true`, all single-event deletions fail validity or reproduction (§16.1).
- Shrinking a length-50 counterexample on a testdata model finishes in ≤ 2 s *(P3, measured in Phase 9 on the reference machine)*.
- Trace files validate against `schemas/trace.schema.json`.
- Replaying any trace written by the explorer reproduces its recorded failure.

### Risks
- ddmin cost with expensive replays → cache replay results by prefix hash within one shrink session.

---

## Phase 8 — Harness Build, `compile`, `run`, `replay`, `shrink`, Reports

### Goals
End-to-end deterministic pipeline: `twin.yaml` → validate → codegen → offline build → explore → shrink → report, with text and JSON output and correct exit codes.

### Files
- `internal/build/build.go` — writes `.faultline/build/` module, copies generated package and `twinrt.SourceFS`, synthesizes `go.mod` with `replace github.com/dshills/faultline => ./faultline-rt`, runs `go build` in the normalized environment of §10.2 (inherited `GOFLAGS`, `GOPROXY`, `GOWORK`, `GOTOOLCHAIN`, `CGO_ENABLED` are replaced, never merged — tested by setting conflicting values in the parent environment), toolchain detection (`$FAULTLINE_GO` or `go` on PATH, version ≥ 1.23)
- `internal/build/cache.go` — binary cache keyed per §10.2. The "Faultline version" component of the key is the release version **plus** a content hash computed at startup over the embedded `twinrt.SourceFS` and the harness template, so a development build (`version = dev`) with changed runtime or template code never reuses a stale harness. Test: change a byte in the embedded template (test hook) with the twin unchanged → cache miss.
- `internal/build/harness_main.go.tmpl` — harness `main`: reads the options file named by its argument and dispatches on `mode` (see Key Decisions), writing JSONL progress and report records to stdout
- `internal/report/text.go` — §15.1 renderer (color, `--no-color`), `internal/report/json.go` — §15.2
- `internal/cli/{compile,run,replay,shrink,check}.go` — `check` here implements only the existing-`twin.yaml` path (compile + run); when `twin.yaml` is missing it exits 3 with "extraction not available in this build" until Phase 10 adds extraction.
- `schemas/report.schema.json`

### Key Decisions
- The CLI never links the generated model; it always runs the harness binary (single semantics source). The harness has two modes selected by the options file: `explore` (this phase) and `conform` (added in Phase 12, see there).
- Harness protocol (§10.2; internal, unsupported for users): CLI → harness via a JSON options file path argument; harness → CLI only on stdout as JSONL: `{"progress":…}` records then one `{"report":…}` record. The harness writes nothing to stderr except Go runtime panics (which the CLI maps to exit 6). Options carry `mode`:
  - `explore` — exploration options (§5.3) and corpus traces inline; report per §15.2.
  - `replay` — one trace inline plus `full: bool`; report contains `ir_match`, per-step `{event, enabled: bool, diff, state (if full)}`, the stop reason for an invalid step, and `reproduced: bool` with the observed violation.
  - `shrink` — one trace inline; report contains validity/reproduction of the input, and on success the shrunk trace, `minimal`, original and shrunk lengths.
  - `conform` — Phase 12.
  The CLI maps `replay`/`shrink` reports to exit codes per §5.1 and writes any shrunk trace to the corpus.
- `last-run.json` saved to `.faultline/cache/` with `ir_sha256` and `generated_sha256` (needed by freeze, §11.1).
- Corpus replay results reported in a `corpus` section; a corpus `fail` → result `fail` (§11.2).
- `replay`/`shrink` exit codes per §5.1 table (IR mismatch warning; disabled event → exit 4). Integration tests run both commands through the real harness subprocess: valid reproducing trace, trace that no longer reproduces, trace with a disabled event, trace from a different IR hash.

### Tasks
1. Toolchain detection with clear exit-4 message naming the required version.
2. Build module writer + offline build; cache hit path ≤ 100 ms.
3. Harness template and options plumbing for every flag in §5.3.
4. Text renderer matching §15.1 layout (golden tests with color off); JSON renderer + schema validation test.
5. Wire `compile`, `run`, `replay`, `shrink`; `--out`, `--format`.
6. Offline tests (§10.2 observable requirement): `compile`, `run`, and `check` (with an existing `twin.yaml`) run with an empty `GOMODCACHE` temp dir and **network disabled**: on Linux CI inside `unshare -rn` (new user + network namespace with no interfaces); on macOS, where namespaces are unavailable, with `HTTP(S)_PROXY`/`ALL_PROXY` pointed at a closed port and `GOPROXY=off`. All must succeed.
7. Arch test extension: only `internal/llm/...` may import `net/http` or `net`; every other command path therefore cannot open network connections. `replay`, `shrink`, `validate`, `freeze`, `status`, `explain`, `conform` are additionally exercised in the Linux `unshare -rn` e2e job (Phase 13).

### Acceptance Criteria
- `faultline run` on a buggy testdata IR exits 1 and prints a §15.1-format counterexample with refs and a replay command; on a fixed IR exits 0.
- JSON report validates against `schemas/report.schema.json`.
- Offline tests for `compile`, `run`, `check` pass on macOS and Linux CI.
- Harness stdout parses as JSONL with exactly one final `report` record; harness stderr is empty on success.
- Second `run` with unchanged IR reuses the cached binary (asserted via a debug log line).
- Corpus accounting: with 3 corpus traces present, `stats.runs_completed`, coverage counts, and `--stop-after` behavior are identical to a run with an empty corpus (same seed); corpus results appear only in the `corpus` section; a corpus `fail` alone makes the result `fail`/exit 1; `divergence-*` files are ignored by `run`.
- Missing Go toolchain (PATH cleared in test) → exit 4 with version message.

### Risks
- `go build` in CI sandbox needing a writable `GOCACHE` → set `GOCACHE` to `.faultline/cache/gocache` when unset and not writable.

---

## Phase 9 — Reference Models, Determinism and Performance Acceptance

### Goals
Implement the six reference models (§16.2), prove detection and shrink lengths across seeds 1–10, and meet P1–P4 (§8.9).

### Files
- `testdata/models/<model>/{buggy,fixed}.twin.yaml` for `lost_update`, `torn_transfer`, `double_apply`, `stale_leader`, `cache_after_crash`, `order_lifecycle`
- `testdata/models/<model>/SPEC.md` — short spec text so refs validate
- `internal/acceptance/reference_test.go` (build tag `acceptance`, run in CI on a dedicated job)
- `internal/acceptance/perf_test.go` (benchmarks; gated thresholds only on the reference machine via `FAULTLINE_PERF_GATE=1`)
- `docs/perf.md` *(manual record of measurements on the reference machine)*

### Key Decisions
- Reference models written by hand (not extracted) — they test the engine, not the LLM.
- Performance gating: CI runs benchmarks and records numbers but fails only on > 3× regressions vs. `testdata/perf-baseline.json`; the absolute P1–P4 thresholds are checked *(manual)* on an Apple M2-class machine before each release, with results recorded in `docs/perf.md`.

### Tasks
1. Write 12 IR files; verify each buggy variant's minimal trace by hand against the §16.2 expected lengths.
2. Acceptance test: for each model × seed 1..10, `--runs 100000 --depth 50 --mode swarm`: buggy → violation found, shrunk length ≤ expected, `minimal: true`; fixed → pass.
3. Profiling pass (pprof) on P1; optimize hot paths (enabled-set computation, state copy, encoding).
4. P2 (build ≤ 5 s cold, ≤ 100 ms cached), P3 (shrink ≤ 2 s), P4 (exhaustive ≥ 500k states/s single worker) benchmarks.
5. `scripts/perf.sh` runs the measurement procedure of §8.9 exactly: for each of the 6 buggy and 6 fixed reference models, P1 with `--workers 8 --runs 100000 --depth 50 --mode swarm --stop-after 0 --no-shrink`, all faults enabled, and a warm harness cache, asserting `runs_completed == 100000` (shrinking is excluded from P1 and measured by P3); P2 with a cold cache (cache dir removed) and then warm; P3 on each buggy model's unshrunk counterexample; P4 with `--mode exhaustive --workers 1`. Each measurement is executed 5 consecutive times and the median is recorded in `docs/perf.md` with machine, OS, and Go version.

### Acceptance Criteria
- Reference acceptance test passes for all 60 buggy-variant runs and all 60 fixed-variant runs (6 models × 10 seeds each; 120 total).
- P1–P4 measured on the reference machine and recorded in `docs/perf.md` *(manual)*, all within limits.

### Risks
- P1 (100k runs × 50 steps = 5M steps in 10 s = 500k steps/s total, ≈ 62.5k steps/s per worker on 8 workers, including enabled-set computation) may be tight for models with large parameter domains. Mitigations: incremental enabled-set caching keyed by touched variables (deferred unless needed), allocation-free scalar `Value`s, reusing state buffers. If still not met, record the gap and raise it as a spec change rather than silently lowering targets.
- A reference model's expected minimal length may be wrong → exhaustive mode on the buggy model gives the true shortest; use it to confirm before fixing numbers in the spec.

---

## Phase 10 — LLM Providers and Extraction; `extract` and `check`

### Goals
`faultline extract` (§14) and `faultline check` (§5.1) with provider abstraction, prompt, structured output, repair loop, caching, coverage report, and secrets hygiene (§17).

### Files
- `internal/llm/llm.go` — `Provider` interface: `Generate(ctx, Request{System, User, JSONSchema, MaxTokens}) (Response, error)`
- `internal/llm/{anthropic,openai,gemini,openrouter}/client.go` + `httptest`-based tests
- `internal/llm/fake/fake.go` — replays recorded responses from files (used by tests and e2e)
- `internal/extract/prompt.go`, `internal/extract/prompt/*.md` (embedded: modeling guidance §14.3, language rules §6.8.2, two worked examples), `internal/extract/prompt_version.go`
- `internal/extract/extract.go` — numbering lines, request, validate, repair (≤ `max_repair_attempts`), write `twin.yaml` / `twin.rejected.yaml` / `.bak`
- `internal/extract/coverage.go` — deterministic `uncovered` computation (§14.4)
- `internal/extract/cache.go` — key per §14.5
- `internal/cli/{extract,check}.go`
- `internal/redact/redact.go`

### Key Decisions
- Structured output: Anthropic tool-use with input schema; OpenAI `response_format: json_schema`; Gemini `responseSchema`; OpenRouter passes `response_format` and falls back to "JSON only" instructions + local validation when unsupported. In every case, local validation (Phase 3 schema + Phase 4 validator) is authoritative.
- The LLM returns JSON; Faultline converts to YAML via the Phase 3 writer (so formatting is deterministic).
- `llm.model` has no default; missing → exit 3 with a message naming the config key and env var (§13).
- `uncovered`: Markdown headings split the spec into sections; a section is "normative" if it contains any of the §14.4 words (case-insensitive, word-boundary); uncovered if no IR ref range intersects it.
- `check` runs extraction only when `twin.yaml` is missing; otherwise it never touches the network (§3.2), verified by a test that sets an invalid API key and asserts no HTTP calls via a transport hook.
- API keys read only from standard env vars; `redact` scrubs them from errors and `--verbose` output.

### Tasks
1. Provider clients with retries on 429/5xx (exponential backoff, max 3), timeout from config.
2. Prompt assembly + version constant; golden test of the assembled prompt for a fixed spec.
3. Validate/repair loop with diagnostics fed back; rejected-file writing; exit 3.
4. `--force` / `.bak` behavior; refusal without `--force` (exit 2).
5. Coverage report + `assumptions` copied into `coverage.json`.
5a. Fault defaults (§6.10): prompt instructs the LLM to disable a fault only when the spec states the corresponding guarantee, and to record the spec ref on that fault entry (V-WARN-7 from Phase 4 flags violations). Fake-provider fixtures cover: spec stating exactly-once delivery → `messages.duplicate: false` with ref; spec silent → all faults enabled.
6. Extraction cache; `--no-cache`.
7. `check` orchestration: extract-if-missing → compile → run; exit-code precedence.

### Acceptance Criteria
- With the fake provider: a valid recorded response produces `twin.yaml` identical to the golden file; an invalid-then-valid sequence succeeds after 1 repair; three invalid responses → exit 3 and `twin.rejected.yaml` present.
- Each provider client test (httptest) verifies request shape, auth header from env, schema passing, and error mapping to exit 3.
- Redaction test: an API key never appears in stdout, stderr, cache files, or reports.
- `check` with existing `twin.yaml` performs zero HTTP requests.
- `uncovered` computed correctly on a fixture spec with 3 normative sections, 1 referenced.

### Risks
- Provider API drift → clients isolated per provider; recorded fixtures updated by a `make record-fixtures` target *(manual, requires keys)*.
- LLM output quality is not testable deterministically — mitigated by the strict validator and repair loop; quality is spot-checked *(manual)* on the e2e specs in Phase 13.

---

## Phase 11 — Freeze, Status, Explain

### Goals
`freeze` (§11.1), lock file, staleness rules (§11.3), `status`, and `explain` (§5.1).

### Files
- `internal/freeze/lock.go` — lock struct per §11.1, read/write
- `internal/freeze/freeze.go` — preconditions 1–4, `--accept-drift`
- `internal/freeze/status.go` — staleness evaluation shared with `conform`
- `internal/cli/{freeze,status,explain}.go`

### Key Decisions
- Lock records spec/plan hashes as of freeze time (§11.1).
- `freeze` regenerates code in memory and compares bytes with the on-disk generated file (precondition 3).
- `explain <name>` resolves actions, invariants, globals, actor state vars, channels; prints the IR fragment (via the Phase 3 writer), refs, and the referenced source lines.

### Tasks
1. Lock read/write with `lock_version: 1`.
2. Precondition checks, each with a distinct error message; exit 5.
3. Status matrix (§11.3) incl. `--strict`.
4. Explain with ambiguous-name handling (lists candidates, exit 2).

### Acceptance Criteria
- Table test over every row of §11.3 for both `status` output and the `conform` gate function.
- Freeze refuses: no last run; last run for different IR; budget-exhausted run with too few runs; hand-edited generated file; document drift without `--accept-drift`.
- Lock is byte-identical across two freezes except `frozen_at`.

### Risks
- Low.

---

## Phase 12 — Conformance

### Goals
`conformance` package (Go adapter, `Run`, `Options`), subprocess JSONL protocol (§12.3), procedure (§12.4) with divergence shrinking, and `faultline conform` (`--cmd`, `--go-test`).

### Execution Architecture
- The conformance engine (procedure, outcome matching, divergence shrinking, JSONL protocol codec) lives in `twinrt/conform`, inside the embedded runtime subtree (D4), so the offline harness can compile it. It takes the adapter as an interface and the subprocess pipes as `io.Reader`/`io.Writer` plus a `kill func()`; it never imports `os` or `os/exec` (Phase 13 check (b)).
- The public `conformance` package is a thin wrapper over `twinrt/conform` for in-process Go adapters (`Run(t, model, adapter, opts)`).
- **`faultline conform --cmd`**: the CLI builds the harness (Phase 8 cache) and runs it in `conform` mode. The options file carries the adapter argv (already shell-word split by the CLI), `runs`, `depth`, `seed`, `step_timeout`, `fault_rate`, and the corpus traces to replay (read by the CLI, passed inline). The **harness** starts the adapter process with `os/exec` (in the fixed `main` template, not in `twinrt`), owns both the generated model and the subprocess, and enforces step timeouts (SIGTERM, SIGKILL after 1 s). It emits `progress` records and one `report` record containing results, dispositions, and every divergence/counterexample trace inline. The **CLI** writes trace files to `.faultline/corpus/` (exit 8 on failure), renders the report, and maps exit codes. Cancellation: on SIGINT/SIGTERM the CLI forwards SIGTERM to the harness and waits up to 3 s, then sends SIGKILL. The harness, on SIGTERM, sends SIGTERM to the adapter, waits up to 1 s, sends SIGKILL, reaps it with `Wait`, then exits 1 with a partial report (`result: interrupted`). The adapter runs in its own process group so the kill reaches its children. Integration test: interrupt an active `conform --cmd` session against an adapter that ignores SIGTERM and spawns a child; assert the CLI exits within 5 s and no harness, adapter, or adapter-child process remains.
- **`faultline conform --go-test`**: unchanged — the user's test binary links the generated package and `conformance` directly.

### Files
- `conformance/conformance.go` — `Adapter`, `Options`, `Run(t, model, adapter, opts)`; wraps `twinrt/conform`
- `twinrt/conform/procedure.go` — event generation from the twin (random choices via `twinrt.Rand`, D6; runs execute sequentially on one model), outcome matching, divergence reporting
- `twinrt/conform/protocol.go` — JSONL codec, `hello` handshake, request IDs, per-step deadline handling over provided pipes
- `twinrt/conform/divergence.go` — shrinking with the divergence oracle (§12.4)
- `conformance/protocol.schema.json`
- `internal/build/harness_main.go.tmpl` — extended with `conform` mode (process start/kill, signal handling)
- `internal/cli/conform.go` — `--cmd` (shell-word split with `github.com/google/shlex`-equivalent local implementation to keep `conformance` stdlib-only; the splitter lives in `internal/shellwords`), `--go-test` (parses `go test -json`, `FAULTLINE-RESULT` lines), `--strict`, `--step-timeout`, `--runs`, `--depth`, `--seed`
- `testdata/conform/order_lifecycle/` — Go reference implementation (correct + seeded-bug build tag), Go adapter test, and a subprocess adapter (`cmd/adapter/main.go`) for the same implementation

### Key Decisions
- Matching: implementation result matches if equal (return value + observation) to the outcome of any twin event equal to the sent event modulo `Choices` (§12.3–12.4); continue from the first match in canonical order.
- Unsupported events: `partial`, message faults, `guard_error` always unsupported in v1; adapter may add `crash`, `restart`, `global_crash`. Corpus traces containing them → `unsupported` disposition (§12.4).
- Twin failures during conformance (`twin_failure`, exit 1), corpus `diverged_path`, and `capability_exhausted` (unfiltered-enabled-set rule, §12.4) are implemented exactly per §12.4; tests use adapters that declare `restart` and `global_crash` unsupported against a model where those are the only remaining events.
- `twin_failure` is part of the `FAULTLINE-RESULT` enum (§12.3).
- Step-zero divergence: reported with an empty trace, no shrinking (Phase 7 decision).
- `conformance.Run` logs `FAULTLINE-RESULT {json}` via `t.Log` for `--go-test` mapping (exit 0/1/7).

### Tasks
1. Procedure engine shared by Go and subprocess adapters (adapter abstracted behind an internal interface).
2. Observation diff (field-level, path `$return` for return values).
3. Divergence shrinking reusing `twinrt/shrink` with a pluggable oracle.
4. Subprocess client (codec in `twinrt/conform`, process management in the harness template): hello, request/response IDs, malformed/timeout/exit → `adapter_error`.
4a. Harness `conform` mode and CLI plumbing per "Execution Architecture"; report schema extended with a `conform` section; `SourceFS` embed pattern extended with `conform/*.go`.
5. `faultline conform`: freeze gate (§11.3), corpus replay first, then random runs; report and exit codes.
6. Reference implementation + adapters; tests for pass, seeded divergence, adapter crash, timeout, protocol mismatch.

### Acceptance Criteria
- Correct `order_lifecycle` implementation passes 2,000 runs via both adapters.
- Seeded bug → exit 1 with shrunk divergence trace saved as `divergence-<id>.trace.json`, identical between Go and subprocess adapters for the same seed.
- Subprocess adapter: timeout, non-ok response, malformed JSON line, mismatched ID, wrong protocol number, process exit → `adapter_error`, exit 1.
- Go adapter (cooperative timeout, §12.3): an `Apply` that ignores its context and blocks past `Options.StepTimeout` → `adapter_error`, `Run` returns within `StepTimeout` + 100 ms, and the fake adapter records that no further method (including `Reset`) was called afterwards.
- Subprocess adapter timeout: the child receives SIGTERM, then SIGKILL after 1 s; no zombie process remains (checked via `os.FindProcess`/`Wait`).
- `--go-test` with a pattern that matches no test → 7; an unrelated failing test without a `FAULTLINE-RESULT` line → 7.
- `--go-test`: passing test → 0; divergence, adapter error, or twin failure → 1; compile error in test package → 7.
- `--go-test` runs `go test` with `GOPROXY=off`, `GOFLAGS=-mod=mod`, `GOTOOLCHAIN=local` (the user's test module must already have all its dependencies in the Go module cache; vendor mode is not supported because `-mod=mod` is forced; a missing dependency surfaces as exit 7 with Go's message, and the README states this requirement). Faultline itself makes no network calls in `conform`; network use by the user's adapter subprocess or test code is outside Faultline's control and documented as such in the README. Covered by the Linux `unshare -rn` job with a pre-populated module cache.
- A deliberately broken frozen twin (invariant reachable in 3 steps) yields `twin_failure` and a saved counterexample.
- Stale or missing lock → exit 5.

### Risks
- `conformance` must stay stdlib-only (arch test) — `testing.TB` is stdlib, fine.
- Implementations with internal nondeterminism can make reports differ run to run (§3.2 exception) — documented in the conform report header.

---

## Phase 13 — End-to-End, Cross-Platform, Release Hardening

### Goals
Meet §16.3–16.4 and §17: e2e flows without network, cross-platform CI, security review of the validator boundary, documentation, release build.

### Files
- `testdata/e2e/<case>/{SPEC.md,PLAN.md,recorded-response.json,expected/}` — at least 3 cases (one passing, one with a crash bug, one with a message-duplication bug)
- `internal/e2e/e2e_test.go` — runs the built binary: `init → check` (fake provider) → expected verdict; then `freeze`, `status`, `conform` for the passing case
- `README.md` — install, quick start, workflow position (§1.4), command reference, IR reference, conformance guide
- `.github/workflows/nightly.yml` — long fuzz (Phase 4), acceptance (Phase 9)

### Key Decisions
- Fake provider selected via hidden env `FAULTLINE_LLM_PROVIDER=fake` + `FAULTLINE_FAKE_RESPONSES=<dir>`; rejected unless the binary is built with the `e2etest` build tag, so it cannot be enabled in releases.
- Security review checklist (§17), three separate checks:
  (a) **Generated source:** every generated file imports exactly `github.com/dshills/faultline/twinrt` and nothing else (same rule as Phase 5; static import check on each golden and reference-model output). `sync/atomic` is used only inside `twinrt.AbortFlag`.
  (b) **Runtime helpers:** the direct imports of `twinrt`, `twinrt/internal/...`, `twinrt/explore`, `twinrt/shrink`, and `twinrt/conform` (which runs inside the harness and processes model-derived events) are drawn from the explicit allow-list in `internal/archtest/runtime_allow.go` (including `sync`, `sync/atomic`, `context`, `time`, `errors`, `fmt`, `sort`, `slices`, `strings`, `strconv`, `math`, `math/big`, `math/bits`, `encoding/binary`, `encoding/json`, `encoding/hex`, `crypto/sha256`, `bytes`, `iter`, `embed`, `io/fs`) and in particular exclude `os`, `os/exec`, `net`, `net/http`, `syscall`, `unsafe`, `plugin`, and `runtime/debug`. `embed` and `io/fs` are explicitly permitted in `twinrt` because `SourceFS` (D4) is read-only data compiled into the binary and grants no filesystem access. Only the harness `main` (generated from a fixed template, not from IR) imports `os` to read its options file and write stdout.
  (c) **Generated operations:** codegen emits calls only to the `twinrt` helper allow-list in `internal/codegen/helpers.go`; a test parses every generated file and fails on any call to an identifier outside that list. Together with the Phase 4 validator fuzz test, this shows IR cannot reach filesystem or process capabilities.
  Plus: key redaction test; subprocess command never built from IR/spec.

### Tasks
1. E2E cases and runner.
2. Cross-platform CI on linux/amd64, linux/arm64 (QEMU or arm runner), darwin/arm64, darwin/amd64.
3. README and `faultline <cmd> --help` texts.
4. Advisory, if installed (same status as the per-phase reviews in §0): run `prism`, `realitycheck`, and `verifier` on the whole repo and address findings. Not a release prerequisite.
5. `make dist` cross-compiles darwin/linux × amd64/arm64 binaries with version ldflags (no release automation; publishing is out of scope).

### Additional Determinism Checks
- E2E test runs `validate`, `compile` (generated file and harness report), `run`, `replay`, `shrink`, `freeze` (excluding `frozen_at`), `status`, and `explain` twice on the same inputs and asserts byte-identical stdout and written files (excluding `duration_ms`, `runs_per_sec`, `frozen_at`).
- The Linux `unshare -rn` job runs every non-extracting command; on macOS the proxy-based variant is a best-effort supplement, and the Linux job is the authoritative proof of offline behavior.

### Acceptance Criteria (= §16.4)
1. All tests (§16.1–16.3) pass on Linux and macOS, amd64 and arm64.
2. P1–P4 recorded within limits on the reference machine *(manual)*.
3. `golangci-lint run ./...` clean.
4. From an empty project with a spec and configured (fake) LLM, `faultline init && faultline check` reaches a verdict (e2e test).

### Risks
- arm64 Linux runners availability → use QEMU emulation for tests only; performance is not measured there.

---

## Appendix A — Requirement Traceability

| Spec | Requirement | Phase(s) |
|------|-------------|----------|
| §1.2 G1 | One-command model from spec | 10 |
| §1.2 G2 | Fault-driven bug finding | 5, 6, 9 |
| §1.2 G3 | Minimized, replayable traces with refs | 7, 8 |
| §1.2 G4 | Deterministic, offline post-extraction | 2, 6, 8, 10 |
| §1.2 G5 | Freeze + conformance | 11, 12 |
| §1.2 G6 | LLM output cannot inject code | 4, 5, 13 |
| §3.2 | Determinism boundary, no network | 6, 8, 10 |
| §4 | Project layout, `.gitignore`, package dir/name | 1, 5, 8 |
| §5.1–5.2 | Commands and global flags | 1, 8, 10, 11, 12 |
| §5.3 | Exploration flags | 6, 8 |
| §5.4 | Exit codes 0–7, precedence | 1 (+ each phase's command) |
| §6.1–6.11 | IR format, types, constants, globals, actors, channels, actions, invariants, faults, refs | 3, 4, 5 |
| §6.3.1–6.3.3 | Zero values, arithmetic, canonical orders | 2, 5 |
| §6.3.4 | State-space bound | 4 |
| §6.8.2 | Expression language, value semantics, loop snapshots | 4, 5 |
| §6.8.3 | Partial writes, dynamic counting | 5 |
| §7.1–7.4 | All diagnostics | 4 (V-WARN-6 in 5) |
| §8.1–8.8 | State, choice, modes, scheduling, parallelism, deadlock, model errors, coverage | 5, 6 |
| §8.9 | P1–P4 | 9 |
| §9 | Shrinking | 7 |
| §10.1 | Generated package properties | 5 |
| §10.2 | Offline harness build, cache, toolchain detection | 8 |
| §11.1–11.3 | Freeze, corpus, staleness | 7, 8, 11 |
| §12.1 | Model interface and types | 2, 5 |
| §12.2 | Observation keys | 5 |
| §12.3 | Go and subprocess adapters, routing, unsupported events | 12 |
| §12.4 | Conformance procedure, divergence shrinking | 12 |
| §13 | Configuration, precedence, API keys | 1, 10 |
| §14.1–14.5 | Extraction, repair, guidance, coverage, caching | 10 |
| §15.1–15.3 | Text/JSON reports, trace files | 7, 8 |
| §16.1 | Unit/property/fuzz tests | 2–8 |
| §16.2 | Reference models | 9 |
| §16.3 | E2E with recorded LLM, conformance e2e | 12, 13 |
| §16.4 | Acceptance criteria | 13 |
| §17 | Security and privacy | 4, 10, 13 |

## Appendix B — Spec Clarifications Already Applied

While writing this plan, the following contract details were written into SPEC.md (2026-12-06) so that no phase needs to change the spec: IR hash definition (§6.1); comparison typing and local integer types (§6.8.2); `--faults` and `restart` (§5.3); coverage counting unit (§8.8); exit code 8 for I/O errors and full-collection precedence (§5.4); `run` replays only counterexample traces (§11.2); guard-error convention and optional `Inspector` interface (§12.1); `twin_failure` and `diverged_path` (§12.3–12.4); step-0 divergences not shrunk (§12.4); harness stdout-only JSONL protocol (§10.2, §17); normalized harness build environment (§10.2); optional `Abortable` cancellation interface (§12.1); V-WARN-7 for faults disabled without a cited guarantee (§7.4); cooperative Go-adapter timeouts and subprocess kill policy (§12.3).

If implementation uncovers further gaps, stop, record them, and update SPEC.md (re-running `speccritic`) before coding the behavior.
