package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/dshills/faultline/internal/config"
	"github.com/dshills/faultline/internal/exitcode"
	"github.com/dshills/faultline/internal/llm"
	"github.com/dshills/faultline/schemas"
)

// The tests in this file run the real pipeline: codegen, a harness build
// with the local go toolchain, and the harness subprocess.

func skipIfShort(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("builds and runs the harness")
	}
}

func repoRoot(t *testing.T) string {
	t.Helper()
	r, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func writeFile(t *testing.T, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, path string) []byte {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// modelProject creates a project from testdata/models/<model>/<variant>
// with the model's SPEC.md as specs/SPEC.md and a small freeze.min_runs.
func modelProject(t *testing.T, model, variant string) string {
	t.Helper()
	src := filepath.Join(repoRoot(t), "testdata", "models", model)
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "specs", "SPEC.md"), readFile(t, filepath.Join(src, "SPEC.md")))
	twin := strings.Replace(string(readFile(t, filepath.Join(src, variant+".twin.yaml"))), "path: SPEC.md", "path: specs/SPEC.md", 1)
	writeFile(t, filepath.Join(dir, ".faultline", "twin.yaml"), []byte(twin))
	writeFile(t, filepath.Join(dir, ".faultline", "config.yaml"), []byte("freeze:\n  min_runs: 300\n"))
	return dir
}

// cli runs the CLI with an optional App hook and returns stdout, stderr
// (with the returned error appended), and the exit code.
func cli(t *testing.T, env config.Env, hook func(*App), args ...string) (string, string, int) {
	t.Helper()
	var out, errb bytes.Buffer
	if env == nil {
		env = config.Env{}
	}
	a := NewApp(&out, &errb, env)
	if hook != nil {
		hook(a)
	}
	err := a.Execute(args)
	if err != nil {
		errb.WriteString(err.Error())
	}
	return out.String(), errb.String(), exitcode.FromError(err)
}

func reportSchema(t *testing.T) *jsonschema.Schema {
	t.Helper()
	c := jsonschema.NewCompiler()
	const base = "https://github.com/dshills/faultline/schemas/"
	for name, data := range map[string][]byte{base + "report.schema.json": schemas.Report, base + "trace.schema.json": schemas.Trace} {
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
		if err != nil {
			t.Fatal(err)
		}
		if err := c.AddResource(name, doc); err != nil {
			t.Fatal(err)
		}
	}
	s, err := c.Compile(base + "report.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func assertSchema(t *testing.T, s *jsonschema.Schema, data string) map[string]any {
	t.Helper()
	v, err := jsonschema.UnmarshalJSON(strings.NewReader(data))
	if err != nil {
		t.Fatalf("report is not JSON: %v\n%s", err, data)
	}
	if err := s.Validate(v); err != nil {
		t.Fatalf("report does not validate: %v\n%s", err, data)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(data), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

var replayLine = regexp.MustCompile(`faultline replay (\S+)`)

func TestRunReplayShrink(t *testing.T) {
	skipIfShort(t)
	t.Parallel()
	dir := modelProject(t, "order_lifecycle", "buggy")
	schema := reportSchema(t)
	run := []string{"--dir", dir, "--no-color", "run", "--seed", "1", "--runs", "2000", "--depth", "30"}

	out, e, code := cli(t, nil, nil, run...)
	if code != exitcode.Violation {
		t.Fatalf("buggy run: exit %d\n%s\n%s", code, out, e)
	}
	for _, want := range []string{
		"FAIL  invariant NoShipWithoutPayment violated after 6 events (shrunk from",
		"  0  (init)", "warehouse#0  Ship()", "status: pending → shipped",
		"✗ NoShipWithoutPayment", "Invariant  NoShipWithoutPayment   SPEC.md:31-32",
		"Actions    Confirm SPEC.md:11-12", "Minimal    yes", "Replay     faultline replay .faultline/corpus/",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("text report lacks %q:\n%s", want, out)
		}
	}
	m := replayLine.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("no replay line:\n%s", out)
	}
	trace := m[1]
	if _, err := os.Stat(filepath.Join(dir, trace)); err != nil {
		t.Fatalf("corpus trace: %v", err)
	}
	lr := readFile(t, filepath.Join(dir, ".faultline", "cache", "last-run.json"))
	if !bytes.Contains(lr, []byte(`"generated_sha256"`)) || !bytes.Contains(lr, []byte(`"result": "fail"`)) {
		t.Fatalf("last-run.json: %s", lr)
	}

	// JSON report validates; the second run reuses the cached harness and
	// replays the corpus trace (which still fails).
	out, e, code = cli(t, nil, nil, append([]string{"--format", "json", "--verbose"}, run...)...)
	if code != exitcode.Violation {
		t.Fatalf("json run: exit %d\n%s", code, e)
	}
	if !strings.Contains(e, "cached=true") {
		t.Errorf("second run did not hit the harness cache:\n%s", e)
	}
	rep := assertSchema(t, schema, out)
	if rep["exit_code"].(float64) != 1 || rep["result"] != "fail" {
		t.Errorf("report %v %v", rep["exit_code"], rep["result"])
	}
	vs := rep["violations"].([]any)
	v := vs[0].(map[string]any)
	if v["trace_file"] != trace || v["minimal"] != true || len(v["steps"].([]any)) != 6 {
		t.Errorf("violation %v", v)
	}
	corpusSec := rep["corpus"].([]any)
	if len(corpusSec) != 1 || corpusSec[0].(map[string]any)["disposition"] != "fail" {
		t.Errorf("corpus %v", corpusSec)
	}

	t.Run("replay reproduces", func(t *testing.T) {
		out, e, code := cli(t, nil, nil, "--dir", dir, "replay", trace)
		if code != exitcode.Violation || !strings.Contains(out, "reproduced after 6 events, as recorded") {
			t.Fatalf("exit %d\n%s\n%s", code, out, e)
		}
		out, _, code = cli(t, nil, nil, "--dir", dir, "--format", "json", "replay", "--full", trace)
		if code != exitcode.Violation {
			t.Fatalf("json replay exit %d", code)
		}
		r := assertSchema(t, schema, out)
		if r["command"] != "replay" || r["replay"].(map[string]any)["reproduced"] != true {
			t.Fatalf("replay report %v", r["replay"])
		}
	})

	var tr map[string]any
	if err := json.Unmarshal(readFile(t, filepath.Join(dir, trace)), &tr); err != nil {
		t.Fatal(err)
	}
	events := tr["events"].([]any)
	variant := func(name string, f func(map[string]any)) string {
		c := map[string]any{}
		for k, v := range tr {
			c[k] = v
		}
		f(c)
		b, _ := json.MarshalIndent(c, "", "  ")
		p := filepath.Join(t.TempDir(), name)
		writeFile(t, p, b)
		return p
	}

	t.Run("replay without the failure", func(t *testing.T) {
		p := variant("short.json", func(c map[string]any) { c["events"] = events[:5] })
		out, e, code := cli(t, nil, nil, "--dir", dir, "replay", p)
		if code != 0 || !strings.Contains(out, "PASS  trace completed without the recorded failure (NoShipWithoutPayment)") {
			t.Fatalf("exit %d\n%s\n%s", code, out, e)
		}
	})

	t.Run("replay disabled event", func(t *testing.T) {
		p := variant("disabled.json", func(c map[string]any) { c["events"] = events[1:] })
		out, e, code := cli(t, nil, nil, "--dir", dir, "replay", p)
		if code != exitcode.Model || !strings.Contains(out, "STOPPED  event 1 is not enabled") || !strings.Contains(out, "status = pending") {
			t.Fatalf("exit %d\n%s\n%s", code, out, e)
		}
	})

	t.Run("replay IR mismatch warns", func(t *testing.T) {
		p := variant("other-ir.json", func(c map[string]any) {
			c["twin"] = map[string]any{"name": "order_lifecycle", "ir_sha256": strings.Repeat("ab", 32)}
		})
		out, e, code := cli(t, nil, nil, "--dir", dir, "replay", p)
		if code != exitcode.Violation || !strings.Contains(e, "warning: trace was recorded against ir abababababab") {
			t.Fatalf("exit %d\n%s\n%s", code, out, e)
		}
	})

	t.Run("shrink", func(t *testing.T) {
		// An unshrunk counterexample from --no-shrink re-shrinks to 6.
		pdir := modelProject(t, "order_lifecycle", "buggy")
		out, e, code := cli(t, nil, nil, "--dir", pdir, "--no-color", "run", "--seed", "1", "--runs", "2000", "--depth", "30", "--no-shrink")
		if code != exitcode.Violation || !strings.Contains(out, "Minimal    no") {
			t.Fatalf("no-shrink run: %d\n%s\n%s", code, out, e)
		}
		raw := replayLine.FindStringSubmatch(out)[1]
		out, e, code = cli(t, nil, nil, "--dir", pdir, "--no-color", "shrink", raw)
		if code != 0 || !strings.Contains(out, "violated after 6 events (shrunk from") || !strings.Contains(out, "shrunk from "+raw) {
			t.Fatalf("shrink: %d\n%s\n%s", code, out, e)
		}
		shrunk := replayLine.FindStringSubmatch(out)[1]
		if shrunk == raw {
			t.Fatal("shrink did not write a new trace")
		}
		out, _, code = cli(t, nil, nil, "--dir", pdir, "--format", "json", "shrink", raw)
		if code != 0 {
			t.Fatalf("json shrink exit %d", code)
		}
		assertSchema(t, schema, out)

		// A trace that does not reproduce: exit 4, nothing written.
		before, _ := os.ReadDir(filepath.Join(pdir, ".faultline", "corpus"))
		p := variant("short.json", func(c map[string]any) { c["events"] = events[:5] })
		_, e, code = cli(t, nil, nil, "--dir", pdir, "shrink", p)
		if code != exitcode.Model || !strings.Contains(e, "nothing written") {
			t.Fatalf("shrink non-reproducing: %d %s", code, e)
		}
		after, _ := os.ReadDir(filepath.Join(pdir, ".faultline", "corpus"))
		if len(after) != len(before) {
			t.Fatalf("shrink wrote files: %d -> %d", len(before), len(after))
		}
	})
}

func TestRunFixedFreezeStatus(t *testing.T) {
	skipIfShort(t)
	t.Parallel()
	dir := modelProject(t, "order_lifecycle", "fixed")
	schema := reportSchema(t)

	// Freeze before any run: condition 2.
	if _, e, code := cli(t, nil, nil, "--dir", dir, "freeze"); code != exitcode.FreezeState || !strings.Contains(e, "condition 2") {
		t.Fatalf("freeze without run: %d %s", code, e)
	}
	// Too few runs for freeze.min_runs (300).
	if _, e, code := cli(t, nil, nil, "--dir", dir, "run", "--seed", "3", "--runs", "100", "--depth", "20"); code != 0 {
		t.Fatalf("short run: %d %s", code, e)
	}
	if _, e, code := cli(t, nil, nil, "--dir", dir, "freeze"); code != exitcode.FreezeState || !strings.Contains(e, "completed 100 runs") {
		t.Fatalf("freeze after short run: %d %s", code, e)
	}

	out, e, code := cli(t, nil, nil, "--dir", dir, "--format", "json", "run", "--seed", "3", "--runs", "400", "--depth", "20")
	if code != 0 {
		t.Fatalf("fixed run: %d %s", code, e)
	}
	rep := assertSchema(t, schema, out)
	if rep["result"] != "pass" || rep["exit_code"].(float64) != 0 {
		t.Fatalf("fixed run report: %v", rep["result"])
	}

	// A hand-edited generated file: condition 3.
	gen := filepath.Join(dir, "internal", "faultlinetwin", "twin_gen.go")
	orig := readFile(t, gen)
	writeFile(t, gen, append(append([]byte{}, orig...), []byte("\n// edited\n")...))
	if _, e, code := cli(t, nil, nil, "--dir", dir, "freeze"); code != exitcode.FreezeState || !strings.Contains(e, "condition 3") {
		t.Fatalf("freeze with edited code: %d %s", code, e)
	}
	writeFile(t, gen, orig)

	// Spec drift: condition 4, unless --accept-drift.
	spec := filepath.Join(dir, "specs", "SPEC.md")
	specOrig := readFile(t, spec)
	writeFile(t, spec, append(append([]byte{}, specOrig...), []byte("\nAppendix.\n")...))
	if _, e, code := cli(t, nil, nil, "--dir", dir, "freeze"); code != exitcode.FreezeState || !strings.Contains(e, "condition 4") {
		t.Fatalf("freeze with drift: %d %s", code, e)
	}
	if out, e, code := cli(t, nil, nil, "--dir", dir, "freeze", "--accept-drift"); code != 0 || !strings.Contains(out, "drift accepted") {
		t.Fatalf("freeze --accept-drift: %d %s %s", code, out, e)
	}
	writeFile(t, spec, specOrig)
	// The lock records the drifted spec, so restoring it is drift again.
	if out, _, code := cli(t, nil, nil, "--dir", dir, "status", "--strict"); code != exitcode.FreezeState || !strings.Contains(out, "stale: documents changed") {
		t.Fatalf("status after restore: %d %s", code, out)
	}

	out, e, code = cli(t, nil, nil, "--dir", dir, "freeze")
	if code != 0 || !strings.Contains(out, "frozen order_lifecycle") {
		t.Fatalf("freeze: %d %s %s", code, out, e)
	}
	lock1 := readFile(t, filepath.Join(dir, ".faultline", "faultline.lock"))
	if !bytes.Contains(lock1, []byte(`"path": "specs/SPEC.md"`)) || !bytes.Contains(lock1, []byte(`"runs": 400`)) {
		t.Fatalf("lock: %s", lock1)
	}
	if out, e, code := cli(t, nil, nil, "--dir", dir, "status", "--strict"); code != 0 || !strings.Contains(out, "freeze:    fresh") {
		t.Fatalf("status after freeze: %d %s %s", code, out, e)
	}
	// Byte-identical across freezes except frozen_at.
	if _, _, code := cli(t, nil, nil, "--dir", dir, "freeze"); code != 0 {
		t.Fatal("second freeze")
	}
	lock2 := readFile(t, filepath.Join(dir, ".faultline", "faultline.lock"))
	strip := regexp.MustCompile(`"frozen_at": "[^"]*"`)
	if !bytes.Equal(strip.ReplaceAll(lock1, nil), strip.ReplaceAll(lock2, nil)) {
		t.Fatalf("locks differ:\n%s\n%s", lock1, lock2)
	}
}

func TestFreezeRefusesFailingRun(t *testing.T) {
	skipIfShort(t)
	t.Parallel()
	dir := modelProject(t, "order_lifecycle", "buggy")
	if _, _, code := cli(t, nil, nil, "--dir", dir, "run", "--seed", "1", "--runs", "2000", "--depth", "30", "--no-shrink"); code != exitcode.Violation {
		t.Fatalf("buggy run exit %d", code)
	}
	if _, e, code := cli(t, nil, nil, "--dir", dir, "freeze"); code != exitcode.FreezeState || !strings.Contains(e, "did not pass") {
		t.Fatalf("freeze: %d %s", code, e)
	}
	// A changed twin invalidates the last run.
	tw := filepath.Join(dir, ".faultline", "twin.yaml")
	writeFile(t, tw, bytes.Replace(readFile(t, tw), []byte("capacity: 2"), []byte("capacity: 3"), 1))
	if _, e, code := cli(t, nil, nil, "--dir", dir, "freeze"); code != exitcode.FreezeState || !strings.Contains(e, "different twin") {
		t.Fatalf("freeze after edit: %d %s", code, e)
	}
}

func TestCorpusWriteFailureKeepsViolationExit(t *testing.T) {
	skipIfShort(t)
	t.Parallel()
	dir := modelProject(t, "order_lifecycle", "buggy")
	// A file where the corpus directory should be.
	writeFile(t, filepath.Join(dir, ".faultline", "corpus"), []byte("x"))
	out, e, code := cli(t, nil, nil, "--dir", dir, "run", "--seed", "1", "--runs", "2000", "--depth", "30")
	if code != exitcode.Violation || !strings.Contains(e, "write corpus trace") || !strings.Contains(out, "FAIL") {
		t.Fatalf("exit %d\n%s\n%s", code, out, e)
	}
}

// countingTransport fails and counts every HTTP request.
type countingTransport struct{ n atomic.Int64 }

func (c *countingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	c.n.Add(1)
	return nil, http.ErrHandlerTimeout
}

func TestCheckWithExistingTwinMakesNoHTTPRequests(t *testing.T) {
	skipIfShort(t)
	ct := &countingTransport{}
	old := http.DefaultTransport
	http.DefaultTransport = ct
	defer func() { http.DefaultTransport = old }()
	dir := modelProject(t, "order_lifecycle", "fixed")
	providerCalls := 0
	hook := func(a *App) {
		a.NewProvider = func(string, string) (llm.Provider, error) {
			providerCalls++
			return nil, exitcode.Errorf(exitcode.Extraction, "no provider in this test")
		}
	}
	env := config.Env{"ANTHROPIC_API_KEY": "sk-invalid", "FAULTLINE_LLM_MODEL": "m"}
	out, e, code := cli(t, env, hook, "--dir", dir, "check", "--seed", "2", "--runs", "200", "--depth", "20")
	if code != 0 || !strings.Contains(out, "PASS") {
		t.Fatalf("check: %d\n%s\n%s", code, out, e)
	}
	if ct.n.Load() != 0 || providerCalls != 0 {
		t.Fatalf("check made %d HTTP request(s) and %d provider construction(s)", ct.n.Load(), providerCalls)
	}
	// Without twin.yaml, check extracts (and here fails with exit 3).
	if err := os.Remove(filepath.Join(dir, ".faultline", "twin.yaml")); err != nil {
		t.Fatal(err)
	}
	if _, e, code := cli(t, env, hook, "--dir", dir, "check"); code != exitcode.Extraction || providerCalls != 1 {
		t.Fatalf("check without twin: %d (%d provider calls) %s", code, providerCalls, e)
	}
}

func TestExploreUsageErrors(t *testing.T) {
	dir := t.TempDir()
	for _, args := range [][]string{
		{"run", "--mode", "bogus"},
		{"run", "--faults", "restart"},
		{"run", "--faults", "crash,bogus"},
		{"run", "--fault-rate", "2"},
		{"run", "--runs", "-1"},
		{"check", "--max-states", "0"},
		{"conform"},
		{"conform", "--cmd", "x", "--go-test", "y"},
		{"conform", "--cmd", "'unterminated"},
		{"conform", "--cmd", "x", "--step-timeout", "-1s"},
	} {
		if _, e, code := cli(t, nil, nil, append([]string{"--dir", dir}, args...)...); code != exitcode.Usage {
			t.Errorf("%v: exit %d %s", args, code, e)
		}
	}
}

func TestParseFaults(t *testing.T) {
	if f, err := parseFaults("none"); err != nil || f == nil || len(f) != 0 {
		t.Fatalf("none: %v %v", f, err)
	}
	if f, err := parseFaults("drop, crash,drop"); err != nil || strings.Join(f, ",") != "drop,crash" {
		t.Fatalf("list: %v %v", f, err)
	}
}

func TestMissingToolchainIsModelError(t *testing.T) {
	dir := modelProject(t, "order_lifecycle", "fixed")
	_, e, code := cli(t, config.Env{"FAULTLINE_GO": filepath.Join(t.TempDir(), "no-such-go")}, nil, "--dir", dir, "compile")
	if code != exitcode.Model || !strings.Contains(e, "go1.23") {
		t.Fatalf("exit %d %s", code, e)
	}
}

func TestCompileInvalidTwinIsModelError(t *testing.T) {
	dir := modelProject(t, "order_lifecycle", "fixed")
	tw := filepath.Join(dir, ".faultline", "twin.yaml")
	writeFile(t, tw, bytes.Replace(readFile(t, tw), []byte("guard: picked"), []byte("guard: bogus_name"), 1))
	if _, e, code := cli(t, nil, nil, "--dir", dir, "compile"); code != exitcode.Model || !strings.Contains(e, "validation failed") {
		t.Fatalf("exit %d %s", code, e)
	}
}

func TestHarnessCrashIsInternal(t *testing.T) {
	bin := filepath.Join(t.TempDir(), "harness")
	writeFile(t, bin, []byte("#!/bin/sh\necho 'panic: boom' >&2\nexit 2\n"))
	if err := os.Chmod(bin, 0o755); err != nil {
		t.Fatal(err)
	}
	a := NewApp(&bytes.Buffer{}, &bytes.Buffer{}, config.Env{})
	a.Layout.Root = t.TempDir()
	_, err := a.runHarness(context.Background(), harnessRun{Binary: bin, Options: map[string]any{"mode": "explore"}})
	if exitcode.FromError(err) != exitcode.Internal || !strings.Contains(err.Error(), "internal error") || !strings.Contains(err.Error(), "panic: boom") {
		t.Fatalf("err %v", err)
	}
}

func TestCompileJSON(t *testing.T) {
	skipIfShort(t)
	t.Parallel()
	dir := modelProject(t, "order_lifecycle", "fixed")
	out, e, code := cli(t, nil, nil, "--dir", dir, "--format", "json", "compile")
	if code != 0 {
		t.Fatalf("%d %s", code, e)
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(out), &m); err != nil || m["generated"] != "internal/faultlinetwin/twin_gen.go" {
		t.Fatalf("%v %s", err, out)
	}
}
