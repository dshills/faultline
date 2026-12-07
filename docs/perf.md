# Performance record (SPEC.md §8.9)

Measured with `scripts/perf.sh` (median of 5 consecutive executions per
model, `bin/faultline` from `make build`), plus the in-process benchmarks in
`internal/acceptance/perf_test.go` (`go test -tags acceptance -run '^$'
-bench . ./internal/acceptance/`).

| Field | Value |
|-------|-------|
| Date | 2026-12-07 |
| Machine | Apple M4 Pro, 10 performance cores, 14 CPUs (not the Apple M2 reference machine named in §8.9) |
| OS | macOS 27.2.1, arm64 |
| Go | go1.27.4 darwin/arm64 |
| Faultline | 9e83aea plus uncommitted work (`9e83aea-dirty`), twinrt 1.0.0 |
| Load | Shared machine: other agents ran test suites at the same time (load average about 7). |

Because the machine is not the reference M2, these numbers are a record,
not the release sign-off. PLAN.md Phase 9 still calls for that sign-off on
an M2-class machine.

## Targets and results

| ID | Target (§8.9) | Measured (worst reference model) | Met? |
|----|---------------|----------------------------------|------|
| P1 | ≤ 10 s for 100,000 swarm runs × depth 50, 8 workers, all faults, `--stop-after 0 --no-shrink` | 8.74 s (`cache_after_crash/fixed`) | Yes, with about 13% headroom |
| P2 | cold harness build ≤ 5 s; a cache hit adds ≤ 100 ms | cold 173 ms, warm 22 ms (with a warm `GOCACHE`); fully cold `GOCACHE` 1.9 s | Yes |
| P3 | shrinking a counterexample of length ≤ 50 takes ≤ 2 s | 27 ms CLI wall time (`stale_leader`), 1.3 ms in-process | Yes |
| P4 | ≥ 500,000 states/s, exhaustive, one worker | 60,665 states/s from the CLI (`lost_update/buggy`); 236,000–435,000 states/s in-process | **No** (see below) |

## scripts/perf.sh medians

All times are wall clock in ms, from the command's start to its exit
(process start-up and harness cache lookup included). "P1 harness" is the
`stats.duration_ms` that the harness reports. P2 cold removes
`.faultline/cache` and `.faultline/build` and keeps the inherited `GOCACHE`
(§10.2). P3 shrinks the longest unshrunk trace that the P1 run wrote to the
corpus. P4 is `run --mode exhaustive --workers 1 --depth 50 --stop-after 0
--no-shrink`. Its states/s is the harness's `stats.states_per_sec`.

| model | P1 | P1 harness | P2 cold | P2 warm | P3 | P3 len (orig→shrunk) | P4 states/s | P4 states |
|-------|---:|---:|---:|---:|---:|:---:|---:|---:|
| cache_after_crash/buggy ¹ | 8499 | 8474 | 151 | 19 | 23 | 14→5 | 142,670 | 59 |
| cache_after_crash/fixed ¹ | 8738 | 8713 | 152 | 19 | – | – | 163,189 | 44 |
| double_apply/buggy | 444 | 416 | 155 | 19 | 23 | 4→4 | 83,570 | 22 |
| double_apply/fixed | 453 | 427 | 154 | 19 | – | – | 124,161 | 27 |
| lost_update/buggy | 827 | 794 | 155 | 19 | 23 | 4→4 | 60,665 | 13 |
| lost_update/fixed | 911 | 885 | 153 | 19 | – | – | 74,863 | 12 |
| order_lifecycle/buggy | 4392 | 4365 | 155 | 20 | 25 | 14→6 | 137,921 | 172 |
| order_lifecycle/fixed | 4436 | 4411 | 155 | 20 | – | – | 143,155 | 154 |
| stale_leader/buggy | 3016 | 2950 | 162 | 21 | 27 | 9→6 | 221,041 | 813 |
| stale_leader/fixed | 3025 | 2996 | 173 | 22 | – | – | 244,298 | 836 |
| torn_transfer/buggy | 449 | 423 | 154 | 19 | 23 | 1→1 | 92,834 | 19 |
| torn_transfer/fixed | 570 | 535 | 154 | 19 | – | – | 143,267 | 27 |

Every P1 execution completed exactly 100,000 runs (the script checks this).

¹ `cache_after_crash` is from a separate 5-execution run of
`scripts/perf.sh cache_after_crash`. In the first full run, other agents'
test suites were using the CPU at the same time, and its P1 median was
13,356 ms. That is over the target, but the slowdown came from the shared
machine: the in-process benchmark at the same moment measured 8.4 s. The
repeat, under lower contention, measured 8.5–8.7 s. P1 headroom on this
model is small, so a shared or slower machine can push it over 10 s.

## In-process benchmarks (internal/acceptance/perf_test.go)

These benchmarks drive `explore.Run` and `shrink.Shrink` directly, in a
binary built from the twelve generated twins. They exclude process start-up
and report steady-state rates: P3 and P4 repeat their work for at least
200 ms and report the average. The P1 figures are from one execution, so
they are not medians.

| model | P1 explore ms | P1 steps/s | P3 shrink ms | P4 states/s |
|-------|---:|---:|---:|---:|
| cache_after_crash/buggy | 8343 | 480,121 | 0.53 | 377,564 |
| cache_after_crash/fixed | 8848 | 470,334 | – | 352,092 |
| double_apply/buggy | 392 | 895,582 | 0.07 | 372,716 |
| double_apply/fixed | 397 | 884,512 | – | 364,520 |
| lost_update/buggy | 754 | 529,645 | 0.13 | 301,600 |
| lost_update/fixed | 853 | 526,734 | – | 281,108 |
| order_lifecycle/buggy | 4239 | 410,548 | 0.81 | 268,187 |
| order_lifecycle/fixed | 4269 | 408,818 | – | 239,904 |
| stale_leader/buggy | 2847 | 280,467 | 1.35 | 304,567 |
| stale_leader/fixed | 2895 | 286,055 | – | 287,699 |
| torn_transfer/buggy | 401 | 1,234,130 | 0.01 | 404,251 |
| torn_transfer/fixed | 500 | 998,699 | – | 438,927 |

`testdata/perf-baseline.json` records the `TestPerfRegression` measurements
from this machine. That test fails when any model gets more than 3× slower
than the baseline. Times under 100 ms are raised to 100 ms before the
comparison, so noise in very short measurements cannot trigger a failure.
Absolute §8.9 thresholds are checked only when `FAULTLINE_PERF_GATE=1`.

## P4 gap

P4 is missed. The §8.9 target is not lowered here: per PLAN.md Phase 9
Risks, this gap is raised as a spec question, not handled by changing the
target. The cause is how small the reference models are:

- Exhaustive search on the reference models visits only **12–836 states**
  and finishes in 0.04–3 ms. A states/s figure over so few states mostly
  measures the fixed cost of each exploration, not the cost per state.
  That fixed cost covers worker and committer goroutine start-up and
  handoff, schema and coverage maps, and the first heap growth.
- The CLI figure (60k–244k states/s) also counts harness start-up inside
  the harness's own `duration_ms`. The in-process steady-state figure
  (236k–439k states/s) repeats the whole exploration, so it still pays the
  fixed cost every time.
- A CPU profile of `stale_leader/fixed` P4 (`PERF_CPUPROFILE=…`, see the
  driver in `perf_test.go`) puts about 65% of samples in
  `pthread_cond_wait` / `pthread_cond_signal` / `usleep`: goroutine
  wake-ups between the exhaustive worker and the committer for every level.
  Another 13% is `madvise` from heap growth. `Machine.Enabled`/`bindings`
  and `expandBatch` take only a few percent.

Either a model with a state space large enough to amortize the fixed costs
(≥ 10⁵ states), or a P4 definition that excludes start-up, would measure
the actual per-state rate. The fix belongs in the spec or in a larger
reference model, and is not attempted here.

## P1 hot path (pprof)

Profile: `PERF_CPUPROFILE=p1.prof go test -tags acceptance -run '^$'
-bench 'BenchmarkP1/cache_after_crash/buggy' -benchtime 1x
./internal/acceptance/`. The run took 7.8 s and used 36 s of CPU across 8
workers. Model code (`twinrt.(*Machine).Enabled`, `bindings`,
`applyAction`, `exec`) accounts for only about 8% of CPU. The rest is the
Go runtime:

- `runtime.lock2` takes 46% cumulative: spinning (`osyield`) and
  `semasleep` on runtime locks, mainly the scheduler (`findRunnable`,
  `stealWork`) and the heap (`mheap.allocSpan` / `freeSpan`).
- `morestack` → `newstack` → `gopreempt_m` takes 21%: workers are
  preempted at stack checks and then park and reschedule.
- `madvise` takes 15%: heap spans are returned to the OS and then requested
  again. This churn comes from per-step allocation in `bindings` (domain
  enumeration, `enumChoices`, `paramMap`) and from `Store.clone`.

Tasks for the next optimization pass (PLAN.md Phase 9 task 3), in order:
(1) cut per-step allocation in enabled-set computation (reuse binding
buffers, allocation-free scalar `Value`s); (2) reuse state buffers instead
of `Store.clone` for each step; (3) reduce the per-run handoff through the
ordered window, which drives scheduler wake-ups. `cache_after_crash` has
the longest runs (about 40 states per run, against 4 for `lost_update`),
so allocation per step matters most there, and that is where P1 has the
least headroom.
