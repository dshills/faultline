//go:build acceptance

package acceptance

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/dshills/faultline/internal/codegen"
	"github.com/dshills/faultline/internal/expr"
	"github.com/dshills/faultline/internal/ir"
)

// SPEC.md §8.9 targets. They are enforced only on the reference machine
// (FAULTLINE_PERF_GATE=1, PLAN.md Phase 9); CI fails only on a > 3×
// regression against testdata/perf-baseline.json.
const (
	p1MaxMS          = 10000  // P1: 100k runs × depth 50, swarm, 8 workers
	p3MaxMS          = 2000   // P3: shrink a counterexample of length ≤ 50
	p4MinStatesPerS  = 500000 // P4: exhaustive, one worker
	regressionFactor = 3.0
	// Times below this floor are compared as the floor, so scheduler noise
	// on sub-100 ms measurements cannot read as a 3× regression.
	regressionFloorMS = 100.0
)

// perfDriver measures one §8.9 quantity in-process, in a binary built from
// the generated reference twins. Usage: perfdriver <p1|p3|p4> <index>.
// It prints one JSON object; PERF_CPUPROFILE=<file> also writes a CPU
// profile (used for the hot-path note in docs/perf.md). p3 and p4 repeat their measurement until at
// least 200 ms have elapsed and report the per-operation average, so short
// operations are measured with a stable clock.
const perfDriver = `package main

import (
	"encoding/json"
	"fmt"
	"os"
	"runtime/pprof"
	"strconv"
	"time"

	"github.com/dshills/faultline/twinrt"
	"github.com/dshills/faultline/twinrt/explore"
	"github.com/dshills/faultline/twinrt/shrink"
%s)

var twins = []func() twinrt.Model{
%s}

type out struct {
	MS           float64 ` + "`json:\"ms\"`" + `
	Runs         int     ` + "`json:\"runs\"`" + `
	States       int64   ` + "`json:\"states\"`" + `
	StatesPerSec float64 ` + "`json:\"states_per_sec\"`" + `
	Iterations   int     ` + "`json:\"iterations\"`" + `
	OriginalLen  int     ` + "`json:\"original_len,omitempty\"`" + `
	ShrunkLen    int     ` + "`json:\"shrunk_len,omitempty\"`" + `
	Error        string  ` + "`json:\"error,omitempty\"`" + `
}

func swarm(mk func() twinrt.Model, stopAfter int) explore.Report {
	return explore.Run(mk, explore.Options{Mode: explore.ModeSwarm, Seed: 1, Runs: 100000, Depth: 50, Workers: 8, StopAfter: stopAfter, FaultRate: explore.DefaultFaultRate})
}

const minElapsed = 200 * time.Millisecond

func main() {
	idx, _ := strconv.Atoi(os.Args[2])
	mk := twins[idx]
	if path := os.Getenv("PERF_CPUPROFILE"); path != "" {
		f, err := os.Create(path)
		if err == nil && pprof.StartCPUProfile(f) == nil {
			defer func() { pprof.StopCPUProfile(); _ = f.Close() }()
		}
	}
	var o out
	switch os.Args[1] {
	case "p1":
		start := time.Now()
		rep := swarm(mk, 0)
		el := time.Since(start)
		o.MS = float64(el.Microseconds()) / 1000
		o.Runs, o.States, o.Iterations, o.Error = rep.Stats.RunsCompleted, rep.Stats.StatesChecked, 1, rep.Error
		o.StatesPerSec = float64(o.States) / el.Seconds()
	case "p3":
		rep := swarm(mk, 1)
		if len(rep.Violations) == 0 {
			o.Error = "no counterexample to shrink"
			break
		}
		v := rep.Violations[0]
		tr := twinrt.Trace{Violation: v.Invariant, Events: v.Trace}
		start := time.Now()
		for time.Since(start) < minElapsed || o.Iterations == 0 {
			res, err := shrink.Shrink(mk(), tr, shrink.Options{})
			if err != nil {
				o.Error = err.Error()
				break
			}
			o.OriginalLen, o.ShrunkLen = res.OriginalLen, res.ShrunkLen
			o.Iterations++
		}
		o.MS = float64(time.Since(start).Microseconds()) / 1000 / float64(o.Iterations)
	case "p4":
		start := time.Now()
		for time.Since(start) < minElapsed || o.Iterations == 0 {
			rep := explore.Run(mk, explore.Options{Mode: explore.ModeExhaustive, Seed: 1, Depth: 50, Workers: 1, MaxStates: explore.DefaultMaxStates})
			if rep.Error != "" {
				o.Error = rep.Error
				break
			}
			o.States += rep.Stats.StatesChecked
			o.Iterations++
		}
		el := time.Since(start)
		o.MS = float64(el.Microseconds()) / 1000 / float64(o.Iterations)
		o.StatesPerSec = float64(o.States) / el.Seconds()
		o.States /= int64(o.Iterations)
	default:
		o.Error = fmt.Sprintf("unknown measurement %%q", os.Args[1])
	}
	_ = json.NewEncoder(os.Stdout).Encode(o)
}
`

// perfOut is one driver measurement.
type perfOut struct {
	MS           float64 `json:"ms"`
	Runs         int     `json:"runs"`
	States       int64   `json:"states"`
	StatesPerSec float64 `json:"states_per_sec"`
	Iterations   int     `json:"iterations"`
	OriginalLen  int     `json:"original_len"`
	ShrunkLen    int     `json:"shrunk_len"`
	Error        string  `json:"error"`
}

var (
	perfOnce   sync.Once
	perfBin    string
	perfNames  []string // "<model>/<variant>", driver index order
	perfErr    error
	perfTmpDir string
)

func TestMain(m *testing.M) {
	code := m.Run()
	if perfTmpDir != "" {
		_ = os.RemoveAll(perfTmpDir)
	}
	os.Exit(code)
}

// perfDriverBinary generates the twelve reference twins into a temporary
// module and builds the driver once per test binary.
func perfDriverBinary(tb testing.TB) (string, []string) {
	tb.Helper()
	perfOnce.Do(func() { perfBin, perfNames, perfErr = buildPerfDriver() })
	if perfErr != nil {
		tb.Fatal(perfErr)
	}
	return perfBin, perfNames
}

func buildPerfDriver() (string, []string, error) {
	root, err := filepath.Abs("../..")
	if err != nil {
		return "", nil, err
	}
	if perfTmpDir, err = os.MkdirTemp("", "faultline-perf-"); err != nil {
		return "", nil, err
	}
	dir := perfTmpDir
	mod := "module perftest\n\ngo 1.23\n\nrequire github.com/dshills/faultline v0.0.0\n\nreplace github.com/dshills/faultline => " + strconv.Quote(root) + "\n"
	if err := writeFile(filepath.Join(dir, "go.mod"), []byte(mod)); err != nil {
		return "", nil, err
	}
	var imports, entries strings.Builder
	var names []string
	for _, model := range sortedModels() {
		for _, variant := range []string{"buggy", "fixed"} {
			path := filepath.Join(root, "testdata", "models", model, variant+".twin.yaml")
			tw, err := ir.Load(path)
			if err != nil {
				return "", nil, err
			}
			c, ds := expr.Check(tw)
			if expr.HasErrors(ds) {
				return "", nil, fmt.Errorf("%s: check errors: %v", path, ds)
			}
			r, err := codegen.Generate(tw, c, codegen.Options{Version: "perf"})
			if err != nil {
				return "", nil, fmt.Errorf("%s: %w", path, err)
			}
			n := len(names)
			pkg := fmt.Sprintf("twins/t%d", n)
			if _, err := codegen.WriteFiles(filepath.Join(dir, filepath.FromSlash(pkg)), r); err != nil {
				return "", nil, err
			}
			fmt.Fprintf(&imports, "\tt%d \"perftest/%s\"\n", n, pkg)
			fmt.Fprintf(&entries, "\tt%d.New,\n", n)
			names = append(names, model+"/"+variant)
		}
	}
	if err := writeFile(filepath.Join(dir, "cmd", "perfdriver", "main.go"), []byte(fmt.Sprintf(perfDriver, imports.String(), entries.String()))); err != nil {
		return "", nil, err
	}
	bin := filepath.Join(dir, "perfdriver")
	cmd := exec.Command("go", "build", "-trimpath", "-o", bin, "./cmd/perfdriver")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOPROXY=off", "GOWORK=off", "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", nil, fmt.Errorf("build perf driver: %w\n%s", err, out)
	}
	return bin, names, nil
}

func writeFile(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

// measure runs the driver once for measurement p on twin index i.
func measure(tb testing.TB, bin, p string, i int) perfOut {
	tb.Helper()
	cmd := exec.Command(bin, p, strconv.Itoa(i))
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		tb.Fatalf("perf driver %s %d: %v\n%s", p, i, err, stderr.String())
	}
	var o perfOut
	if err := json.Unmarshal(stdout.Bytes(), &o); err != nil {
		tb.Fatalf("perf driver output: %v\n%s", err, stdout.String())
	}
	if o.Error != "" {
		tb.Fatalf("perf driver %s %d: %s", p, i, o.Error)
	}
	return o
}

func perfGate() bool { return os.Getenv("FAULTLINE_PERF_GATE") == "1" }

// BenchmarkP1 is §8.9 P1 per reference model: 100,000 swarm runs × depth
// 50 on 8 workers, all faults, stop-after 0, no shrinking.
func BenchmarkP1(b *testing.B) {
	bin, names := perfDriverBinary(b)
	for i, name := range names {
		b.Run(name, func(b *testing.B) {
			var o perfOut
			for n := 0; n < b.N; n++ {
				o = measure(b, bin, "p1", i)
			}
			if o.Runs != 100000 {
				b.Fatalf("%d runs completed, want 100000", o.Runs)
			}
			b.ReportMetric(o.MS, "explore-ms")
			b.ReportMetric(o.StatesPerSec, "steps/s")
			b.ReportMetric(float64(o.Runs)/(o.MS/1000), "runs/s")
			if perfGate() && o.MS > p1MaxMS {
				b.Errorf("P1 %s: %.0f ms, target ≤ %d ms", name, o.MS, p1MaxMS)
			}
		})
	}
}

// BenchmarkP3 is §8.9 P3: shrinking the first swarm counterexample (seed
// 1, length ≤ 50) of each buggy reference model.
func BenchmarkP3(b *testing.B) {
	bin, names := perfDriverBinary(b)
	for i, name := range names {
		if !strings.HasSuffix(name, "/buggy") {
			continue
		}
		b.Run(name, func(b *testing.B) {
			var o perfOut
			for n := 0; n < b.N; n++ {
				o = measure(b, bin, "p3", i)
			}
			b.ReportMetric(o.MS, "shrink-ms")
			b.ReportMetric(float64(o.OriginalLen), "original-len")
			b.ReportMetric(float64(o.ShrunkLen), "shrunk-len")
			if perfGate() && o.MS > p3MaxMS {
				b.Errorf("P3 %s: %.1f ms, target ≤ %d ms", name, o.MS, p3MaxMS)
			}
		})
	}
}

// BenchmarkP4 is §8.9 P4: exhaustive exploration on one worker.
func BenchmarkP4(b *testing.B) {
	bin, names := perfDriverBinary(b)
	for i, name := range names {
		b.Run(name, func(b *testing.B) {
			var o perfOut
			for n := 0; n < b.N; n++ {
				o = measure(b, bin, "p4", i)
			}
			b.ReportMetric(o.StatesPerSec, "states/s")
			b.ReportMetric(float64(o.States), "states")
			b.ReportMetric(o.MS, "explore-ms")
			if perfGate() && o.StatesPerSec < p4MinStatesPerS {
				b.Errorf("P4 %s: %.0f states/s, target ≥ %d", name, o.StatesPerSec, p4MinStatesPerS)
			}
		})
	}
}

// perfBaseline is testdata/perf-baseline.json.
type perfBaseline struct {
	Note     string                       `json:"note"`
	Machine  string                       `json:"machine"`
	OS       string                       `json:"os"`
	Go       string                       `json:"go"`
	Measured string                       `json:"measured"`
	Models   map[string]perfBaselineEntry `json:"models"`
}

type perfBaselineEntry struct {
	P1MS           float64 `json:"p1_ms"`
	P3MS           float64 `json:"p3_ms,omitempty"`
	P4StatesPerSec float64 `json:"p4_states_per_sec"`
}

const baselinePath = "../../testdata/perf-baseline.json"

// TestPerfRegression measures P1, P3, and P4 once per reference model and
// fails on a > 3× regression against testdata/perf-baseline.json (PLAN.md
// Phase 9). FAULTLINE_PERF_UPDATE=1 rewrites the baseline from this
// machine's measurements instead.
func TestPerfRegression(t *testing.T) {
	if testing.Short() {
		t.Skip("runs 100k-run explorations")
	}
	bin, names := perfDriverBinary(t)
	got := map[string]perfBaselineEntry{}
	for i, name := range names {
		e := perfBaselineEntry{P1MS: measure(t, bin, "p1", i).MS, P4StatesPerSec: measure(t, bin, "p4", i).StatesPerSec}
		if strings.HasSuffix(name, "/buggy") {
			e.P3MS = measure(t, bin, "p3", i).MS
		}
		got[name] = e
		t.Logf("%-28s P1 %8.1f ms  P3 %7.2f ms  P4 %10.0f states/s", name, e.P1MS, e.P3MS, e.P4StatesPerSec)
	}
	if os.Getenv("FAULTLINE_PERF_UPDATE") == "1" {
		writeBaseline(t, got)
		return
	}
	data, err := os.ReadFile(baselinePath)
	if err != nil {
		t.Fatalf("%v (create it with FAULTLINE_PERF_UPDATE=1)", err)
	}
	var base perfBaseline
	if err := json.Unmarshal(data, &base); err != nil {
		t.Fatalf("%s: %v", baselinePath, err)
	}
	for _, v := range regressions(base.Models, got) {
		t.Error(v)
	}
}

// regressions compares measurements with a baseline: times may grow and
// throughput may shrink by at most regressionFactor.
func regressions(base, got map[string]perfBaselineEntry) []string {
	var out []string
	slow := func(name, what string, b, g float64) {
		if b <= 0 {
			return
		}
		if max(g, regressionFloorMS) > regressionFactor*max(b, regressionFloorMS) {
			out = append(out, fmt.Sprintf("%s %s: %.1f ms vs baseline %.1f ms (> %.0f× slower)", name, what, g, b, regressionFactor))
		}
	}
	for _, name := range sortedKeys(got) {
		g := got[name]
		b, ok := base[name]
		if !ok {
			out = append(out, fmt.Sprintf("%s: no baseline entry (update with FAULTLINE_PERF_UPDATE=1)", name))
			continue
		}
		slow(name, "P1", b.P1MS, g.P1MS)
		slow(name, "P3", b.P3MS, g.P3MS)
		if b.P4StatesPerSec > 0 && g.P4StatesPerSec*regressionFactor < b.P4StatesPerSec {
			out = append(out, fmt.Sprintf("%s P4: %.0f states/s vs baseline %.0f (> %.0f× slower)", name, g.P4StatesPerSec, b.P4StatesPerSec, regressionFactor))
		}
	}
	return out
}

func TestRegressionsCheck(t *testing.T) {
	base := map[string]perfBaselineEntry{"m/buggy": {P1MS: 1000, P3MS: 5, P4StatesPerSec: 300000}}
	if v := regressions(base, map[string]perfBaselineEntry{"m/buggy": {P1MS: 2900, P3MS: 290, P4StatesPerSec: 100001}}); len(v) != 0 {
		t.Errorf("within 3× (P3 under the floor) reported: %v", v)
	}
	v := regressions(base, map[string]perfBaselineEntry{"m/buggy": {P1MS: 3100, P3MS: 301, P4StatesPerSec: 99999}, "n/fixed": {}})
	if len(v) != 4 {
		t.Errorf("violations = %v, want P1, P3, P4, and the missing entry", v)
	}
}

func sortedKeys(m map[string]perfBaselineEntry) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	for i := 1; i < len(ks); i++ {
		for j := i; j > 0 && ks[j] < ks[j-1]; j-- {
			ks[j], ks[j-1] = ks[j-1], ks[j]
		}
	}
	return ks
}

func writeBaseline(t *testing.T, got map[string]perfBaselineEntry) {
	t.Helper()
	goVer, err := exec.Command("go", "version").Output()
	if err != nil {
		t.Fatal(err)
	}
	b := perfBaseline{
		Note:     "In-process driver measurements from internal/acceptance/perf_test.go (TestPerfRegression); CI fails on > 3x regression. CLI medians of scripts/perf.sh are in docs/perf.md.",
		Machine:  machineName(),
		OS:       osName(),
		Go:       strings.TrimSpace(string(goVer)),
		Measured: time.Now().UTC().Format("2006-01-02"),
		Models:   got,
	}
	data, err := json.MarshalIndent(b, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(baselinePath, append(data, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Logf("wrote %s", baselinePath)
}

func machineName() string {
	if out, err := exec.Command("sysctl", "-n", "machdep.cpu.brand_string").Output(); err == nil {
		return fmt.Sprintf("%s, %d CPUs", strings.TrimSpace(string(out)), runtime.NumCPU())
	}
	if data, err := os.ReadFile("/proc/cpuinfo"); err == nil {
		for _, l := range strings.Split(string(data), "\n") {
			if k, v, ok := strings.Cut(l, ":"); ok && strings.TrimSpace(k) == "model name" {
				return fmt.Sprintf("%s, %d CPUs", strings.TrimSpace(v), runtime.NumCPU())
			}
		}
	}
	return fmt.Sprintf("unknown %s, %d CPUs", runtime.GOARCH, runtime.NumCPU())
}

func osName() string {
	name, err1 := exec.Command("sw_vers", "-productName").Output()
	ver, err2 := exec.Command("sw_vers", "-productVersion").Output()
	if err := errors.Join(err1, err2); err == nil {
		return strings.TrimSpace(string(name)) + " " + strings.TrimSpace(string(ver)) + " " + runtime.GOARCH
	}
	if out, err := exec.Command("uname", "-sr").Output(); err == nil {
		return strings.TrimSpace(string(out)) + " " + runtime.GOARCH
	}
	return runtime.GOOS + " " + runtime.GOARCH
}
