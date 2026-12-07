package build

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"

	"github.com/dshills/faultline/internal/exitcode"
)

// MinGoMinor is the minimum supported Go toolchain: go1.<MinGoMinor>.
const MinGoMinor = 23

// Toolchain is a detected Go toolchain.
type Toolchain struct {
	Path    string // absolute path of the go binary
	Version string // full `go version` output, trimmed (part of the cache key)
	Minor   int
}

var goVersionRE = regexp.MustCompile(`go version go1\.(\d+)(?:\.\d+)?\S* `)

// DetectToolchain finds the go binary: $FAULTLINE_GO if set, else `go` on
// PATH (resolved with lookPath). It returns an exit-4 error naming the
// required version when none is found or it is too old (§10.2).
func DetectToolchain(ctx context.Context, getenv func(string) string, lookPath func(string) (string, error)) (Toolchain, error) {
	need := fmt.Sprintf("Go toolchain >= go1.%d", MinGoMinor)
	bin := getenv("FAULTLINE_GO")
	if bin == "" {
		p, err := lookPath("go")
		if err != nil {
			return Toolchain{}, exitcode.Errorf(exitcode.Model, "no go toolchain found on PATH (set FAULTLINE_GO); faultline requires %s", need)
		}
		bin = p
	}
	if p, err := exec.LookPath(bin); err == nil {
		bin = p
	}
	if abs, err := filepath.Abs(bin); err == nil {
		bin = abs
	}
	cmd := exec.CommandContext(ctx, bin, "version")
	// Probe with the same toolchain selection the build uses.
	cmd.Env = append(os.Environ(), "GOTOOLCHAIN=local", "GOWORK=off")
	var outb bytes.Buffer
	cmd.Stdout = &outb
	if err := cmd.Run(); err != nil {
		return Toolchain{}, exitcode.Errorf(exitcode.Model, "run %s version: %v; faultline requires %s", bin, err, need)
	}
	v := string(bytes.TrimSpace(outb.Bytes()))
	m := goVersionRE.FindStringSubmatch(v + " ")
	if m == nil {
		return Toolchain{}, exitcode.Errorf(exitcode.Model, "cannot parse %q; faultline requires %s", v, need)
	}
	minor, _ := strconv.Atoi(m[1])
	if minor < MinGoMinor {
		return Toolchain{}, exitcode.Errorf(exitcode.Model, "found %s; faultline requires %s", v, need)
	}
	return Toolchain{Path: bin, Version: v, Minor: minor}, nil
}
