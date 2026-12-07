package build

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func counterInput(t *testing.T) Input {
	t.Helper()
	src, err := os.ReadFile(filepath.Join("testdata", "counter.go.txt"))
	if err != nil {
		t.Fatal(err)
	}
	tc, err := DetectToolchain(context.Background(), os.Getenv, exec.LookPath)
	if err != nil {
		t.Skipf("no toolchain: %v", err)
	}
	dir := t.TempDir()
	return Input{
		Files:     map[string][]byte{GeneratedFile: src},
		BuildDir:  filepath.Join(dir, "build"),
		CacheDir:  filepath.Join(dir, "cache"),
		Environ:   os.Environ(),
		Toolchain: tc,
	}
}

func runHarness(t *testing.T, bin string, opts map[string]any) (progress int, report map[string]any) {
	t.Helper()
	p := filepath.Join(t.TempDir(), "opts.json")
	b, _ := json.Marshal(opts)
	if err := os.WriteFile(p, b, 0o644); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(bin, p)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("harness: %v\n%s", err, stderr.String())
	}
	if stderr.Len() != 0 {
		t.Fatalf("harness wrote to stderr: %s", stderr.String())
	}
	sc := bufio.NewScanner(&stdout)
	sc.Buffer(make([]byte, 1<<20), 1<<26)
	reports := 0
	for sc.Scan() {
		var rec map[string]json.RawMessage
		if err := json.Unmarshal(sc.Bytes(), &rec); err != nil {
			t.Fatalf("bad JSONL line %q: %v", sc.Text(), err)
		}
		if r, ok := rec["report"]; ok {
			reports++
			if err := json.Unmarshal(r, &report); err != nil {
				t.Fatal(err)
			}
		} else if _, ok := rec["progress"]; ok {
			if reports > 0 {
				t.Fatal("progress after report")
			}
			progress++
		}
	}
	if reports != 1 {
		t.Fatalf("%d report records", reports)
	}
	return progress, report
}

func TestBuildAndRunHarness(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a Go binary")
	}
	in := counterInput(t)
	res, err := Build(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if res.Cached {
		t.Fatal("first build reported cached")
	}
	res2, err := Build(context.Background(), in)
	if err != nil || !res2.Cached || res2.Binary != res.Binary {
		t.Fatalf("second build not cached: %+v %v", res2, err)
	}
	_, rep := runHarness(t, res.Binary, map[string]any{
		"mode": "explore", "ir_sha256": "abc",
		"explore": map[string]any{"mode": "random", "seed": 1, "runs": 50, "depth": 10, "workers": 2, "stop_after": 1},
	})
	ex := rep["explore"].(map[string]any)
	if ex["result"] != "fail" {
		t.Fatalf("result %v", ex["result"])
	}
	sh := rep["shrunk"].([]any)[0].(map[string]any)
	if sh["length"].(float64) != 2 || sh["minimal"] != true {
		t.Fatalf("shrunk %v", sh)
	}
	// Replay the shrunk trace in replay mode.
	_, rr := runHarness(t, res.Binary, map[string]any{"mode": "replay", "ir_sha256": "abc", "trace": sh["trace"], "full": true})
	if rr["reproduced"] != true || rr["ir_match"] != true || len(rr["steps"].([]any)) != 2 {
		t.Fatalf("replay %v", rr)
	}
}

func TestEnvNormalization(t *testing.T) {
	env := Env([]string{"GOFLAGS=-mod=vendor", "GOPROXY=https://x", "GOWORK=/w", "GOTOOLCHAIN=auto", "CGO_ENABLED=1", "GOCACHE=/c", "HOME=/h"}, "/cache")
	for _, want := range []string{"GOFLAGS=-mod=mod", "GOPROXY=off", "GOWORK=off", "GOTOOLCHAIN=local", "CGO_ENABLED=0", "GOCACHE=/c", "HOME=/h"} {
		if !slices.Contains(env, want) {
			t.Errorf("missing %s in %v", want, env)
		}
	}
	for _, kv := range env {
		if strings.Contains(kv, "vendor") || strings.Contains(kv, "https://x") || kv == "CGO_ENABLED=1" {
			t.Errorf("inherited %s", kv)
		}
	}
}

func TestKeyChangesWithTemplate(t *testing.T) {
	a := computeRuntimeHash(harnessTemplate)
	b := computeRuntimeHash(harnessTemplate + " ")
	if a == b {
		t.Fatal("template change did not change runtime hash")
	}
	if Key([]byte("x"), "go1") == Key([]byte("y"), "go1") || Key([]byte("x"), "go1") == Key([]byte("x"), "go2") {
		t.Fatal("key ignores inputs")
	}
}

func TestMissingToolchain(t *testing.T) {
	_, err := DetectToolchain(context.Background(), func(string) string { return "" },
		func(string) (string, error) { return "", exec.ErrNotFound })
	if err == nil || !strings.Contains(err.Error(), "go1.23") {
		t.Fatalf("err = %v", err)
	}
}
