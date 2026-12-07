//go:build acceptance

package acceptance

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/dshills/faultline/internal/codegen"
	"github.com/dshills/faultline/internal/expr"
	"github.com/dshills/faultline/internal/ir"
)

// expectedLen is the §16.2 expected minimal counterexample length.
var expectedLen = map[string]int{
	"lost_update":       4,
	"torn_transfer":     1,
	"double_apply":      4,
	"stale_leader":      6,
	"cache_after_crash": 5,
	"order_lifecycle":   6,
}

// The driver runs, per twin: exhaustive BFS (shortest counterexample, or
// a complete pass), then swarm with §16.2 defaults on master seeds 1..10,
// shrinking every violation found.
const driver = `package main

import (
	"encoding/json"
	"os"
	"strconv"

	"github.com/dshills/faultline/twinrt"
	"github.com/dshills/faultline/twinrt/explore"
	"github.com/dshills/faultline/twinrt/shrink"
%s)

type swarmOut struct {
	Seed       uint64 ` + "`json:\"seed\"`" + `
	Result     string ` + "`json:\"result\"`" + `
	Violation  string ` + "`json:\"violation,omitempty\"`" + `
	RawLen     int    ` + "`json:\"raw_len,omitempty\"`" + `
	ShrunkLen  int    ` + "`json:\"shrunk_len,omitempty\"`" + `
	Minimal    bool   ` + "`json:\"minimal,omitempty\"`" + `
	Error      string ` + "`json:\"error,omitempty\"`" + `
	Runs       int    ` + "`json:\"runs\"`" + `
	Trace      []string ` + "`json:\"trace,omitempty\"`" + `
}

type out struct {
	Name          string     ` + "`json:\"name\"`" + `
	ExResult      string     ` + "`json:\"ex_result\"`" + `
	ExComplete    bool       ` + "`json:\"ex_complete\"`" + `
	ExStates      int64      ` + "`json:\"ex_states\"`" + `
	ExViolation   string     ` + "`json:\"ex_violation,omitempty\"`" + `
	ExLen         int        ` + "`json:\"ex_len,omitempty\"`" + `
	ExTrace       []string   ` + "`json:\"ex_trace,omitempty\"`" + `
	ExError       string     ` + "`json:\"ex_error,omitempty\"`" + `
	Swarm         []swarmOut ` + "`json:\"swarm\"`" + `
}

func main() {
	runs, _ := strconv.Atoi(os.Getenv("ACC_RUNS"))
	exDepth, _ := strconv.Atoi(os.Getenv("ACC_EX_DEPTH"))
	seeds, _ := strconv.Atoi(os.Getenv("ACC_SEEDS"))
	twins := []struct {
		name string
		mk   func() twinrt.Model
	}{
%s	}
	var res []out
	for _, tw := range twins {
		o := out{Name: tw.name}
		ex := explore.Run(tw.mk, explore.Options{Mode: explore.ModeExhaustive, Seed: 1, Depth: exDepth, Workers: 4, MaxStates: 5000000})
		o.ExResult, o.ExError, o.ExStates = string(ex.Result), ex.Error, ex.Stats.StatesChecked
		o.ExComplete = ex.Complete != nil && *ex.Complete
		if len(ex.Violations) > 0 {
			v := ex.Violations[0]
			o.ExViolation, o.ExLen = v.Invariant, len(v.Trace)
			for _, e := range v.Trace {
				o.ExTrace = append(o.ExTrace, e.String())
			}
		}
		for seed := 1; seed <= seeds; seed++ {
			rep := explore.Run(tw.mk, explore.Options{Mode: explore.ModeSwarm, Seed: uint64(seed), Runs: runs, Depth: 50, Workers: 8, StopAfter: 1, FaultRate: explore.DefaultFaultRate})
			s := swarmOut{Seed: uint64(seed), Result: string(rep.Result), Error: rep.Error, Runs: rep.Stats.RunsCompleted}
			if len(rep.Violations) > 0 {
				v := rep.Violations[0]
				s.Violation, s.RawLen = v.Invariant, len(v.Trace)
				m := tw.mk()
				sr, err := shrink.Shrink(m, twinrt.Trace{Violation: v.Invariant, Events: v.Trace}, shrink.Options{})
				if err != nil {
					s.Error = err.Error()
				} else {
						s.ShrunkLen, s.Minimal = sr.ShrunkLen, sr.Minimal
					for _, e := range sr.Trace.Events {
						s.Trace = append(s.Trace, e.String())
					}
				}
			}
			o.Swarm = append(o.Swarm, s)
		}
		res = append(res, o)
	}
	_ = json.NewEncoder(os.Stdout).Encode(res)
}
`

type swarmOut struct {
	Seed      uint64   `json:"seed"`
	Result    string   `json:"result"`
	Violation string   `json:"violation"`
	RawLen    int      `json:"raw_len"`
	ShrunkLen int      `json:"shrunk_len"`
	Minimal   bool     `json:"minimal"`
	Error     string   `json:"error"`
	Runs      int      `json:"runs"`
	Trace     []string `json:"trace"`
}

type driverOut struct {
	Name        string     `json:"name"`
	ExResult    string     `json:"ex_result"`
	ExComplete  bool       `json:"ex_complete"`
	ExStates    int64      `json:"ex_states"`
	ExViolation string     `json:"ex_violation"`
	ExLen       int        `json:"ex_len"`
	ExTrace     []string   `json:"ex_trace"`
	ExError     string     `json:"ex_error"`
	Swarm       []swarmOut `json:"swarm"`
}

func envInt(name string, def int) int {
	if v, err := strconv.Atoi(os.Getenv(name)); err == nil && v > 0 {
		return v
	}
	return def
}

// TestReferenceModels is the §16.2 acceptance test: every buggy model is
// caught on master seeds 1..10 with a shrunk counterexample no longer than
// the expected length, and every fixed model passes. ACC_RUNS (default
// 100000), ACC_SEEDS (default 10) and ACC_EX_DEPTH (default 12) scale it.
func TestReferenceModels(t *testing.T) {
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	mod := "module acceptancetest\n\ngo 1.23\n\nrequire github.com/dshills/faultline v0.0.0\n\nreplace github.com/dshills/faultline => " + strconv.Quote(root) + "\n"
	write(t, filepath.Join(dir, "go.mod"), []byte(mod))

	var imports, entries strings.Builder
	n := 0
	for _, model := range sortedModels() {
		for _, variant := range []string{"buggy", "fixed"} {
			path := filepath.Join(root, "testdata", "models", model, variant+".twin.yaml")
			tw, err := ir.Load(path)
			if err != nil {
				t.Fatal(err)
			}
			c, ds := expr.Check(tw)
			if expr.HasErrors(ds) {
				t.Fatalf("%s: check errors: %v", path, ds)
			}
			r, err := codegen.Generate(tw, c, codegen.Options{Version: "acceptance"})
			if err != nil {
				t.Fatalf("%s: %v", path, err)
			}
			pkg := fmt.Sprintf("twins/t%d", n)
			if _, err := codegen.WriteFiles(filepath.Join(dir, filepath.FromSlash(pkg)), r); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintf(&imports, "\tt%d \"acceptancetest/%s\"\n", n, pkg)
			fmt.Fprintf(&entries, "\t\t{%q, t%d.New},\n", model+"/"+variant, n)
			n++
		}
	}
	write(t, filepath.Join(dir, "cmd", "acc", "main.go"), []byte(fmt.Sprintf(driver, imports.String(), entries.String())))

	cmd := exec.Command("go", "run", "./cmd/acc")
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOPROXY=off", "GOWORK=off", "CGO_ENABLED=0",
		fmt.Sprintf("ACC_RUNS=%d", envInt("ACC_RUNS", 100000)),
		fmt.Sprintf("ACC_SEEDS=%d", envInt("ACC_SEEDS", 10)),
		fmt.Sprintf("ACC_EX_DEPTH=%d", envInt("ACC_EX_DEPTH", 12)))
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("driver: %v\n%s", err, stderr.String())
	}
	var res []driverOut
	if err := json.Unmarshal(stdout.Bytes(), &res); err != nil {
		t.Fatalf("driver output: %v\n%s", err, stdout.String())
	}
	for _, r := range res {
		model, variant, _ := strings.Cut(r.Name, "/")
		want := expectedLen[model]
		t.Logf("%s: exhaustive %s (complete=%v, %d states) %s len %d %v", r.Name, r.ExResult, r.ExComplete, r.ExStates, r.ExViolation, r.ExLen, r.ExTrace)
		if r.ExError != "" {
			t.Errorf("%s: exhaustive error: %s", r.Name, r.ExError)
		}
		switch variant {
		case "buggy":
			if r.ExViolation == "" {
				t.Errorf("%s: exhaustive search found no violation", r.Name)
			} else if r.ExLen != want {
				t.Errorf("%s: shortest counterexample has %d events, §16.2 expects %d", r.Name, r.ExLen, want)
			}
		case "fixed":
			if r.ExViolation != "" {
				t.Errorf("%s: exhaustive search found %s in %d events: %v", r.Name, r.ExViolation, r.ExLen, r.ExTrace)
			}
			// A pass only counts when every reachable state within the depth
			// was visited.
			if !r.ExComplete {
				t.Errorf("%s: exhaustive search incomplete (%s, %d states)", r.Name, r.ExResult, r.ExStates)
			}
		}
		for _, s := range r.Swarm {
			t.Logf("  seed %d: %s %s raw %d shrunk %d minimal %v (%d runs) %s %v", s.Seed, s.Result, s.Violation, s.RawLen, s.ShrunkLen, s.Minimal, s.Runs, s.Error, s.Trace)
			switch {
			case s.Error != "":
				t.Errorf("%s seed %d: %s", r.Name, s.Seed, s.Error)
			case variant == "buggy" && s.Violation == "":
				t.Errorf("%s seed %d: swarm found no violation", r.Name, s.Seed)
			case variant == "buggy" && (s.ShrunkLen > want || !s.Minimal):
				t.Errorf("%s seed %d: shrunk to %d (minimal=%v), want ≤ %d and minimal", r.Name, s.Seed, s.ShrunkLen, s.Minimal, want)
			case variant == "fixed" && s.Violation != "":
				t.Errorf("%s seed %d: swarm found %s", r.Name, s.Seed, s.Violation)
			case variant == "fixed" && s.Result != "pass":
				t.Errorf("%s seed %d: swarm result %s after %d runs, want pass", r.Name, s.Seed, s.Result, s.Runs)
			}
		}
	}
}

func sortedModels() []string {
	ms := make([]string, 0, len(expectedLen))
	for m := range expectedLen {
		ms = append(ms, m)
	}
	// sort.Strings without importing sort in two files.
	for i := 1; i < len(ms); i++ {
		for j := i; j > 0 && ms[j] < ms[j-1]; j-- {
			ms[j], ms[j-1] = ms[j-1], ms[j]
		}
	}
	return ms
}

func write(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}
