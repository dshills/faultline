package conformance

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/dshills/faultline/twinrt"
	"github.com/dshills/faultline/twinrt/conform"
)

// Adapter drives the implementation under test (SPEC.md §12.3). Every call
// receives a context with an Options.StepTimeout deadline; cancellation is
// cooperative, so implementations must return promptly when it is done.
// Event routing: action events go to Apply (with Choices cleared: the
// implementation makes its own choices), crash and restart to Crash and
// Restart, global_crash to GlobalCrash.
type Adapter interface {
	Reset(ctx context.Context) error                                  // fresh system, initial state
	Apply(ctx context.Context, e twinrt.Event) (*twinrt.Value, error) // perform action; return value if declared
	Crash(ctx context.Context, inst twinrt.InstanceRef) error
	Restart(ctx context.Context, inst twinrt.InstanceRef) error
	GlobalCrash(ctx context.Context) error // crash everything; volatile shared state lost
	Observe(ctx context.Context) (twinrt.Observation, error)
}

// Options controls Run. Zero values select the defaults.
type Options struct {
	Runs        int                // default 2000
	Depth       int                // default 30
	Seed        uint64             // 0 = random, always logged
	FaultRate   float64            // default 0.05
	Unsupported []twinrt.EventType // event types the adapter cannot perform
	CorpusDir   string             // "" means ".faultline/corpus" relative to the module root
	NoCorpus    bool               // true disables corpus replay
	StepTimeout time.Duration      // default 5s
	// IRSHA256 identifies the twin's IR in trace files. "" uses the
	// model's IRSHA256() method if it has one, else "unknown".
	IRSHA256 string
}

// ResultPrefix starts the machine-readable line Run logs for every call.
const ResultPrefix = "FAULTLINE-RESULT "

// ResultLine is the JSON object logged after ResultPrefix. Result is one of
// "pass", "divergence", "adapter_error", "twin_failure".
type ResultLine struct {
	Result              string  `json:"result"`
	TraceFile           *string `json:"trace_file"`
	Seed                uint64  `json:"seed"`
	RunsCompleted       int     `json:"runs_completed"`
	CapabilityExhausted int     `json:"capability_exhausted"`
	Message             string  `json:"message,omitempty"`
}

// Run differential-tests the implementation behind a against model m
// (SPEC.md §12.4): corpus traces first, then opts.Runs random runs. It
// logs a FAULTLINE-RESULT line via t.Log and marks t failed for any result
// other than pass. Divergence and twin-failure traces are written to the
// corpus directory.
//
// If an adapter call does not return within StepTimeout, Run records an
// adapter error and returns without waiting for it; no further adapter
// method (including Reset) is called, and the goroutine running the call
// is abandoned.
func Run(t testing.TB, m twinrt.Model, a Adapter, opts Options) {
	t.Helper()
	seed := opts.Seed
	if seed == 0 {
		seed = randomSeed()
	}
	t.Logf("faultline conformance: twin %s, seed %d", m.Name(), seed)
	schema := m.Describe()
	twin := twinrt.TraceTwin{Name: m.Name(), IRSHA256: irSHA(m, opts.IRSHA256)}
	dir := opts.CorpusDir
	if dir == "" {
		dir = defaultCorpusDir()
	}
	copts := conform.Options{
		Runs: opts.Runs, Depth: opts.Depth, Seed: seed, FaultRate: opts.FaultRate,
		Unsupported: opts.Unsupported, StepTimeout: opts.StepTimeout, Twin: twin,
	}
	if !opts.NoCorpus {
		copts.Corpus = loadCorpus(t, dir, &schema)
	}

	rep, err := conform.Run(context.Background(), m, a, copts)
	line := ResultLine{Seed: seed}
	if err != nil {
		// Apply rejected an enabled event, or invalid options: the twin (or
		// the call) is wrong, not the implementation.
		line.Result = string(conform.ResultTwinFailure)
		line.Message = err.Error()
		logResult(t, line)
		t.Errorf("faultline conformance: %v", err)
		return
	}
	line.Result = string(rep.Result)
	line.RunsCompleted = rep.RunsCompleted
	line.CapabilityExhausted = rep.CapabilityExhausted
	for _, c := range rep.Corpus {
		if c.Disposition != conform.DispositionPass {
			t.Logf("faultline conformance: corpus trace %s: %s", c.ID, c.Disposition)
		}
	}
	if rep.CapabilityExhausted > 0 {
		t.Logf("faultline conformance: %d runs ended early: only unsupported events were enabled (capability_exhausted)", rep.CapabilityExhausted)
	}

	var summary string
	var trace *twinrt.Trace
	switch rep.Result {
	case conform.ResultPass:
		logResult(t, line)
		return
	case conform.ResultDivergence:
		trace = &rep.Divergence.Trace
		summary = divergenceSummary(rep.Divergence)
	case conform.ResultTwinFailure:
		trace = &rep.TwinFailure.Trace
		summary = fmt.Sprintf("twin failure: %s (%s) after %d events: the frozen twin is wrong, not the implementation", rep.TwinFailure.Violation.Name, rep.TwinFailure.Violation.Kind, len(rep.TwinFailure.Trace.Events))
	case conform.ResultAdapterError:
		ae := rep.AdapterError
		summary = fmt.Sprintf("adapter error in %s (run %d, after %d events): %s", ae.Op, ae.Run, ae.Step, ae.Message)
		line.Message = ae.Message
	default:
		// interrupted: not produced with a background context, but map it
		// to an adapter error so the line stays within the §12.3 enum.
		line.Result = string(conform.ResultAdapterError)
		summary = "conformance session interrupted"
		line.Message = summary
	}
	if rep.Result == conform.ResultDivergence && rep.AdapterError != nil {
		summary += fmt.Sprintf("\n(shrinking stopped: adapter error in %s: %s)", rep.AdapterError.Op, rep.AdapterError.Message)
	}
	if trace != nil {
		path, err := writeTrace(dir, *trace)
		if err != nil {
			t.Errorf("faultline conformance: writing trace: %v", err)
		} else {
			line.TraceFile = &path
			summary += "\ntrace: " + path
		}
	}
	logResult(t, line)
	t.Errorf("faultline conformance (seed %d): %s", seed, summary)
}

func logResult(t testing.TB, line ResultLine) {
	t.Helper()
	b, err := json.Marshal(line)
	if err != nil {
		b = []byte(`{"result":"adapter_error","trace_file":null}`)
	}
	t.Log(ResultPrefix + string(b))
}

func divergenceSummary(d *conform.Divergence) string {
	var b strings.Builder
	where := fmt.Sprintf("run %d", d.Run)
	if d.CorpusID != "" {
		where = "corpus trace " + d.CorpusID
	}
	if d.Step == 0 {
		fmt.Fprintf(&b, "divergence in the initial state (%s) on %s", where, d.Path)
	} else {
		fmt.Fprintf(&b, "divergence on %s at step %d of %s (shrunk to %d events)", d.Path, d.Step, where, d.Length)
	}
	for i, ev := range d.Trace.Events {
		fmt.Fprintf(&b, "\n  %d  %s", i+1, ev.String())
	}
	for i, ex := range d.Expected {
		if len(d.Expected) > 1 {
			fmt.Fprintf(&b, "\n  twin outcome %d:", i+1)
		}
		for _, df := range ex.Diff {
			fmt.Fprintf(&b, "\n    %s: expected %s, actual %s", df.Path, valueString(df.Expected), valueString(df.Actual))
		}
	}
	return b.String()
}

func valueString(v *twinrt.Value) string {
	if v == nil {
		return "(absent)"
	}
	return v.String()
}

func randomSeed() uint64 {
	var b [8]byte
	for {
		if _, err := rand.Read(b[:]); err != nil {
			return uint64(time.Now().UnixNano()) | 1
		}
		if s := binary.LittleEndian.Uint64(b[:]); s != 0 {
			return s
		}
	}
}

func irSHA(m twinrt.Model, opt string) string {
	if opt != "" {
		return opt
	}
	if h, ok := m.(interface{ IRSHA256() string }); ok && h.IRSHA256() != "" {
		return h.IRSHA256()
	}
	return "unknown"
}

// defaultCorpusDir returns .faultline/corpus under the nearest directory
// containing go.mod (the module root), or under the working directory.
func defaultCorpusDir() string {
	const rel = ".faultline/corpus"
	wd, err := os.Getwd()
	if err != nil {
		return rel
	}
	for d := wd; ; {
		if fi, err := os.Stat(filepath.Join(d, "go.mod")); err == nil && !fi.IsDir() {
			return filepath.Join(d, filepath.FromSlash(rel))
		}
		parent := filepath.Dir(d)
		if parent == d {
			return filepath.Join(wd, filepath.FromSlash(rel))
		}
		d = parent
	}
}

const traceSuffix = ".trace.json"

// loadCorpus reads every trace in dir, sorted by file name. Traces that do
// not parse against the schema are logged as obsolete and skipped (§11.2).
func loadCorpus(t testing.TB, dir string, s *twinrt.Schema) []conform.CorpusTrace {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		// Replaying the corpus is part of the procedure (§12.4); silently
		// skipping it would let a regression pass.
		t.Fatalf("faultline conformance: read corpus %s: %v", dir, err)
		return nil
	}
	var names []string
	for _, e := range ents {
		if e.Type().IsRegular() && strings.HasSuffix(e.Name(), traceSuffix) {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	var out []conform.CorpusTrace
	for _, name := range names {
		id := strings.TrimSuffix(name, traceSuffix)
		data, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Logf("faultline conformance: corpus trace %s unreadable: %v", id, err)
			continue
		}
		tr, err := twinrt.UnmarshalTrace(s, data)
		if err != nil {
			t.Logf("faultline conformance: corpus trace %s: obsolete (%v)", id, err)
			continue
		}
		out = append(out, conform.CorpusTrace{ID: id, Trace: tr})
	}
	return out
}

// writeTrace stores tr as <id>.trace.json in dir unless it already exists,
// and returns its path.
func writeTrace(dir string, tr twinrt.Trace) (string, error) {
	id, err := twinrt.TraceID(tr)
	if err != nil {
		return "", err
	}
	path := filepath.Join(dir, id+traceSuffix)
	if _, err := os.Stat(path); err == nil {
		return path, nil
	}
	b, err := twinrt.MarshalTraceIndent(tr)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	tmp, err := os.CreateTemp(dir, ".trace-*")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.Remove(tmp.Name()) }()
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return "", err
	}
	if err := tmp.Close(); err != nil {
		return "", err
	}
	if err := os.Chmod(tmp.Name(), 0o644); err != nil {
		return "", err
	}
	if err := os.Link(tmp.Name(), path); err != nil && !errors.Is(err, fs.ErrExist) {
		return "", err
	}
	return path, nil
}
