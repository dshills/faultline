package explore

import (
	"encoding/json"
	"sync"
	"testing"

	"github.com/dshills/faultline/twinrt"
	"github.com/dshills/faultline/twinrt/internal/fakemodel"
)

// opts returns small deterministic options for tests.
func opts(mode Mode, workers int) Options {
	return Options{
		Mode: mode, Seed: 42, Runs: 500, Depth: 20, Workers: workers,
		MaxStates: 100000, FaultRate: 0.2, StopAfter: 1,
	}
}

// canon renders a report without timing fields and config.workers, for
// determinism comparisons (PLAN.md Phase 6 acceptance).
func canon(t *testing.T, r Report) string {
	t.Helper()
	r.Stats.DurationMS, r.Stats.RunsPerSec, r.Stats.StatesPerSec = 0, 0, 0
	r.Config.Workers = 0
	b, err := json.Marshal(r)
	if err != nil {
		t.Fatalf("marshal report: %v", err)
	}
	return string(b)
}

func mustPass(t *testing.T, r Report) {
	t.Helper()
	if r.Result == ResultError {
		t.Fatalf("explore error: %s", r.Error)
	}
}

func names(r Report) []string {
	out := make([]string, 0, len(r.Violations))
	for _, v := range r.Violations {
		out = append(out, v.Invariant)
	}
	return out
}

func runOf(t *testing.T, v Violation) int {
	t.Helper()
	if v.Run == nil {
		t.Fatalf("violation %s has no run index", v.Invariant)
	}
	return *v.Run
}

// trackingFactory records every model it creates.
type trackingFactory struct {
	spec   *fakemodel.Spec
	mu     sync.Mutex
	models []*fakemodel.Model
}

func (f *trackingFactory) New() twinrt.Model {
	m := fakemodel.New(f.spec)
	f.mu.Lock()
	f.models = append(f.models, m)
	f.mu.Unlock()
	return m
}

// lotteryPick returns the value run i of a random-mode exploration of a
// Lottery(k) model draws: the only step picks uniformly among k action
// events with the run's generator (§5.3, §8.4).
func lotteryPick(seed uint64, i, k int) int64 {
	return int64(twinrt.ForRun(seed, i).Pick(k))
}

func firstRun(seed uint64, k int, pred func(int64) bool) int {
	for i := 0; ; i++ {
		if pred(lotteryPick(seed, i, k)) {
			return i
		}
	}
}
