package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dshills/faultline/internal/config"
	"github.com/dshills/faultline/internal/exitcode"
	"github.com/dshills/faultline/internal/ir"
	"github.com/dshills/faultline/internal/llm"
	"github.com/dshills/faultline/internal/llm/fake"
)

// runExtract runs the CLI with a fake provider answering texts in order.
func runExtract(t *testing.T, env config.Env, texts []string, args ...string) (string, string, int, *fake.Provider) {
	t.Helper()
	var out, errb strings.Builder
	if env == nil {
		env = config.Env{}
	}
	p := fake.NewFromTexts(texts...)
	a := NewApp(&out, &errb, env)
	a.NewProvider = func(string, string) (llm.Provider, error) { return p, nil }
	err := a.Execute(args)
	if err != nil {
		errb.WriteString(err.Error())
	}
	return out.String(), errb.String(), exitcode.FromError(err), p
}

func twinJSON(t *testing.T, yamlSrc string) string {
	t.Helper()
	tw, err := ir.Parse([]byte(yamlSrc), ir.FormatYAML)
	if err != nil {
		t.Fatal(err)
	}
	return string(ir.WriteJSON(tw))
}

func TestExtractCommand(t *testing.T) {
	dir := validateProject(t, cliTwin, false)
	if err := os.Remove(filepath.Join(dir, ".faultline/twin.yaml")); err != nil {
		t.Fatal(err)
	}
	good := twinJSON(t, strings.ReplaceAll(cliTwin, "SPECHASH", strings.Repeat("0", 64)))
	bad := strings.Replace(good, `len(used) <= 2`, `len(used) <= nil`, 1)
	if bad == good {
		bad = strings.Replace(good, `len(used) <= 2`, `len(used) <= nil`, 1)
	}
	if bad == good {
		t.Fatal("could not build an invalid candidate")
	}
	_, e, code, p := runExtract(t, nil, []string{bad, good}, "--dir", dir, "extract")
	if code != 0 {
		t.Fatalf("code %d: %s", code, e)
	}
	if len(p.Requests()) != 2 || !strings.Contains(e, "after 1 repair(s)") {
		t.Fatalf("requests %d, stderr %s", len(p.Requests()), e)
	}
	if _, err := os.Stat(filepath.Join(dir, ".faultline/coverage.json")); err != nil {
		t.Fatal(err)
	}
	if _, _, code, _ := runCLI(t, nil, "--dir", dir, "validate"); code != 0 {
		t.Fatalf("extracted twin does not validate: %d", code)
	}

	// Refuses to overwrite without --force (before contacting the provider).
	_, _, code, p = runExtract(t, nil, nil, "--dir", dir, "extract")
	if code != exitcode.Usage || len(p.Requests()) != 0 {
		t.Fatalf("refuse: code %d, requests %d", code, len(p.Requests()))
	}
	// --force uses the cache: no provider call, backup written.
	_, e, code, p = runExtract(t, nil, nil, "--dir", dir, "extract", "--force")
	if code != 0 || len(p.Requests()) != 0 || !strings.Contains(e, "cached response") {
		t.Fatalf("force/cache: code %d requests %d: %s", code, len(p.Requests()), e)
	}
	if _, err := os.Stat(filepath.Join(dir, ".faultline/twin.yaml.bak")); err != nil {
		t.Fatal(err)
	}
	// Repeated invalid answers: exit 3 and a rejected file.
	_, _, code, _ = runExtract(t, nil, []string{bad, bad, bad, bad}, "--dir", dir, "extract", "--force", "--no-cache")
	if code != exitcode.Extraction {
		t.Fatalf("give up: code %d", code)
	}
	if _, err := os.Stat(filepath.Join(dir, ".faultline/twin.rejected.yaml")); err != nil {
		t.Fatal(err)
	}
}

func TestExtractMissingModelIsExit3(t *testing.T) {
	dir := validateProject(t, cliTwin, false)
	_ = os.Remove(filepath.Join(dir, ".faultline/twin.yaml"))
	_, e, code, _ := runCLI(t, config.Env{"ANTHROPIC_API_KEY": "sk-test-secret-123456"}, "--dir", dir, "extract", "--provider", "anthropic")
	if code != exitcode.Extraction || !strings.Contains(e, "llm.model") {
		t.Fatalf("code %d: %s", code, e)
	}
	if strings.Contains(e, "sk-test-secret-123456") {
		t.Fatal("API key leaked")
	}
}
