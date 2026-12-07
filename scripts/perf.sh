#!/usr/bin/env bash
# perf.sh runs the SPEC.md §8.9 measurement procedure (PLAN.md Phase 9
# task 5) with the built faultline binary on every reference model
# (testdata/models/<model>/{buggy,fixed}.twin.yaml):
#
#   P1  run --workers 8 --runs 100000 --depth 50 --mode swarm
#           --stop-after 0 --no-shrink, all faults enabled, warm harness
#       cache; asserts runs_completed == 100000.
#   P2  compile with a cold harness cache (.faultline/cache and
#       .faultline/build removed; GOCACHE stays as inherited, §10.2), then
#       warm (cache hit).
#   P3  shrink of each buggy model's unshrunk counterexample (the longest
#       trace the P1 run wrote to the corpus; ≤ 50 events by construction).
#   P4  run --mode exhaustive --workers 1 --stop-after 0 --no-shrink;
#       the harness-reported states_per_sec.
#
# Each measurement is executed N (default 5) consecutive times and the
# median is reported. Wall times include process start-up and the harness
# cache lookup, as a user would see them.
#
# Usage: scripts/perf.sh [-n N] [-o results.json] [model ...]
# Env:   FAULTLINE_BIN (default bin/faultline, built with `make build`).
# Needs: jq, perl (for millisecond timestamps), go.
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
n=5
out=""
while getopts "n:o:" opt; do
  case $opt in
    n) n=$OPTARG ;;
    o) out=$OPTARG ;;
    *) echo "usage: $0 [-n N] [-o results.json] [model ...]" >&2; exit 2 ;;
  esac
done
shift $((OPTIND - 1))

command -v jq >/dev/null || { echo "perf.sh: jq is required" >&2; exit 2; }
command -v perl >/dev/null || { echo "perf.sh: perl is required" >&2; exit 2; }

bin=${FAULTLINE_BIN:-}
if [[ -z $bin ]]; then
  (cd "$root" && make build >/dev/null)
  bin=$root/bin/faultline
fi

if [[ $# -gt 0 ]]; then
  models=("$@")
else
  models=()
  for d in "$root"/testdata/models/*/; do models+=("$(basename "$d")"); done
fi

work=$(mktemp -d "${TMPDIR:-/tmp}/faultline-perf.XXXXXX")
trap 'rm -rf "$work"' EXIT

now_ms() { perl -MTime::HiRes=time -e 'printf "%d\n", time*1000'; }

# median reads numbers (one per line) on stdin.
median() { sort -n | awk '{a[NR]=$1} END {if (NR==0) {print "null"} else if (NR%2) {print a[(NR+1)/2]} else {print int((a[NR/2]+a[NR/2+1])/2)}}'; }

# timed <outfile> <cmd...>: runs cmd in the project, stdout to outfile,
# prints the elapsed wall time in ms. Exit codes 0 and 1 (violation) are
# expected; anything else aborts.
timed() {
  local o=$1; shift
  local t0 t1 rc=0
  t0=$(now_ms)
  "$@" >"$o" 2>"$o.err" || rc=$?
  t1=$(now_ms)
  if [[ $rc -gt 1 ]]; then
    echo "perf.sh: '$*' exited $rc:" >&2; cat "$o.err" >&2; exit 1
  fi
  echo $((t1 - t0))
}

machine=$( (sysctl -n machdep.cpu.brand_string 2>/dev/null || grep -m1 'model name' /proc/cpuinfo | cut -d: -f2) | sed 's/^ *//')
cores=$(sysctl -n hw.perflevel0.physicalcpu 2>/dev/null || nproc 2>/dev/null || echo "?")
ncpu=$(sysctl -n hw.ncpu 2>/dev/null || nproc 2>/dev/null || echo "?")
osv=$( (sw_vers -productName 2>/dev/null && sw_vers -productVersion 2>/dev/null) | paste -sd' ' - || uname -sr)
[[ -n $osv ]] || osv=$(uname -sr)
gov=$(go version)
fv=$("$bin" version 2>/dev/null | head -1 || echo unknown)

results=$work/results.jsonl
: >"$results"

for model in "${models[@]}"; do
  for variant in buggy fixed; do
    src=$root/testdata/models/$model
    p=$work/$model-$variant
    mkdir -p "$p/specs"
    (cd "$p" && "$bin" init >/dev/null 2>&1)
    cp "$src/SPEC.md" "$p/specs/SPEC.md"
    cp "$src/$variant.twin.yaml" "$p/.faultline/twin.yaml"
    fl() { (cd "$p" && "$bin" --quiet --format json "$@"); }
    echo "== $model/$variant" >&2

    # P2: cold (harness cache miss), then warm (hit).
    cold=() warm=()
    for _ in $(seq "$n"); do
      rm -rf "$p/.faultline/cache" "$p/.faultline/build"
      cold+=("$(timed "$work/c.json" fl compile)")
      warm+=("$(timed "$work/c.json" fl compile)")
    done
    p2cold=$(printf '%s\n' "${cold[@]}" | median)
    p2warm=$(printf '%s\n' "${warm[@]}" | median)

    # P1: warm cache, empty corpus each time so every execution is identical.
    p1=() p1int=()
    for _ in $(seq "$n"); do
      rm -rf "$p/.faultline/corpus"
      p1+=("$(timed "$work/r.json" fl run --seed 1 --workers 8 --runs 100000 --depth 50 --mode swarm --stop-after 0 --no-shrink --timeout 10m)")
      rc=$(jq '.stats.runs_completed' "$work/r.json")
      if [[ $rc != 100000 ]]; then
        echo "perf.sh: $model/$variant P1 completed $rc runs, want 100000" >&2; exit 1
      fi
      p1int+=("$(jq '.stats.duration_ms' "$work/r.json")")
    done
    p1med=$(printf '%s\n' "${p1[@]}" | median)
    p1intmed=$(printf '%s\n' "${p1int[@]}" | median)
    p1states=$(jq '.stats.states_checked' "$work/r.json")

    # P3: shrink the longest unshrunk counterexample of the last P1 run.
    p3med=null p3len=null p3shrunk=null
    if [[ $variant == buggy ]]; then
      trace=""
      best=-1
      for f in "$p"/.faultline/corpus/*.trace.json; do
        [[ -e $f ]] || continue
        l=$(jq '.events | length' "$f")
        if ((l > best)); then best=$l; trace=$f; fi
      done
      if [[ -z $trace ]]; then
        echo "perf.sh: $model/buggy: P1 found no counterexample to shrink" >&2; exit 1
      fi
      cp "$trace" "$p/p3.trace.json"
      p3=()
      for _ in $(seq "$n"); do
        p3+=("$(timed "$work/s.json" fl shrink p3.trace.json)")
      done
      p3med=$(printf '%s\n' "${p3[@]}" | median)
      p3len=$best
      p3shrunk=$(jq '.violations[0].length' "$work/s.json")
    fi

    # P4: exhaustive, single worker.
    p4=() p4wall=()
    for _ in $(seq "$n"); do
      p4wall+=("$(timed "$work/e.json" fl run --seed 1 --mode exhaustive --workers 1 --depth 50 --stop-after 0 --no-shrink --timeout 10m)")
      p4+=("$(jq '.stats.states_per_sec' "$work/e.json")")
    done
    p4med=$(printf '%s\n' "${p4[@]}" | median)
    p4wallmed=$(printf '%s\n' "${p4wall[@]}" | median)
    p4states=$(jq '.stats.states_checked' "$work/e.json")
    p4complete=$(jq '.complete' "$work/e.json")

    jq -nc --arg m "$model/$variant" \
      --argjson p1 "$p1med" --argjson p1int "$p1intmed" --argjson p1states "$p1states" \
      --argjson p2cold "$p2cold" --argjson p2warm "$p2warm" \
      --argjson p3 "$p3med" --argjson p3len "$p3len" --argjson p3shrunk "$p3shrunk" \
      --argjson p4 "$p4med" --argjson p4wall "$p4wallmed" --argjson p4states "$p4states" --argjson p4complete "$p4complete" \
      '{model:$m, p1_wall_ms:$p1, p1_harness_ms:$p1int, p1_states:$p1states,
        p2_cold_ms:$p2cold, p2_warm_ms:$p2warm,
        p3_wall_ms:$p3, p3_original_len:$p3len, p3_shrunk_len:$p3shrunk,
        p4_states_per_sec:$p4, p4_wall_ms:$p4wall, p4_states:$p4states, p4_complete:$p4complete}' >>"$results"
  done
done

summary=$(jq -s --arg machine "$machine" --arg cores "$cores" --arg ncpu "$ncpu" --arg os "$osv" --arg go "$gov" --arg fv "$fv" --argjson n "$n" \
  '{machine:$machine, performance_cores:$cores, logical_cpus:$ncpu, os:$os, go:$go, faultline:$fv, executions:$n, models:.}' "$results")

if [[ -n $out ]]; then
  printf '%s\n' "$summary" >"$out"
fi

printf '%s\n' "$summary" | jq -r '"machine: \(.machine) (\(.performance_cores) P-cores, \(.logical_cpus) CPUs)\nos: \(.os)\ngo: \(.go)\nfaultline: \(.faultline)\nmedian of \(.executions)\n"'
printf '%s\n' "$summary" | jq -r '
  (["model","P1 ms","P1 harness ms","P2 cold ms","P2 warm ms","P3 ms","P3 len","P4 states/s","P4 states","P4 ms"] | @tsv),
  (.models[] | [.model, .p1_wall_ms, .p1_harness_ms, .p2_cold_ms, .p2_warm_ms, (.p3_wall_ms // "-"), (if .p3_original_len then "\(.p3_original_len)->\(.p3_shrunk_len)" else "-" end), .p4_states_per_sec, .p4_states, .p4_wall_ms] | @tsv)' | column -t -s $'\t'
