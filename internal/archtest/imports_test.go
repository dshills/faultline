package archtest

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os/exec"
	"testing"
)

func TestCheckerFixtures(t *testing.T) {
	ok := []Package{
		{ImportPath: "fmt", Standard: true},
		{ImportPath: Module + "/twinrt"},
		{ImportPath: Module + "/twinrt/internal/xxh3"},
		{ImportPath: Module + "/conformance"},
	}
	if v := CheckRuntimeDeps(ok); len(v) != 0 {
		t.Fatalf("allowed fixture rejected: %v", v)
	}
	external := append(clone(ok), Package{ImportPath: "github.com/spf13/cobra"})
	if v := CheckRuntimeDeps(external); len(v) != 1 {
		t.Fatalf("external module not rejected: %v", v)
	}
	cliInternal := append(clone(ok), Package{ImportPath: Module + "/internal/config"})
	if v := CheckRuntimeDeps(cliInternal); len(v) != 1 {
		t.Fatalf("CLI internal not rejected: %v", v)
	}
}

func TestRuntimeDependencies(t *testing.T) {
	cmd := exec.Command("go", "list", "-deps", "-json", Module+"/twinrt/...", Module+"/conformance")
	cmd.Dir = "../.."
	out, err := cmd.Output()
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			t.Fatalf("go list: %v\n%s", err, ee.Stderr)
		}
		t.Fatal(err)
	}
	dec := json.NewDecoder(bytes.NewReader(out))
	var deps []Package
	for {
		var p Package
		if err := dec.Decode(&p); errors.Is(err, io.EOF) {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		deps = append(deps, p)
	}
	if len(deps) == 0 {
		t.Fatal("no packages listed")
	}
	for _, v := range CheckRuntimeDeps(deps) {
		t.Error(v)
	}
}

func clone(p []Package) []Package { return append([]Package(nil), p...) }
