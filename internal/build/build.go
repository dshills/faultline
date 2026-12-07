// Package build writes and compiles the offline exploration harness
// (SPEC.md §10.2): a throwaway module in .faultline/build containing the
// harness main, a copy of the generated twin package, and the embedded
// twinrt source wired in with a replace directive. Built binaries are
// cached in .faultline/cache/bin/<key>.
package build

import (
	"bytes"
	"context"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"text/template"

	"github.com/dshills/faultline/internal/exitcode"
	"github.com/dshills/faultline/internal/fsutil"
	"github.com/dshills/faultline/internal/version"
	"github.com/dshills/faultline/twinrt"
)

//go:embed harness_main.go.tmpl
var harnessTemplate string

// harnessProcFiles are the platform-specific process helpers of the
// harness main package (process groups for the conform adapter), copied
// verbatim into the build module.
var (
	//go:embed harness_proc_unix.go.tmpl
	harnessProcUnix string
	//go:embed harness_proc_other.go.tmpl
	harnessProcOther string
)

// harnessSources is every harness file's content, as hashed into the
// runtime hash.
func harnessSources() string {
	return harnessTemplate + "\x00proc_unix.go\x00" + harnessProcUnix + "\x00proc_other.go\x00" + harnessProcOther
}

// harnessModule is the module path of the generated build module.
const harnessModule = "faultlineharness"

// Input describes one harness build.
type Input struct {
	// Files are the generated twin package's Go files by base name
	// (twin_gen.go, doc.go). twin_gen.go is required.
	Files map[string][]byte
	// BuildDir is .faultline/build; CacheDir is .faultline/cache.
	BuildDir string
	CacheDir string
	// Environ is the parent environment (os.Environ form).
	Environ []string
	// Toolchain is the detected go toolchain.
	Toolchain Toolchain
}

// Result is a built (or cached) harness.
type Result struct {
	Binary string
	Key    string
	Cached bool
}

// GeneratedFile is the generated source file that identifies a twin.
const GeneratedFile = "twin_gen.go"

// Key returns the cache key of §10.2: sha256 of (generated source,
// Faultline version, go version output, GOOS, GOARCH). The Faultline
// version component is the release version plus a content hash of the
// embedded runtime and harness template, so development builds with
// changed runtime code never reuse a stale harness (PLAN.md Phase 8).
//
// gen is the generated source; extra holds any other files of the twin
// package (doc.go), which are also compiled and therefore also hashed.
func Key(gen []byte, goVersion string, extra ...map[string][]byte) string {
	h := sha256.New()
	parts := [][]byte{
		gen, []byte(version.Version), []byte(RuntimeHash()), []byte(goVersion),
		[]byte(runtime.GOOS), []byte(runtime.GOARCH),
	}
	for _, m := range extra {
		names := make([]string, 0, len(m))
		for n := range m {
			if n != GeneratedFile {
				names = append(names, n)
			}
		}
		sort.Strings(names)
		for _, n := range names {
			parts = append(parts, []byte(n), m[n])
		}
	}
	for _, part := range parts {
		_, _ = fmt.Fprintf(h, "%d:", len(part))
		h.Write(part)
	}
	return hex.EncodeToString(h.Sum(nil))
}

var (
	runtimeHashOnce sync.Once
	runtimeHash     string
)

// RuntimeHash is a content hash over the embedded twinrt source and the
// harness template, computed once per process.
func RuntimeHash() string {
	runtimeHashOnce.Do(func() { runtimeHash = computeRuntimeHash(harnessSources()) })
	return runtimeHash
}

func computeRuntimeHash(tmpl string) string {
	h := sha256.New()
	files, _ := runtimeFiles()
	for _, f := range files {
		_, _ = fmt.Fprintf(h, "%s:%d:", f.name, len(f.data))
		h.Write(f.data)
	}
	_, _ = fmt.Fprintf(h, "template:%d:", len(tmpl))
	h.Write([]byte(tmpl))
	return hex.EncodeToString(h.Sum(nil))
}

type srcFile struct {
	name string // slash path relative to twinrt/
	data []byte
}

// runtimeFiles lists the embedded twinrt sources to copy, sorted, without
// tests and test data.
func runtimeFiles() ([]srcFile, error) {
	var out []srcFile
	err := fs.WalkDir(twinrt.SourceFS, ".", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if d.Name() == "testdata" {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") || strings.HasSuffix(p, "_test.go") {
			return nil
		}
		b, err := fs.ReadFile(twinrt.SourceFS, p)
		if err != nil {
			return err
		}
		out = append(out, srcFile{name: p, data: b})
		return nil
	})
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out, err
}

// binName returns the cached binary path for key.
func binName(cacheDir, key string) string {
	name := key
	if runtime.GOOS == "windows" {
		name += ".exe"
	}
	return filepath.Join(cacheDir, "bin", name)
}

// Build returns the harness binary for in, building it unless a binary with
// the same key is cached.
func Build(ctx context.Context, in Input) (Result, error) {
	gen, ok := in.Files[GeneratedFile]
	if !ok {
		return Result{}, exitcode.Errorf(exitcode.Model, "build harness: generated %s missing", GeneratedFile)
	}
	var err error
	if in.BuildDir, err = filepath.Abs(in.BuildDir); err != nil {
		return Result{}, exitcode.Wrap(exitcode.IO, err)
	}
	if in.CacheDir, err = filepath.Abs(in.CacheDir); err != nil {
		return Result{}, exitcode.Wrap(exitcode.IO, err)
	}
	key := Key(gen, in.Toolchain.Version, in.Files)
	bin := binName(in.CacheDir, key)
	if fsutil.Exists(bin) {
		return Result{Binary: bin, Key: key, Cached: true}, nil
	}
	if err := os.MkdirAll(filepath.Dir(bin), 0o755); err != nil {
		return Result{}, exitcode.Wrap(exitcode.IO, fmt.Errorf("create %s: %w", filepath.Dir(bin), err))
	}
	// Serialize builds sharing this build directory (across processes),
	// then re-check the cache: another process may have built it.
	unlock, err := lockFile(ctx, in.BuildDir+".lock")
	if err != nil {
		return Result{}, err
	}
	defer unlock()
	if fsutil.Exists(bin) {
		return Result{Binary: bin, Key: key, Cached: true}, nil
	}
	if err := writeModule(in); err != nil {
		return Result{}, err
	}
	tf, err := os.CreateTemp(filepath.Dir(bin), ".harness-*")
	if err != nil {
		return Result{}, exitcode.Wrap(exitcode.IO, fmt.Errorf("create temp harness: %w", err))
	}
	tmp := tf.Name()
	_ = tf.Close()
	cmd := exec.CommandContext(ctx, in.Toolchain.Path, "build", "-trimpath", "-o", tmp, ".")
	cmd.Dir = in.BuildDir
	cmd.Env = Env(in.Environ, in.CacheDir)
	var stderr bytes.Buffer
	cmd.Stdout = &stderr
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		_ = os.Remove(tmp)
		return Result{}, exitcode.Errorf(exitcode.Model, "build harness in %s: %v\n%s", in.BuildDir, err, strings.TrimSpace(stderr.String()))
	}
	if err := os.Rename(tmp, bin); err != nil {
		_ = os.Remove(tmp)
		return Result{}, exitcode.Wrap(exitcode.IO, fmt.Errorf("install harness %s: %w", bin, err))
	}
	return Result{Binary: bin, Key: key}, nil
}

// writeModule recreates the build module in in.BuildDir.
func writeModule(in Input) error {
	if err := os.RemoveAll(in.BuildDir); err != nil {
		return exitcode.Wrap(exitcode.IO, fmt.Errorf("clean %s: %w", in.BuildDir, err))
	}
	files := map[string][]byte{
		"go.mod":              []byte("module " + harnessModule + "\n\ngo 1.23\n\nrequire github.com/dshills/faultline v0.0.0\n\nreplace github.com/dshills/faultline => ./faultline-rt\n"),
		"faultline-rt/go.mod": []byte("module github.com/dshills/faultline\n\ngo 1.23\n"),
	}
	var main bytes.Buffer
	t := template.Must(template.New("harness").Parse(harnessTemplate))
	if err := t.Execute(&main, map[string]string{"TwinImport": harnessModule + "/twin"}); err != nil {
		return exitcode.Wrap(exitcode.Internal, fmt.Errorf("render harness main: %w", err))
	}
	files["main.go"] = main.Bytes()
	files["proc_unix.go"] = []byte(harnessProcUnix)
	files["proc_other.go"] = []byte(harnessProcOther)
	rt, err := runtimeFiles()
	if err != nil {
		return exitcode.Wrap(exitcode.Internal, fmt.Errorf("read embedded twinrt: %w", err))
	}
	for _, f := range rt {
		files[path.Join("faultline-rt/twinrt", f.name)] = f.data
	}
	for name, data := range in.Files {
		if strings.HasSuffix(name, ".go") && !strings.HasSuffix(name, "_test.go") {
			files[path.Join("twin", name)] = data
		}
	}
	names := make([]string, 0, len(files))
	for n := range files {
		names = append(names, n)
	}
	sort.Strings(names)
	for _, n := range names {
		p := filepath.Join(in.BuildDir, filepath.FromSlash(n))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			return exitcode.Wrap(exitcode.IO, fmt.Errorf("create %s: %w", filepath.Dir(p), err))
		}
		if err := os.WriteFile(p, files[n], 0o644); err != nil {
			return exitcode.Wrap(exitcode.IO, fmt.Errorf("write %s: %w", p, err))
		}
	}
	return nil
}

// normalized are the variables §10.2 replaces (never merges).
var normalized = []string{
	"GOFLAGS=-mod=mod",
	"GOPROXY=off",
	"GOWORK=off",
	"GOTOOLCHAIN=local",
	"CGO_ENABLED=0",
}

// targetVars select a cross-compilation target; they are removed so the
// harness is always built for the host it runs on (the cache key records
// the host GOOS/GOARCH).
var targetVars = []string{"GOOS", "GOARCH", "GOARM", "GOARM64", "GOAMD64", "GO386", "GOMIPS", "GOMIPS64", "GOPPC64", "GORISCV64", "GOWASM", "GOEXPERIMENT"}

// Env returns the build environment: environ with the normalized variables
// replaced, cross-compilation variables removed, and GOCACHE pointed into
// cacheDir (which must be absolute) when it is unset and the default cache
// is not writable.
func Env(environ []string, cacheDir string) []string {
	drop := map[string]bool{}
	for _, k := range targetVars {
		drop[k] = true
	}
	for _, kv := range normalized {
		k, _, _ := strings.Cut(kv, "=")
		drop[k] = true
	}
	out := make([]string, 0, len(environ)+len(normalized)+1)
	hasCache := false
	for _, kv := range environ {
		k, v, _ := strings.Cut(kv, "=")
		if drop[k] {
			continue
		}
		if k == "GOCACHE" && v != "" {
			hasCache = true
		}
		out = append(out, kv)
	}
	out = append(out, normalized...)
	if !hasCache && !defaultCacheWritable() {
		out = append(out, "GOCACHE="+filepath.Join(cacheDir, "gocache"))
	}
	return out
}

func defaultCacheWritable() bool {
	dir, err := os.UserCacheDir()
	if err != nil {
		return false
	}
	gb := filepath.Join(dir, "go-build")
	if err := os.MkdirAll(gb, 0o755); err != nil {
		return false
	}
	f, err := os.CreateTemp(gb, ".faultline-probe-*")
	if err != nil {
		return false
	}
	name := f.Name()
	_ = f.Close()
	return !errors.Is(os.Remove(name), fs.ErrPermission)
}
