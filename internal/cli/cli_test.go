package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dshills/faultline/internal/config"
	"github.com/dshills/faultline/internal/exitcode"
	"github.com/dshills/faultline/internal/llm"
)

func runCLI(t *testing.T, env config.Env, args ...string) (string, string, int, *App) {
	t.Helper()
	var out, errb bytes.Buffer
	if env == nil {
		env = config.Env{}
	}
	a := NewApp(&out, &errb, env)
	err := a.Execute(args)
	if err != nil {
		errb.WriteString(err.Error())
	}
	return out.String(), errb.String(), exitcode.FromError(err), a
}

func TestHelpListsCommands(t *testing.T) {
	out, _, code, _ := runCLI(t, nil, "--help")
	if code != 0 {
		t.Fatalf("code %d", code)
	}
	want := []string{"init", "extract", "validate", "compile", "run", "check", "replay", "shrink", "freeze", "status", "conform", "explain", "version"}
	_, section, ok := strings.Cut(out, "Available Commands:")
	if !ok {
		t.Fatalf("no commands section in %q", out)
	}
	section, _, _ = strings.Cut(section, "Flags:")
	var got []string
	for _, line := range strings.Split(section, "\n") {
		f := strings.Fields(line)
		if len(f) > 0 && f[0] != "help" {
			got = append(got, f[0])
		}
	}
	if len(got) != len(want) {
		t.Fatalf("commands %v, want %v", got, want)
	}
	have := map[string]bool{}
	for _, g := range got {
		have[g] = true
	}
	for _, w := range want {
		if !have[w] {
			t.Fatalf("missing %s in %v", w, got)
		}
	}
}

func TestInit(t *testing.T) {
	dir := t.TempDir()
	if _, e, code, _ := runCLI(t, nil, "--dir", dir, "init"); code != 0 {
		t.Fatalf("init: %d %s", code, e)
	}
	for _, f := range []string{".faultline/config.yaml", ".faultline/.gitignore"} {
		if _, err := os.Stat(filepath.Join(dir, f)); err != nil {
			t.Fatal(err)
		}
	}
	gi, _ := os.ReadFile(filepath.Join(dir, ".faultline/.gitignore"))
	if string(gi) != "build/\ncache/\n" {
		t.Fatalf("gitignore %q", gi)
	}
	if _, _, code, _ := runCLI(t, nil, "--dir", dir, "init"); code != exitcode.Usage {
		t.Fatalf("second init code %d", code)
	}
	if _, e, code, _ := runCLI(t, nil, "--dir", dir, "init", "--force"); code != 0 {
		t.Fatalf("force init: %d %s", code, e)
	}
	cfg, err := config.Load(filepath.Join(dir, ".faultline/config.yaml"))
	if err != nil || cfg.LLM.Model != "" || cfg.Explore.Runs != 100000 {
		t.Fatalf("config %v %+v", err, cfg)
	}
}

func TestInitPreservesGitignoreAndReplacesBadConfig(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".faultline"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".faultline/.gitignore"), []byte("mine/\ncache/"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".faultline/config.yaml"), []byte("bogus: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, e, code, _ := runCLI(t, nil, "--dir", dir, "init", "--force"); code != 0 {
		t.Fatalf("init --force over bad config: %d %s", code, e)
	}
	gi, _ := os.ReadFile(filepath.Join(dir, ".faultline/.gitignore"))
	if string(gi) != "mine/\ncache/\nbuild/\n" {
		t.Fatalf("gitignore %q", gi)
	}
}

func TestUnknownConfigKey(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".faultline"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, ".faultline/config.yaml"), []byte("bogus: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, e, code, _ := runCLI(t, nil, "--dir", dir, "version")
	if code != exitcode.Usage || !strings.Contains(e, "bogus") {
		t.Fatalf("code %d err %q", code, e)
	}
}

func TestUsageErrors(t *testing.T) {
	for _, args := range [][]string{{"--bogus"}, {"nosuchcmd"}, {"replay"}, {"--format", "xml", "version"}} {
		if _, _, code, _ := runCLI(t, nil, args...); code != exitcode.Usage {
			t.Fatalf("%v: code %d", args, code)
		}
	}
}

func TestVersion(t *testing.T) {
	out, _, code, _ := runCLI(t, nil, "version")
	if code != 0 || !strings.HasPrefix(out, "faultline dev") || !strings.Contains(out, "twinrt 1.0.0") {
		t.Fatalf("%d %q", code, out)
	}
}

func TestPlanFlagSemantics(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "specs"), 0o755); err != nil {
		t.Fatal(err)
	}
	// No plan file: default resolves to none.
	_, _, _, a := runCLI(t, nil, "--dir", dir, "version")
	if a.PlanPath != "" {
		t.Fatalf("plan without file: %q", a.PlanPath)
	}
	if err := os.WriteFile(filepath.Join(dir, "specs/PLAN.md"), []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, _, _, a = runCLI(t, nil, "--dir", dir, "version")
	if a.PlanPath != filepath.Join(a.Layout.Root, "specs/PLAN.md") {
		t.Fatalf("default plan: %q", a.PlanPath)
	}
	_, _, _, a = runCLI(t, nil, "--dir", dir, "--plan=", "version")
	if a.PlanPath != "" {
		t.Fatalf("--plan= should disable: %q", a.PlanPath)
	}
	_, _, _, a = runCLI(t, nil, "--dir", dir, "--plan", "other.md", "version")
	if a.PlanPath != filepath.Join(a.Layout.Root, "other.md") {
		t.Fatalf("explicit plan: %q", a.PlanPath)
	}
}

func TestSeedFlagPrecedence(t *testing.T) {
	dir := t.TempDir()
	_, _, _, a := runCLI(t, config.Env{"FAULTLINE_SEED": "5"}, "--dir", dir, "run", "--seed", "9")
	if !a.Settings.SeedSet || a.Settings.Seed != 9 {
		t.Fatalf("seed %d set %v", a.Settings.Seed, a.Settings.SeedSet)
	}
}

func TestCompileWithoutTwinIsUsage(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "specs"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "specs/SPEC.md"), []byte("# spec\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, e, code, _ := runCLI(t, nil, "--dir", dir, "compile")
	if code != exitcode.Usage || !strings.Contains(e, "twin.yaml") {
		t.Fatalf("%d %q", code, e)
	}
}

// TestProcessEnvIncludesAPIKeys guards against the real binary dropping
// provider keys: commands read keys from App.Env only.
func TestProcessEnvIncludesAPIKeys(t *testing.T) {
	vars := map[string]string{"NO_COLOR": ""}
	for _, p := range llm.Providers {
		k, ok := llm.APIKeyEnv(p)
		if !ok {
			t.Fatalf("no key variable for provider %s", p)
		}
		vars[k] = "key-for-" + p
	}
	env := processEnv(func(k string) (string, bool) { v, ok := vars[k]; return v, ok })
	for k, v := range vars {
		if k == "NO_COLOR" {
			continue
		}
		if env[k] != v {
			t.Errorf("processEnv()[%s] = %q, want %q", k, env[k], v)
		}
	}
	if env["NO_COLOR"] != "1" {
		t.Errorf("NO_COLOR not propagated")
	}
}
