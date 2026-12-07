package freeze

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/dshills/faultline/internal/exitcode"
)

type fixture struct {
	dir, spec, plan, gen, lastRun, lock string
	genSrc                              []byte
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	d := t.TempDir()
	f := &fixture{dir: d, spec: filepath.Join(d, "SPEC.md"), plan: filepath.Join(d, "PLAN.md"),
		gen: filepath.Join(d, "twin_gen.go"), lastRun: filepath.Join(d, "last-run.json"), lock: filepath.Join(d, "faultline.lock"),
		genSrc: []byte("package twin\n")}
	must(t, os.WriteFile(f.spec, []byte("spec"), 0o644))
	must(t, os.WriteFile(f.plan, []byte("plan"), 0o644))
	must(t, os.WriteFile(f.gen, f.genSrc, 0o644))
	must(t, WriteLastRun(f.lastRun, &LastRun{FaultlineVersion: "0.1.0", TwinrtVersion: "1.0.0", IRSHA256: "ir1", GeneratedSHA256: sha(f.genSrc), Mode: "swarm", Seed: 7,
		Runs: 100, Depth: 50, Result: "pass", RunsCompleted: 100, Faults: []string{"crash"}}))
	return f
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) inputs() Inputs {
	return Inputs{
		IRSHA256: "ir1", Validate: func() error { return nil },
		Generate:      func() ([]byte, error) { return f.genSrc, nil },
		GeneratedPath: f.gen, LastRunPath: f.lastRun, MinRuns: 100,
		SpecPath: f.spec, PlanPath: f.plan, SourceSpecSHA: sha([]byte("spec")), SourcePlanSHA: sha([]byte("plan")),
		FaultlineVersion: "0.1.0", TwinrtVersion: "1.0.0", Observe: []string{"db"},
		Now: func() time.Time { return time.Date(2026, 12, 6, 16, 20, 0, 0, time.UTC) },
	}
}

func wantRefusal(t *testing.T, in Inputs, cond string) {
	t.Helper()
	_, err := Freeze(in)
	if err == nil || exitcode.FromError(err) != exitcode.FreezeState || !strings.Contains(err.Error(), cond) {
		t.Fatalf("want exit 5 %s, got %v", cond, err)
	}
}

func TestFreezeRefusals(t *testing.T) {
	f := newFixture(t)
	in := f.inputs()
	in.Validate = func() error { return errors.New("bad") }
	wantRefusal(t, in, "condition 1")

	in = f.inputs()
	in.LastRunPath = filepath.Join(f.dir, "none.json")
	wantRefusal(t, in, "no recorded run")

	in = f.inputs()
	in.IRSHA256 = "ir2"
	wantRefusal(t, in, "different twin")

	in = f.inputs()
	in.MinRuns = 1000
	wantRefusal(t, in, "min_runs")

	must(t, WriteLastRun(f.lastRun, &LastRun{FaultlineVersion: "0.1.0", TwinrtVersion: "1.0.0", IRSHA256: "ir1", GeneratedSHA256: sha(f.genSrc), Mode: "swarm", Result: "budget_exhausted", RunsCompleted: 50}))
	wantRefusal(t, f.inputs(), "min_runs")
	must(t, WriteLastRun(f.lastRun, &LastRun{FaultlineVersion: "0.1.0", TwinrtVersion: "1.0.0", IRSHA256: "ir1", GeneratedSHA256: sha(f.genSrc), Mode: "exhaustive", Result: "incomplete"}))
	wantRefusal(t, f.inputs(), "did not pass")
	must(t, WriteLastRun(f.lastRun, &LastRun{FaultlineVersion: "0.1.0", TwinrtVersion: "1.0.0", IRSHA256: "ir1", GeneratedSHA256: sha(f.genSrc), Mode: "swarm", Result: "fail", Violations: 1, RunsCompleted: 100}))
	wantRefusal(t, f.inputs(), "did not pass")

	in = f.inputs()
	in.FaultlineVersion = "0.2.0"
	must(t, WriteLastRun(f.lastRun, &LastRun{FaultlineVersion: "0.1.0", TwinrtVersion: "1.0.0", IRSHA256: "ir1", GeneratedSHA256: sha(f.genSrc), Mode: "swarm", Result: "pass", RunsCompleted: 100}))
	wantRefusal(t, in, "run `faultline run` again")
	must(t, WriteLastRun(f.lastRun, &LastRun{FaultlineVersion: "0.1.0", TwinrtVersion: "1.0.0", IRSHA256: "ir1", GeneratedSHA256: sha(f.genSrc), Mode: "weird", Result: "pass", RunsCompleted: 100}))
	wantRefusal(t, f.inputs(), "unknown mode")

	f = newFixture(t)
	in = f.inputs()
	in.PlanPath = ""
	wantRefusal(t, in, "condition 4")

	f = newFixture(t)
	must(t, os.WriteFile(f.gen, []byte("package twin // edited\n"), 0o644))
	wantRefusal(t, f.inputs(), "hand-edited")

	f = newFixture(t)
	must(t, os.WriteFile(f.spec, []byte("spec v2"), 0o644))
	wantRefusal(t, f.inputs(), "condition 4")
	in = f.inputs()
	in.AcceptDrift = true
	l, err := Freeze(in)
	if err != nil || !l.AcceptedDrift || l.Spec.SHA256 != sha([]byte("spec v2")) {
		t.Fatalf("accept drift: %+v %v", l, err)
	}
}

func TestFreezeExhaustiveComplete(t *testing.T) {
	f := newFixture(t)
	must(t, WriteLastRun(f.lastRun, &LastRun{FaultlineVersion: "0.1.0", TwinrtVersion: "1.0.0", IRSHA256: "ir1", GeneratedSHA256: sha(f.genSrc), Mode: "exhaustive", Result: "pass", Complete: true}))
	if _, err := Freeze(f.inputs()); err != nil {
		t.Fatal(err)
	}
}

func TestLockDeterministicExceptFrozenAt(t *testing.T) {
	f := newFixture(t)
	l1, err := Freeze(f.inputs())
	must(t, err)
	must(t, WriteLock(f.lock, l1))
	a, _ := os.ReadFile(f.lock)
	in := f.inputs()
	in.Now = func() time.Time { return time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC) }
	l2, err := Freeze(in)
	must(t, err)
	must(t, WriteLock(f.lock, l2))
	b, _ := os.ReadFile(f.lock)
	strip := func(s []byte) string {
		var out []string
		for _, line := range strings.Split(string(s), "\n") {
			if !strings.Contains(line, "frozen_at") {
				out = append(out, line)
			}
		}
		return strings.Join(out, "\n")
	}
	if strip(a) != strip(b) || string(a) == string(b) {
		t.Fatalf("lock not deterministic:\n%s\n%s", a, b)
	}
	got, err := ReadLock(f.lock)
	if err != nil || got.IRSHA256 != "ir1" || got.Plan == nil {
		t.Fatalf("%+v %v", got, err)
	}
}

func TestStatusMatrix(t *testing.T) {
	type row struct {
		name     string
		mutate   func(f *fixture, c *Current)
		state    State
		gateCode int // conform without --strict
		strict   int
		warn     bool
	}
	rows := []row{
		{"fresh", func(*fixture, *Current) {}, Fresh, 0, 0, false},
		{"no lock", func(f *fixture, _ *Current) { _ = os.Remove(f.lock) }, NotFrozen, 5, 5, false},
		{"twin changed", func(_ *fixture, c *Current) { c.IRSHA256 = "other" }, TwinChanged, 5, 5, false},
		{"generated edited", func(f *fixture, _ *Current) { _ = os.WriteFile(f.gen, []byte("x"), 0o644) }, GeneratedEdit, 5, 5, false},
		{"docs changed", func(f *fixture, _ *Current) { _ = os.WriteFile(f.plan, []byte("plan v2"), 0o644) }, DocumentsDrift, 0, 5, true},
	}
	for _, r := range rows {
		t.Run(r.name, func(t *testing.T) {
			f := newFixture(t)
			l, err := Freeze(f.inputs())
			must(t, err)
			must(t, WriteLock(f.lock, l))
			c := Current{LockPath: f.lock, IRSHA256: "ir1", GeneratedPath: f.gen}
			r.mutate(f, &c)
			st, err := Evaluate(c)
			must(t, err)
			if st.State != r.state {
				t.Fatalf("state %q want %q", st.State, r.state)
			}
			warn, err := Gate(st, false)
			if exitcode.FromError(err) != r.gateCode || (warn != "") != r.warn {
				t.Fatalf("gate: %q %v", warn, err)
			}
			if _, err := Gate(st, true); exitcode.FromError(err) != r.strict {
				t.Fatalf("strict gate: %v", err)
			}
		})
	}
}
