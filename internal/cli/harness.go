package cli

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/dshills/faultline/internal/exitcode"
	"github.com/dshills/faultline/internal/version"
)

// harnessKillDelay is how long the CLI waits after forwarding SIGTERM to
// the harness before killing it (PLAN.md Phase 12).
const harnessKillDelay = 3 * time.Second

// errInterrupted marks a command stopped by SIGINT/SIGTERM.
var errInterrupted = errors.New("interrupted")

// notifyContext returns a context cancelled by SIGINT/SIGTERM. Tests
// replace it via App.NotifyContext to simulate an interrupt.
func (a *App) notifyContext(parent context.Context) (context.Context, context.CancelFunc) {
	if parent == nil {
		parent = context.Background()
	}
	if a.NotifyContext != nil {
		return a.NotifyContext(parent)
	}
	return signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
}

// harnessRun describes one harness invocation.
type harnessRun struct {
	Binary  string
	Options any
	// Progress receives each {"progress":…} record.
	Progress func(json.RawMessage)
	// PassStderr streams the harness's stderr (the adapter's, in conform
	// mode) to the CLI's stderr.
	PassStderr bool
}

// runHarness executes the harness with an options file and returns its
// single report record. Cancelling ctx forwards SIGTERM to the harness and
// kills it after harnessKillDelay. A harness that exits without a report
// (a Go panic, a crash) is an internal error (exit 6).
func (a *App) runHarness(ctx context.Context, h harnessRun) (json.RawMessage, error) {
	opts, err := json.Marshal(h.Options)
	if err != nil {
		return nil, internalErr(fmt.Errorf("encode harness options: %w", err))
	}
	f, err := os.CreateTemp("", "faultline-options-*.json")
	if err != nil {
		return nil, exitcode.Wrap(exitcode.IO, fmt.Errorf("write harness options: %w", err))
	}
	optsPath := f.Name()
	defer func() { _ = os.Remove(optsPath) }()
	if _, err := f.Write(opts); err != nil {
		_ = f.Close()
		return nil, exitcode.Wrap(exitcode.IO, fmt.Errorf("write harness options %s: %w", optsPath, err))
	}
	if err := f.Close(); err != nil {
		return nil, exitcode.Wrap(exitcode.IO, fmt.Errorf("write harness options %s: %w", optsPath, err))
	}

	cmd := exec.CommandContext(ctx, h.Binary, optsPath)
	cmd.Dir = a.Layout.Root
	cmd.Env = a.environ()
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = harnessKillDelay
	// stdout goes through an io.Pipe rather than StdoutPipe so that
	// WaitDelay can close it: a descendant (the adapter) that keeps the
	// descriptor open must not block the scan forever.
	pr, pw := io.Pipe()
	cmd.Stdout = pw
	stderr := &tailBuffer{max: 64 << 10}
	if h.PassStderr {
		cmd.Stderr = io.MultiWriter(a.Stderr, stderr)
	} else {
		cmd.Stderr = stderr
	}
	if err := cmd.Start(); err != nil {
		return nil, internalErr(fmt.Errorf("start harness %s: %w", h.Binary, err))
	}
	var (
		report  json.RawMessage
		reports int
		bad     error
	)
	scanned := make(chan struct{})
	var adapterPID atomic.Int64
	go func() {
		defer close(scanned)
		defer func() { _ = pr.Close() }()
		reports, report, bad = scanHarness(pr, h.Progress, func(pid int) { adapterPID.Store(int64(pid)) })
	}()
	waitErr := cmd.Wait()
	_ = pw.Close()
	<-scanned
	if pid := adapterPID.Load(); pid > 0 && (ctx.Err() != nil || waitErr != nil) {
		// Interrupted, crashed, or failed: the harness may have exited
		// without stopping its adapter, which runs in its own process
		// group. Stopping an already-gone group is harmless.
		killProcessGroup(int(pid))
	}
	if ctx.Err() != nil && reports == 0 {
		return nil, exitcode.Wrap(exitcode.Violation, errInterrupted)
	}
	switch {
	case bad != nil:
	case reports == 0 && waitErr != nil:
		bad = fmt.Errorf("harness exited without a report: %w", waitErr)
	case reports == 0:
		bad = errors.New("harness exited without a report")
	case reports > 1:
		bad = fmt.Errorf("harness wrote %d report records", reports)
	case waitErr != nil && ctx.Err() == nil && !harnessExitOK(waitErr):
		// Exit 1 is conform mode's failure status (§5.4); anything else
		// after a report (a panic, a signal) means the report may be cut off.
		bad = fmt.Errorf("harness failed after writing its report: %w", waitErr)
	}
	if bad != nil {
		if tail := strings.TrimSpace(stderr.String()); tail != "" {
			bad = fmt.Errorf("%w\nharness stderr:\n%s", bad, tail)
		}
		return nil, internalErr(bad)
	}
	var e struct {
		Error string `json:"error"`
	}
	// Harness-level failures (bad options) are reported as a bare error
	// object; mode reports carry "error" only inside their sections.
	if json.Unmarshal(report, &e) == nil && e.Error != "" && isBareError(report) {
		return nil, internalErr(fmt.Errorf("harness: %s", e.Error))
	}
	return report, nil
}

// isBareError reports whether a report object has only an "error" key.
func isBareError(raw json.RawMessage) bool {
	var m map[string]json.RawMessage
	return json.Unmarshal(raw, &m) == nil && len(m) == 1 && m["error"] != nil
}

// internalErr is an exit-6 error naming the version (§5.4).
func internalErr(err error) error {
	return exitcode.Errorf(exitcode.Internal, "internal error (faultline %s): %w", version.Version, err)
}

// tailBuffer keeps the last max bytes written.
type tailBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
	max int
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf.Write(p)
	if over := t.buf.Len() - t.max; over > 0 {
		t.buf.Next(over)
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.buf.String()
}

func truncateStr(s string, n int) string {
	if len(s) > n {
		return s[:n] + "..."
	}
	return s
}

// emitJSON writes v as indented JSON to --out or stdout.
func (a *App) emitJSON(v any) error {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return internalErr(err)
	}
	return a.emit(buf.Bytes())
}

// progressPrinter renders harness progress records on stderr at most once
// per second (unless --quiet).
type progressPrinter struct {
	a    *App
	last time.Time
	f    func(json.RawMessage) string
}

func (p *progressPrinter) record(raw json.RawMessage) {
	if p.a.G.Quiet {
		return
	}
	now := time.Now()
	if now.Sub(p.last) < time.Second {
		return
	}
	p.last = now
	if s := p.f(raw); s != "" {
		_, _ = fmt.Fprintf(p.a.Stderr, "progress: %s\n", s)
	}
}

// scanHarness reads the harness's JSONL output: it passes each progress
// record to progress and returns the report records seen. The stream is
// always read to EOF, so the harness never blocks writing to it.
func scanHarness(r io.Reader, progress func(json.RawMessage), adapter func(pid int)) (reports int, report json.RawMessage, bad error) {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), 1<<30)
	for sc.Scan() {
		var rec struct {
			Progress json.RawMessage `json:"progress"`
			Report   json.RawMessage `json:"report"`
			Adapter  *struct {
				PID int `json:"pid"`
			} `json:"adapter"`
		}
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			if bad == nil {
				bad = fmt.Errorf("malformed harness output line %q: %w", truncateStr(sc.Text(), 200), err)
			}
			continue
		}
		switch {
		case rec.Adapter != nil:
			if rec.Adapter.PID > 0 {
				adapter(rec.Adapter.PID)
			}
		case rec.Report != nil:
			reports++
			report = append(json.RawMessage(nil), rec.Report...)
		case rec.Progress != nil && progress != nil:
			progress(rec.Progress)
		}
	}
	if err := sc.Err(); err != nil {
		if bad == nil {
			bad = fmt.Errorf("read harness output: %w", err)
		}
		_, _ = io.Copy(io.Discard, r)
	}
	return reports, report, bad
}

// harnessExitOK reports whether waitErr is an exit status the harness
// protocol allows after a report: 1 (conformance failure).
func harnessExitOK(waitErr error) bool {
	var ee *exec.ExitError
	return errors.As(waitErr, &ee) && ee.ExitCode() == 1
}
