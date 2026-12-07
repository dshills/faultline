//go:build unix

package cli

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/dshills/faultline/internal/config"
	"github.com/dshills/faultline/internal/exitcode"
)

// conformProject copies testdata/conform/order_lifecycle into a temporary
// project wired to this repository, then compiles, runs, and freezes it.
// It returns the project dir and the correct and seeded-bug adapter
// binaries.
func conformProject(t *testing.T) (dir, adapter, buggy string) {
	t.Helper()
	root := repoRoot(t)
	src := filepath.Join(root, "testdata", "conform", "order_lifecycle")
	dir = t.TempDir()
	err := filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(src, p)
		if d.IsDir() {
			return os.MkdirAll(filepath.Join(dir, rel), 0o755)
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dir, rel), b, 0o644)
	})
	if err != nil {
		t.Fatal(err)
	}
	gomod := filepath.Join(dir, "go.mod")
	writeFile(t, gomod, bytes.Replace(readFile(t, gomod), []byte("=> ../../.."), []byte("=> "+strconv.Quote(root)), 1))
	writeFile(t, filepath.Join(dir, "go.sum"), readFile(t, filepath.Join(root, "go.sum")))
	writeFile(t, filepath.Join(dir, ".faultline", "config.yaml"), []byte("freeze:\n  min_runs: 200\n"))

	// No lock yet: conform refuses (exit 5).
	if _, e, code := cli(t, nil, nil, "--dir", dir, "conform", "--cmd", "true"); code != exitcode.FreezeState || !strings.Contains(e, "no lock") {
		t.Fatalf("conform before freeze: %d %s", code, e)
	}
	if _, e, code := cli(t, nil, nil, "--dir", dir, "run", "--seed", "1", "--runs", "300", "--depth", "20"); code != 0 {
		t.Fatalf("run: %d %s", code, e)
	}
	if _, e, code := cli(t, nil, nil, "--dir", dir, "freeze"); code != 0 {
		t.Fatalf("freeze: %d %s", code, e)
	}
	bin := t.TempDir()
	adapter, buggy = filepath.Join(bin, "adapter"), filepath.Join(bin, "adapter-buggy")
	for _, b := range []struct {
		out  string
		tags []string
	}{{adapter, nil}, {buggy, []string{"-tags", "buggy"}}} {
		args := append([]string{"build"}, b.tags...)
		cmd := exec.Command("go", append(args, "-o", b.out, "./cmd/adapter")...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GOFLAGS=-mod=mod", "GOPROXY=off", "GOWORK=off")
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("build adapter: %v\n%s", err, out)
		}
	}
	return dir, adapter, buggy
}

func corpusNames(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(filepath.Join(dir, ".faultline", "corpus"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	var out []string
	for _, e := range ents {
		if !strings.HasPrefix(e.Name(), ".") {
			out = append(out, e.Name())
		}
	}
	return out
}

func TestConformCmd(t *testing.T) {
	skipIfShort(t)
	t.Parallel()
	dir, adapter, buggy := conformProject(t)
	schema := reportSchema(t)
	base := []string{"--dir", dir, "--no-color"}
	conform := func(env config.Env, hook func(*App), extra ...string) (string, string, int) {
		return cli(t, env, hook, append(append(append([]string{}, base...), "conform"), extra...)...)
	}

	t.Run("pass", func(t *testing.T) {
		out, e, code := conform(nil, nil, "--cmd", adapter, "--seed", "1", "--runs", "300")
		if code != 0 || !strings.Contains(out, "PASS  conformance: 300 runs") {
			t.Fatalf("%d\n%s\n%s", code, out, e)
		}
		out, _, code = cli(t, nil, nil, "--dir", dir, "--format", "json", "conform", "--cmd", adapter, "--seed", "1", "--runs", "50")
		if code != 0 {
			t.Fatalf("json exit %d", code)
		}
		r := assertSchema(t, schema, out)
		if r["result"] != "pass" || r["command"] != "conform" {
			t.Fatalf("report %v", r)
		}
	})

	t.Run("seeded divergence", func(t *testing.T) {
		out, e, code := conform(nil, nil, "--format", "json", "--cmd", buggy, "--seed", "1", "--runs", "300")
		if code != exitcode.Violation {
			t.Fatalf("%d\n%s\n%s", code, out, e)
		}
		r := assertSchema(t, schema, out)
		sec := r["conform"].(map[string]any)
		tf, _ := sec["trace_file"].(string)
		if !strings.HasPrefix(tf, ".faultline/corpus/divergence-") {
			t.Fatalf("trace_file %q", tf)
		}
		d := sec["session"].(map[string]any)["divergence"].(map[string]any)
		if d["path"] != "captured" || d["length"].(float64) != 3 || d["minimal"] != true {
			t.Fatalf("divergence %v", d)
		}
		// The divergence is replayed from the corpus first next time.
		out, _, code = conform(nil, nil, "--cmd", buggy, "--seed", "2", "--runs", "10")
		if code != exitcode.Violation || !strings.Contains(out, "corpus trace divergence-") || !strings.Contains(out, "✗ captured: twin false, implementation true") {
			t.Fatalf("second divergence run: %d\n%s", code, out)
		}
		// run ignores divergence traces (§11.2).
		out, _, code = cli(t, nil, nil, "--dir", dir, "--format", "json", "run", "--seed", "1", "--runs", "50", "--depth", "10")
		if code != 0 || strings.Contains(out, `"corpus"`) {
			t.Fatalf("run replayed a divergence trace: %d\n%s", code, out)
		}
		// The correct implementation passes the corpus trace.
		out, _, code = conform(nil, nil, "--cmd", adapter, "--seed", "2", "--runs", "10")
		if code != 0 || !strings.Contains(out, "Corpus     1 pass") {
			t.Fatalf("corpus replay: %d\n%s", code, out)
		}
	})

	for _, tc := range []struct {
		mode, want string
	}{
		{"hang", "adapter timeout in apply"},
		{"exit", "adapter error in apply"},
		{"badproto", "adapter error in hello"},
	} {
		t.Run("adapter "+tc.mode, func(t *testing.T) {
			start := time.Now()
			out, e, code := conform(config.Env{"FAULTLINE_ADAPTER_MODE": tc.mode}, nil, "--cmd", adapter, "--seed", "1", "--runs", "5", "--step-timeout", "300ms")
			if code != exitcode.Violation || !strings.Contains(out, tc.want) {
				t.Fatalf("%d\n%s\n%s", code, out, e)
			}
			// hang ignores SIGTERM: 300ms timeout + 1s grace, then SIGKILL.
			if el := time.Since(start); el > 5*time.Second {
				t.Fatalf("took %s", el)
			}
		})
	}

	t.Run("interrupt", func(t *testing.T) {
		pidfile := filepath.Join(t.TempDir(), "pids")
		hook := func(a *App) {
			a.NotifyContext = func(parent context.Context) (context.Context, context.CancelFunc) {
				ctx, cancel := context.WithCancel(parent)
				go func() {
					// Interrupt once the adapter (and its child) are running.
					for i := 0; i < 100; i++ {
						if b, err := os.ReadFile(pidfile); err == nil && bytes.HasSuffix(b, []byte("\n")) {
							break
						}
						time.Sleep(50 * time.Millisecond)
					}
					time.Sleep(300 * time.Millisecond)
					cancel()
				}()
				return ctx, cancel
			}
		}
		env := config.Env{"FAULTLINE_ADAPTER_MODE": "spawn", "FAULTLINE_ADAPTER_PIDFILE": pidfile}
		start := time.Now()
		out, e, code := conform(env, hook, "--quiet", "--cmd", adapter, "--seed", "1", "--runs", "100000000")
		el := time.Since(start)
		if code != exitcode.Violation || !strings.Contains(out, "INTERRUPTED") {
			t.Fatalf("%d\n%s\n%s", code, out, e)
		}
		if el > 10*time.Second {
			t.Fatalf("interrupt took %s", el)
		}
		fields := strings.Fields(string(readFile(t, pidfile)))
		if len(fields) != 2 {
			t.Fatalf("pidfile %q", fields)
		}
		for _, f := range fields {
			pid, _ := strconv.Atoi(f)
			gone := false
			for i := 0; i < 40 && !gone; i++ {
				gone = syscall.Kill(pid, 0) != nil
				if !gone {
					time.Sleep(50 * time.Millisecond)
				}
			}
			if !gone {
				_ = syscall.Kill(pid, syscall.SIGKILL)
				t.Errorf("process %d survived the interrupt", pid)
			}
		}
	})

	t.Run("stale lock", func(t *testing.T) {
		tw := filepath.Join(dir, ".faultline", "twin.yaml")
		writeFile(t, tw, bytes.Replace(readFile(t, tw), []byte("capacity: 2"), []byte("capacity: 3"), 1))
		if _, e, code := conform(nil, nil, "--cmd", adapter); code != exitcode.FreezeState || !strings.Contains(e, "stale: twin changed") {
			t.Fatalf("%d %s", code, e)
		}
	})
}

func TestConformGoTest(t *testing.T) {
	skipIfShort(t)
	t.Parallel()
	dir, _, buggy := conformProject(t)
	schema := reportSchema(t)
	gt := func(env config.Env, extra ...string) (string, string, int) {
		return cli(t, env, nil, append([]string{"--dir", dir, "--no-color", "conform"}, extra...)...)
	}

	t.Run("pass", func(t *testing.T) {
		out, e, code := gt(nil, "--go-test", "TestConformance")
		if code != 0 || !strings.Contains(out, "PASS  conformance via go test") || !strings.Contains(out, "pass           example.com/orderlifecycle/impl TestConformance") {
			t.Fatalf("%d\n%s\n%s", code, out, e)
		}
		out, _, code = cli(t, nil, nil, "--dir", dir, "--format", "json", "conform", "--go-test", "TestConformance", "--runs", "5")
		if code != 0 {
			t.Fatalf("json exit %d", code)
		}
		r := assertSchema(t, schema, out)
		if w := r["warnings"].([]any); len(w) != 1 || !strings.Contains(w[0].(string), "--runs has no effect") {
			t.Fatalf("warnings %v", w)
		}
	})

	t.Run("no test matched", func(t *testing.T) {
		if out, e, code := gt(nil, "--go-test", "TestNoSuchThing"); code != exitcode.External || !strings.Contains(out, "no test matched") {
			t.Fatalf("%d\n%s\n%s", code, out, e)
		}
	})

	t.Run("unrelated failure", func(t *testing.T) {
		out, e, code := gt(config.Env{"ORDERS_UNRELATED_FAIL": "1"}, "--go-test", "TestConformance|TestUnrelated")
		if code != exitcode.External || !strings.Contains(out, "TestUnrelated (no FAULTLINE-RESULT line)") {
			t.Fatalf("%d\n%s\n%s", code, out, e)
		}
	})

	t.Run("build failure", func(t *testing.T) {
		broken := filepath.Join(dir, "impl", "broken_test.go")
		writeFile(t, broken, []byte("package orders_test\n\nfunc broken( {\n"))
		defer func() { _ = os.Remove(broken) }()
		if out, e, code := gt(nil, "--go-test", "TestConformance"); code != exitcode.External {
			t.Fatalf("%d\n%s\n%s", code, out, e)
		}
	})

	t.Run("seeded divergence matches subprocess adapter", func(t *testing.T) {
		off := filepath.Join(dir, "impl", "bug_off.go")
		orig := readFile(t, off)
		writeFile(t, off, []byte("package orders\n\nconst seededBug = true\n"))
		defer writeFile(t, off, orig)
		out, e, code := gt(nil, "--go-test", "TestConformance")
		if code != exitcode.Violation || !strings.Contains(out, "divergence     example.com/orderlifecycle/impl TestConformance") {
			t.Fatalf("%d\n%s\n%s", code, out, e)
		}
		goTrace := corpusNames(t, dir)
		if len(goTrace) != 1 || !strings.HasPrefix(goTrace[0], "divergence-") {
			t.Fatalf("corpus after go test: %v", goTrace)
		}
		// The subprocess adapter with the same seed and options finds the
		// identical shrunk divergence (same corpus ID).
		if err := os.RemoveAll(filepath.Join(dir, ".faultline", "corpus")); err != nil {
			t.Fatal(err)
		}
		if _, e, code := gt(nil, "--cmd", buggy, "--seed", "1", "--runs", "300", "--depth", "30"); code != exitcode.Violation {
			t.Fatalf("cmd: %d %s", code, e)
		}
		if cmdTrace := corpusNames(t, dir); len(cmdTrace) != 1 || cmdTrace[0] != goTrace[0] {
			t.Fatalf("go test wrote %v, subprocess adapter wrote %v", goTrace, cmdTrace)
		}
	})
}
