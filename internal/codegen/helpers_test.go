package codegen

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/dshills/faultline/internal/expr"
	"github.com/dshills/faultline/internal/ir"
)

// generate parses an IR document, checks it, and generates its package.
func generate(t testing.TB, data []byte, format ir.Format) *Result {
	t.Helper()
	tw, err := ir.Parse(data, format)
	if err != nil {
		t.Fatalf("parse IR: %v", err)
	}
	return generateTwin(t, tw)
}

func generateTwin(t testing.TB, tw *ir.Twin) *Result {
	t.Helper()
	c, ds := expr.Check(tw)
	if expr.HasErrors(ds) {
		var b strings.Builder
		for _, d := range ds {
			b.WriteString(d.String() + "\n")
		}
		t.Fatalf("check IR %s:\n%s", tw.Name, b.String())
	}
	r, err := Generate(tw, c, Options{Version: "test"})
	if err != nil {
		t.Fatalf("generate %s: %v", tw.Name, err)
	}
	return r
}

// tempModule creates a throwaway module that resolves the faultline module
// to this repository with a replace directive (§10.2 environment).
func tempModule(t testing.TB) string {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	mod := "module codegentest\n\ngo 1.23\n\nrequire github.com/dshills/faultline v0.0.0\n\nreplace github.com/dshills/faultline => " + strconv.Quote(root) + "\n"
	writeFile(t, filepath.Join(dir, "go.mod"), []byte(mod))
	return dir
}

func writeFile(t testing.TB, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// writePackage writes a generated package into dir/rel.
func writePackage(t testing.TB, dir, rel string, r *Result) {
	t.Helper()
	pdir := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(pdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteFiles(pdir, r); err != nil {
		t.Fatal(err)
	}
}

// goTool runs the go command in dir with the normalized build environment.
func goTool(t testing.TB, dir string, args ...string) []byte {
	t.Helper()
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	env := []string{}
	for _, kv := range os.Environ() {
		switch strings.SplitN(kv, "=", 2)[0] {
		case "GOFLAGS", "GOPROXY", "GOWORK", "GOTOOLCHAIN", "CGO_ENABLED":
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "GOFLAGS=-mod=mod", "GOPROXY=off", "GOWORK=off", "GOTOOLCHAIN=local", "CGO_ENABLED=0")
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("go %s: %v\n%s\n%s", strings.Join(args, " "), err, stderr.String(), stdout.String())
	}
	return stdout.Bytes()
}
