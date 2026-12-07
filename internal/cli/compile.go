package cli

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"

	"github.com/spf13/cobra"

	"github.com/dshills/faultline/internal/build"
	"github.com/dshills/faultline/internal/codegen"
	"github.com/dshills/faultline/internal/exitcode"
	"github.com/dshills/faultline/internal/expr"
	"github.com/dshills/faultline/internal/ir"
	"github.com/dshills/faultline/internal/validate"
	"github.com/dshills/faultline/internal/version"
)

func (a *App) compileCmd() *cobra.Command {
	return &cobra.Command{
		Use:   "compile",
		Short: "Validate, generate Go, and build the harness",
		Long: `Validate twin.yaml, generate the Go twin package (codegen.package_dir,
default internal/faultlinetwin), and build the exploration harness with the
local Go toolchain (or $FAULTLINE_GO). twinrt is embedded, so the build
needs no network. Built binaries are cached under .faultline/cache.

Exits 4 on a validation error, codegen failure, or build failure.`,
		Example: `  faultline compile
  faultline compile --format json`,
		Args: cobra.NoArgs,
		RunE: a.run(func(cmd *cobra.Command, _ []string) error {
			c, err := a.compile(cmd.Context())
			if err != nil {
				return err
			}
			return a.emitCompile(c)
		}),
	}
}

// compiled is the result of the compile pipeline: the validated twin, its
// generated source, and the harness binary built from that source.
type compiled struct {
	Twin      *ir.Twin
	IRSHA256  string
	Generated *codegen.Result
	// GeneratedSHA256 is the sha256 of the generated twin_gen.go: the
	// source the harness was built from (§11.1 condition 3).
	GeneratedSHA256 string
	Harness         build.Result
}

// compile runs validate → codegen → harness build (§10). Validation or
// codegen failures and build failures are exit 4; a missing twin.yaml or
// spec is a usage error.
func (a *App) compile(ctx context.Context) (*compiled, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	in, err := a.validationInputs()
	if err != nil {
		return nil, err
	}
	t, err := ir.Load(a.Layout.Twin())
	if err != nil {
		if ds, ok := validate.LoadDiagnostics(err); ok {
			a.printDiagnostics(ds)
			return nil, exitcode.Errorf(exitcode.Model, "%s does not load: %d error(s)", a.Layout.Twin(), len(ds))
		}
		return nil, err
	}
	res := validate.Validate(t, in)
	a.printDiagnostics(res.Diagnostics)
	if res.HasErrors() {
		n := 0
		for _, d := range res.Diagnostics {
			if d.Severity == expr.Error {
				n++
			}
		}
		return nil, exitcode.Errorf(exitcode.Model, "validation failed: %d error(s); run `faultline validate` for details", n)
	}
	irSHA := ir.Hash(t)
	gen, err := a.generate(t, res.Checked, irSHA)
	if err != nil {
		return nil, err
	}
	if w := gen.SizeWarning(); w != nil {
		a.printDiagnostics([]expr.Diagnostic{*w})
	}
	dir := filepath.Dir(a.generatedPath())
	if _, err := codegen.WriteFiles(dir, gen); err != nil {
		if errors.Is(err, codegen.ErrDocPackage) {
			return nil, exitcode.Wrap(exitcode.Model, err)
		}
		return nil, exitcode.Wrap(exitcode.IO, fmt.Errorf("write generated twin in %s: %w", dir, err))
	}
	tc, err := build.DetectToolchain(ctx, a.getenv, exec.LookPath)
	if err != nil {
		return nil, err
	}
	b, err := build.Build(ctx, build.Input{
		Files:     map[string][]byte{codegen.GenFile: gen.Source, codegen.DocFile: gen.Doc},
		BuildDir:  a.Layout.Build(),
		CacheDir:  a.Layout.Cache(),
		Environ:   a.environ(),
		Toolchain: tc,
	})
	if err != nil {
		return nil, err
	}
	a.logger().Debug("harness binary", "path", b.Binary, "key", b.Key, "cached", b.Cached)
	if !a.G.Quiet {
		state := "built"
		if b.Cached {
			state = "cached"
		}
		_, _ = fmt.Fprintf(a.Stderr, "compiled %s (ir %s); harness %s\n", t.Name, short(irSHA), state)
	}
	return &compiled{Twin: t, IRSHA256: irSHA, Generated: gen, GeneratedSHA256: sha256Hex(gen.Source), Harness: b}, nil
}

// generate runs codegen with this Faultline version; failures are model
// errors (exit 4).
func (a *App) generate(t *ir.Twin, checked *expr.Checked, irSHA string) (*codegen.Result, error) {
	gen, err := codegen.Generate(t, checked, codegen.Options{Version: version.Version, IRSHA256: irSHA})
	if err != nil {
		return nil, exitcode.Wrap(exitcode.Model, fmt.Errorf("codegen: %w", err))
	}
	return gen, nil
}

// printDiagnostics writes validator diagnostics to stderr (unless --quiet;
// errors are always printed).
func (a *App) printDiagnostics(ds []expr.Diagnostic) {
	for _, d := range ds {
		if a.G.Quiet && d.Severity != expr.Error {
			continue
		}
		_, _ = fmt.Fprintf(a.Stderr, "%s: %s\n", a.Layout.Twin(), d.String())
	}
}

// emitCompile prints the compile result (deterministic: no cache state).
func (a *App) emitCompile(c *compiled) error {
	rel := a.rel(a.generatedPath())
	if a.G.Format == "json" {
		return a.emitJSON(map[string]any{
			"twin":             map[string]string{"name": c.Twin.Name, "ir_sha256": c.IRSHA256},
			"generated":        rel,
			"generated_sha256": c.GeneratedSHA256,
			"generated_lines":  c.Generated.Lines,
			"harness_key":      c.Harness.Key,
		})
	}
	return a.emit([]byte(fmt.Sprintf("compiled %s (ir %s)\ngenerated: %s (%d lines)\nharness:   %s\n",
		c.Twin.Name, short(c.IRSHA256), rel, c.Generated.Lines, c.Harness.Key)))
}

// getenv reads a variable from the invocation environment (App.Env first,
// then the process environment).
func (a *App) getenv(k string) string {
	if v, ok := a.Env[k]; ok {
		return v
	}
	return os.Getenv(k)
}

// environ is the environment for child processes (go build, the harness,
// go test): the process environment with App.Env applied on top.
func (a *App) environ() []string {
	m := map[string]string{}
	var order []string
	for _, kv := range os.Environ() {
		k, v, _ := strings.Cut(kv, "=")
		if _, ok := m[k]; !ok {
			order = append(order, k)
		}
		m[k] = v
	}
	extra := make([]string, 0, len(a.Env))
	for k := range a.Env {
		if _, ok := m[k]; !ok {
			extra = append(extra, k)
		}
	}
	sort.Strings(extra)
	order = append(order, extra...)
	for k, v := range a.Env {
		m[k] = v
	}
	out := make([]string, 0, len(order))
	for _, k := range order {
		out = append(out, k+"="+m[k])
	}
	return out
}

// rel returns p relative to the project root with forward slashes, or p
// itself when it lies outside the root.
func (a *App) rel(p string) string {
	if r, err := filepath.Rel(a.Layout.Root, p); err == nil && filepath.IsLocal(r) {
		return filepath.ToSlash(r)
	}
	return p
}

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}
