//go:build e2etest

// Package e2e runs the real faultline binary, built with the e2etest tag,
// against the projects in testdata/e2e. Extraction uses the fake LLM
// provider replaying each case's recorded responses, so the suite needs the
// Go toolchain but no network (SPEC.md §16.3–16.4, PLAN.md Phase 13).
//
//	go test -tags e2etest ./internal/e2e/...
//	go test -tags e2etest ./internal/e2e/... -update   # rewrite goldens
package e2e

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite testdata/e2e/*/expected golden files")

// binary is the faultline executable built once by TestMain.
var binary string

// Small budgets keep the suite fast; the seed makes every verdict fixed.
const (
	seed = "1"
	runs = "2000"
)

func TestMain(m *testing.M) {
	flag.Parse()
	os.Exit(runMain(m))
}

func runMain(m *testing.M) int {
	dir, err := os.MkdirTemp("", "faultline-e2e-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() { _ = os.RemoveAll(dir) }()
	binary = filepath.Join(dir, "faultline")
	root, err := filepath.Abs(filepath.Join("..", ".."))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	cmd := exec.Command("go", "build", "-tags", "e2etest", "-o", binary, "./cmd/faultline")
	cmd.Dir = root
	// Building the binary under test may download its dependencies; the
	// offline guarantee covers the harness builds faultline itself runs,
	// which force GOPROXY=off on their own.
	cmd.Env = append(os.Environ(), "GOWORK=off")
	if out, err := cmd.CombinedOutput(); err != nil {
		fmt.Fprintf(os.Stderr, "build faultline: %v\n%s", err, out)
		return 1
	}
	return m.Run()
}

// expectation is testdata/e2e/<case>/expected/check.json.
type expectation struct {
	ExitCode int    `json:"exit_code"`
	Result   string `json:"result"`
	Twin     string `json:"twin"`
	Repairs  int    `json:"repairs"`
	// Violations maps each expected violated invariant to the longest
	// acceptable shrunk trace.
	Violations map[string]int `json:"violations"`
}

func caseDir(t *testing.T, name string) string {
	t.Helper()
	d, err := filepath.Abs(filepath.Join("..", "..", "testdata", "e2e", name))
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func loadExpectation(t *testing.T, name string) expectation {
	t.Helper()
	var e expectation
	if err := json.Unmarshal(readFile(t, filepath.Join(caseDir(t, name), "expected", "check.json")), &e); err != nil {
		t.Fatalf("expected/check.json: %v", err)
	}
	return e
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// project is one temporary copy of an e2e case.
type project struct {
	dir       string
	responses string // FAULTLINE_FAKE_RESPONSES
}

// newProject copies the case's specs/ into a fresh directory and runs
// `faultline init` there, lowering freeze.min_runs to the test budget.
func newProject(t *testing.T, name string) *project {
	t.Helper()
	src := caseDir(t, name)
	p := &project{dir: t.TempDir(), responses: filepath.Join(src, "responses")}
	if err := os.CopyFS(filepath.Join(p.dir, "specs"), os.DirFS(filepath.Join(src, "specs"))); err != nil {
		t.Fatal(err)
	}
	if _, e, code := p.run(t, "init"); code != 0 {
		t.Fatalf("init: exit %d\n%s", code, e)
	}
	cfgPath := filepath.Join(p.dir, ".faultline", "config.yaml")
	cfg := readFile(t, cfgPath)
	patched := bytes.Replace(cfg, []byte("min_runs: 100000"), []byte("min_runs: "+runs), 1)
	if bytes.Equal(cfg, patched) {
		t.Fatalf("init config has no freeze.min_runs: 100000:\n%s", cfg)
	}
	if err := os.WriteFile(cfgPath, patched, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// env is the process environment with every FAULTLINE_* variable replaced
// by the fake-provider configuration.
func (p *project) env() []string {
	var out []string
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "FAULTLINE_") && !strings.HasPrefix(kv, "NO_COLOR=") {
			out = append(out, kv)
		}
	}
	return append(out,
		"FAULTLINE_LLM_PROVIDER=fake",
		"FAULTLINE_LLM_MODEL=x",
		"FAULTLINE_FAKE_RESPONSES="+p.responses,
	)
}

// run executes the binary in the project dir and returns stdout, stderr,
// and the exit code.
func (p *project) run(t *testing.T, args ...string) (stdout, stderr string, code int) {
	t.Helper()
	cmd := exec.Command(binary, append([]string{"--no-color"}, args...)...)
	cmd.Dir = p.dir
	cmd.Env = p.env()
	var o, e bytes.Buffer
	cmd.Stdout, cmd.Stderr = &o, &e
	err := cmd.Run()
	var ee *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &ee):
		code = ee.ExitCode()
	default:
		t.Fatalf("faultline %v: %v", args, err)
	}
	return o.String(), e.String(), code
}

// runJSON runs a command with --format json and decodes its stdout.
func (p *project) runJSON(t *testing.T, args ...string) (map[string]any, string, int) {
	t.Helper()
	out, e, code := p.run(t, append([]string{"--format", "json"}, args...)...)
	var m map[string]any
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		t.Fatalf("faultline %v: stdout is not JSON (%v), exit %d\n%s\n%s", args, err, code, out, e)
	}
	return m, e, code
}

// path walks nested maps by key.
func path(m any, keys ...string) any {
	for _, k := range keys {
		mm, ok := m.(map[string]any)
		if !ok {
			return nil
		}
		m = mm[k]
	}
	return m
}

func violations(t *testing.T, rep map[string]any) []map[string]any {
	t.Helper()
	raw, _ := rep["violations"].([]any)
	out := make([]map[string]any, 0, len(raw))
	for _, v := range raw {
		vm, ok := v.(map[string]any)
		if !ok {
			t.Fatalf("violation is not an object: %v", v)
		}
		out = append(out, vm)
	}
	return out
}

// checkViolations asserts the report's violations name exactly the
// expected invariants, each shrunk to at most its expected length.
func checkViolations(t *testing.T, what string, rep map[string]any, want map[string]int) {
	t.Helper()
	got := map[string]bool{}
	for _, v := range violations(t, rep) {
		name, _ := v["invariant"].(string)
		got[name] = true
		limit, ok := want[name]
		if !ok {
			t.Errorf("%s: unexpected violation %q", what, name)
			continue
		}
		if l, _ := v["length"].(float64); int(l) < 1 || int(l) > limit {
			t.Errorf("%s: %s trace length %v, want 1..%d", what, name, v["length"], limit)
		}
		if v["minimal"] != true {
			t.Errorf("%s: %s trace not minimal", what, name)
		}
	}
	for name := range want {
		if !got[name] {
			t.Errorf("%s: missing violation %q", what, name)
		}
	}
}

// golden compares a project file with expected/<name>, or rewrites the
// golden under -update.
func golden(t *testing.T, caseName, file string, got []byte) {
	t.Helper()
	g := filepath.Join(caseDir(t, caseName), "expected", filepath.Base(file))
	if *update {
		if err := os.WriteFile(g, got, 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	if want := readFile(t, g); !bytes.Equal(got, want) {
		t.Errorf("%s differs from %s (run with -update to accept)\n--- got\n%s\n--- want\n%s", file, g, got, want)
	}
}

var cases = []string{"transfer_journaled", "transfer_torn", "deposit_duplicate"}

// TestInitCheck is acceptance criterion §16.4(4): from a project with only
// specs/, `faultline init && faultline check` reaches the expected verdict.
func TestInitCheck(t *testing.T) {
	for _, name := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			exp := loadExpectation(t, name)
			p := newProject(t, name)

			rep, e, code := p.runJSON(t, "check", "--seed", seed, "--runs", runs)
			if code != exp.ExitCode {
				t.Fatalf("check: exit %d, want %d\n%s", code, exp.ExitCode, e)
			}
			if rep["command"] != "check" || rep["result"] != exp.Result {
				t.Errorf("check: command %v result %v, want check %s", rep["command"], rep["result"], exp.Result)
			}
			if c, _ := rep["exit_code"].(float64); int(c) != exp.ExitCode {
				t.Errorf("check: report exit_code %v, want %d", rep["exit_code"], exp.ExitCode)
			}
			if n := path(rep, "twin", "name"); n != exp.Twin {
				t.Errorf("check: twin.name %v, want %s", n, exp.Twin)
			}
			if n, _ := path(rep, "stats", "runs_completed").(float64); exp.ExitCode == 0 && n != 2000 {
				t.Errorf("check: runs_completed %v, want %s", n, runs)
			}
			checkViolations(t, "check", rep, exp.Violations)
			if !strings.Contains(e, "extracted ") || !strings.Contains(e, "twin.yaml:") {
				t.Errorf("check: no extraction summary on stderr:\n%s", e)
			}
			if exp.Repairs > 0 && !strings.Contains(e, fmt.Sprintf("after %d repair(s)", exp.Repairs)) {
				t.Errorf("check: stderr does not report %d repair(s):\n%s", exp.Repairs, e)
			}

			// The extracted twin and coverage report match the goldens.
			for _, f := range []string{"twin.yaml", "coverage.json"} {
				golden(t, name, f, readFile(t, filepath.Join(p.dir, ".faultline", f)))
			}

			// The recorded response is a valid IR on its own terms.
			if out, e, code := p.run(t, "validate"); code != 0 {
				t.Fatalf("validate: exit %d\n%s\n%s", code, out, e)
			}

			// With twin.yaml present, check never calls the provider: point
			// it at a directory with no responses and expect the same verdict.
			p.responses = filepath.Join(p.dir, "no-responses")
			rep2, e, code := p.runJSON(t, "check", "--seed", seed, "--runs", runs)
			if code != exp.ExitCode || rep2["result"] != exp.Result {
				t.Fatalf("second check: exit %d result %v\n%s", code, rep2["result"], e)
			}
			if strings.Contains(e, "extracted") {
				t.Errorf("second check extracted again:\n%s", e)
			}

			if exp.ExitCode == 0 {
				passingFollowUp(t, p)
			} else {
				buggyFollowUp(t, p, exp, violations(t, rep))
			}
		})
	}
}

// passingFollowUp freezes a passing twin and checks status reports it fresh.
func passingFollowUp(t *testing.T, p *project) {
	t.Helper()
	if out, e, code := p.run(t, "freeze"); code != 0 {
		t.Fatalf("freeze: exit %d\n%s\n%s", code, out, e)
	}
	if _, err := os.Stat(filepath.Join(p.dir, ".faultline", "faultline.lock")); err != nil {
		t.Fatalf("freeze wrote no lock: %v", err)
	}
	st, e, code := p.runJSON(t, "status")
	if code != 0 || path(st, "freeze", "state") != "fresh" {
		t.Fatalf("status: exit %d freeze %v\n%s", code, st["freeze"], e)
	}
	if path(st, "twin", "valid") != true {
		t.Errorf("status: twin not valid: %v", st["twin"])
	}
	if _, e, code := p.run(t, "status", "--strict"); code != 0 {
		t.Fatalf("status --strict: exit %d\n%s", code, e)
	}
}

// buggyFollowUp replays and re-shrinks every counterexample written to the
// corpus by check.
func buggyFollowUp(t *testing.T, p *project, exp expectation, vs []map[string]any) {
	t.Helper()
	if len(vs) == 0 {
		t.Fatal("no violations to replay")
	}
	for _, v := range vs {
		trace, _ := v["trace_file"].(string)
		if !strings.HasPrefix(trace, ".faultline/corpus/") {
			t.Fatalf("trace_file %q is not in the corpus", trace)
		}
		if _, err := os.Stat(filepath.Join(p.dir, trace)); err != nil {
			t.Fatalf("trace file: %v", err)
		}
		inv := v["invariant"]

		rep, e, code := p.runJSON(t, "replay", trace)
		if code != exp.ExitCode {
			t.Fatalf("replay %s: exit %d, want %d\n%s", trace, code, exp.ExitCode, e)
		}
		if path(rep, "replay", "reproduced") != true || path(rep, "replay", "recorded_violation") != inv || path(rep, "replay", "ir_match") != true {
			t.Errorf("replay %s: %v", trace, rep["replay"])
		}
		if n, _ := path(rep, "replay", "applied").(float64); n != v["length"] {
			t.Errorf("replay %s: applied %v events, trace has %v", trace, n, v["length"])
		}
		if text, e, code := p.run(t, "replay", trace); code != exp.ExitCode || !strings.Contains(text, fmt.Sprint(inv)) {
			t.Errorf("text replay: exit %d\n%s\n%s", code, text, e)
		}

		rep, e, code = p.runJSON(t, "shrink", trace)
		if code != 0 {
			t.Fatalf("shrink %s: exit %d\n%s", trace, code, e)
		}
		if path(rep, "shrink", "input") != trace {
			t.Errorf("shrink: input %v, want %s", path(rep, "shrink", "input"), trace)
		}
		checkViolations(t, "shrink", rep, map[string]int{fmt.Sprint(inv): exp.Violations[fmt.Sprint(inv)]})
	}
}

// --- Determinism (PLAN.md Phase 13 "Additional Determinism Checks") ---

// volatile are the report and lock fields that legitimately differ between
// identical invocations: wall-clock timings and the freeze timestamp.
var volatile = map[string]bool{"duration_ms": true, "runs_per_sec": true, "states_per_sec": true, "frozen_at": true}

// skipped are project paths excluded from the written-file comparison:
// build products (binaries, Go build cache) rather than Faultline output.
func skipped(rel string) bool {
	rel = filepath.ToSlash(rel)
	return strings.HasPrefix(rel, ".faultline/cache/bin/") || strings.Contains(rel, "/gocache/")
}

// yamlVolatile matches the same fields in YAML and in text reports
// ("frozen at:" in `faultline status`).
var yamlVolatile = regexp.MustCompile(`(?m)^(\s*)(frozen_at|frozen at|duration_ms|runs_per_sec|states_per_sec):.*$`)

// normalize replaces the project dir with <DIR> and, for JSON, removes
// volatile fields at any depth.
func normalize(t *testing.T, dir string, data []byte) []byte {
	t.Helper()
	// The resolved path (e.g. /private/var/... on macOS) may contain the
	// unresolved one, so it is replaced first.
	dirs := []string{dir}
	if real, err := filepath.EvalSymlinks(dir); err == nil && real != dir {
		dirs = []string{real, dir}
	}
	for _, d := range dirs {
		data = bytes.ReplaceAll(data, []byte(d), []byte("<DIR>"))
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) > 0 && (trimmed[0] == '{' || trimmed[0] == '[') {
		var docs []any
		dec := json.NewDecoder(bytes.NewReader(trimmed))
		dec.UseNumber()
		ok := true
		for dec.More() {
			var v any
			if err := dec.Decode(&v); err != nil {
				ok = false
				break
			}
			docs = append(docs, strip(v))
		}
		if ok {
			var b bytes.Buffer
			for _, d := range docs {
				out, err := json.MarshalIndent(d, "", "  ")
				if err != nil {
					t.Fatal(err)
				}
				b.Write(out)
				b.WriteByte('\n')
			}
			return b.Bytes()
		}
	}
	return yamlVolatile.ReplaceAll(data, []byte("${1}${2}: <volatile>"))
}

func strip(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			if volatile[k] {
				x[k] = "<volatile>"
				continue
			}
			x[k] = strip(e)
		}
	case []any:
		for i, e := range x {
			x[i] = strip(e)
		}
	}
	return v
}

// snapshot returns every written project file, normalized, by relative path.
func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		if d.IsDir() || skipped(rel) {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		out[filepath.ToSlash(rel)] = string(normalize(t, dir, b))
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// step is one command of a determinism sequence; trace marks commands that
// take the first corpus trace as their argument.
type step struct {
	args  []string
	trace bool
}

func corpusTrace(t *testing.T, dir string) string {
	t.Helper()
	m, err := filepath.Glob(filepath.Join(dir, ".faultline", "corpus", "*.trace.json"))
	if err != nil || len(m) == 0 {
		t.Fatalf("no corpus trace in %s (%v)", dir, err)
	}
	sort.Strings(m)
	rel, _ := filepath.Rel(dir, m[0])
	return filepath.ToSlash(rel)
}

// transcript runs the sequence in a fresh project and returns, per step,
// the exit code and normalized stdout, plus the final file snapshot.
func transcript(t *testing.T, name string, steps []step) ([]string, map[string]string) {
	t.Helper()
	p := newProject(t, name)
	// Extraction is part of setup; its output is compared via the snapshot.
	if _, e, code := p.run(t, "check", "--seed", seed, "--runs", runs); code != 0 && code != 1 {
		t.Fatalf("setup check: exit %d\n%s", code, e)
	}
	var outs []string
	for _, s := range steps {
		args := s.args
		if s.trace {
			args = append(append([]string{}, args...), corpusTrace(t, p.dir))
		}
		out, e, code := p.run(t, args...)
		if code > 1 {
			t.Fatalf("faultline %v: exit %d\n%s\n%s", args, code, out, e)
		}
		outs = append(outs, fmt.Sprintf("$ faultline %s\nexit %d\n%s", strings.Join(args, " "), code, normalize(t, p.dir, []byte(out))))
	}
	return outs, snapshot(t, p.dir)
}

func TestDeterminism(t *testing.T) {
	j := func(a ...string) []string { return append([]string{"--format", "json"}, a...) }
	run := j("run", "--seed", seed, "--runs", runs)
	sequences := map[string][]step{
		"transfer_journaled": {
			{args: j("validate")}, {args: []string{"validate"}},
			{args: j("compile")},
			{args: run},
			{args: j("freeze")},
			{args: j("status")}, {args: []string{"status"}},
			{args: j("explain", "Conservation")}, {args: []string{"explain", "Transfer"}},
		},
		"deposit_duplicate": {
			{args: j("validate")},
			{args: j("compile")},
			{args: run},
			{args: j("replay"), trace: true}, {args: []string{"replay"}, trace: true},
			{args: j("shrink"), trace: true}, {args: []string{"shrink"}, trace: true},
			{args: j("status")},
			{args: j("explain", "AtMostOnce")}, {args: []string{"explain", "HandleDeposit"}},
		},
	}
	for name, steps := range sequences {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			outA, filesA := transcript(t, name, steps)
			outB, filesB := transcript(t, name, steps)
			for i := range outA {
				if outA[i] != outB[i] {
					t.Errorf("stdout differs between identical runs:\n--- A\n%s\n--- B\n%s", outA[i], outB[i])
				}
			}
			keys := func(m map[string]string) []string {
				var k []string
				for f := range m {
					k = append(k, f)
				}
				sort.Strings(k)
				return k
			}
			if !reflect.DeepEqual(keys(filesA), keys(filesB)) {
				t.Fatalf("written files differ:\nA %v\nB %v", keys(filesA), keys(filesB))
			}
			for _, f := range keys(filesA) {
				if filesA[f] != filesB[f] {
					t.Errorf("%s differs between identical runs:\n--- A\n%s\n--- B\n%s", f, filesA[f], filesB[f])
				}
			}
			for _, must := range []string{".faultline/twin.yaml", ".faultline/coverage.json", "internal/faultlinetwin/twin_gen.go"} {
				if _, ok := filesA[must]; !ok {
					t.Errorf("snapshot is missing %s; files: %v", must, keys(filesA))
				}
			}
		})
	}
}
