package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dshills/faultline/internal/exitcode"
	"github.com/dshills/faultline/internal/ir"
)

// validateProject writes a project with a spec, an optional plan, and the
// given twin (with SPECHASH replaced by the spec's hash).
func validateProject(t *testing.T, twin string, plan bool) string {
	t.Helper()
	dir := t.TempDir()
	spec := []byte(strings.Repeat("line\n", 20))
	files := map[string][]byte{
		"specs/SPEC.md":        spec,
		".faultline/twin.yaml": []byte(strings.ReplaceAll(twin, "SPECHASH", ir.HashBytes(spec))),
	}
	if plan {
		files["specs/PLAN.md"] = []byte("plan\n")
	}
	for name, data := range files {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

const cliTwin = `version: 1
name: tiny
sources:
  spec: { path: specs/SPEC.md, sha256: "SPECHASH" }
types:
  Slot: int[0..1]
globals:
  - name: used
    type: set<Slot>
    durability: durable
actors:
  - name: node
    count: 2
actions:
  - name: Use
    actor: node
    params: [{ name: s, type: Slot }]
    guard: "!has(used, s)"
    effect: add(used, s)
    refs: ["SPEC.md:3"]
invariants:
  - name: Small
    expr: len(used) <= 2
    refs: ["SPEC.md:4"]
`

func TestValidateClean(t *testing.T) {
	dir := validateProject(t, cliTwin, false)
	out, e, code, _ := runCLI(t, nil, "--dir", dir, "validate")
	if code != 0 {
		t.Fatalf("code %d: %s %s", code, out, e)
	}
	// 4 used sets × (2 up/down)^2 × (crash 3+1) × (global 1+1); no channels.
	if !strings.Contains(out, "0 error(s), 0 warning(s)") || !strings.Contains(out, "state-space bound: 128") {
		t.Fatalf("output %q", out)
	}
}

func TestValidateJSONAndOut(t *testing.T) {
	dir := validateProject(t, strings.Replace(cliTwin, "len(used) <= 2", "len(used) <= nil", 1), false)
	_, e, code, _ := runCLI(t, nil, "--dir", dir, "--format", "json", "--out", "report.json", "validate")
	if code != exitcode.Model {
		t.Fatalf("code %d: %s", code, e)
	}
	data, err := os.ReadFile(filepath.Join(dir, "report.json"))
	if err != nil {
		t.Fatal(err)
	}
	var rep validationReport
	if err := json.Unmarshal(data, &rep); err != nil {
		t.Fatal(err)
	}
	if rep.OK || rep.Errors != 1 || rep.Diagnostics[0].ID != "V-SAFE-4" || rep.Diagnostics[0].Path != "invariants[0].expr" ||
		rep.Diagnostics[0].Line != 1 || rep.Diagnostics[0].Col != 14 || rep.StateSpaceBound != "128" {
		t.Fatalf("report %s", data)
	}
}

func TestValidateLoadErrors(t *testing.T) {
	dir := validateProject(t, strings.Replace(cliTwin, "set<Slot>", "set<Slots>", 1), false)
	out, _, code, _ := runCLI(t, nil, "--dir", dir, "validate")
	if code != exitcode.Model || !strings.Contains(out, "V-TYPE-2") || strings.Contains(out, "state-space") {
		t.Fatalf("code %d: %q", code, out)
	}
}

func TestValidateWarningsExitZero(t *testing.T) {
	dir := validateProject(t, strings.Replace(cliTwin, `"SPEC.md:4"`, `"PLAN.md:1"`, 1), true)
	out, e, code, _ := runCLI(t, nil, "--dir", dir, "validate")
	// The plan exists but the twin records no sources.plan: V-WARN-5.
	if code != 0 || !strings.Contains(out, "V-WARN-5") {
		t.Fatalf("code %d: %q %s", code, out, e)
	}
}

func TestValidateMissingFiles(t *testing.T) {
	dir := validateProject(t, cliTwin, false)
	if err := os.Remove(filepath.Join(dir, "specs/SPEC.md")); err != nil {
		t.Fatal(err)
	}
	if _, _, code, _ := runCLI(t, nil, "--dir", dir, "validate"); code != exitcode.Usage {
		t.Fatalf("missing spec: code %d", code)
	}
	dir = validateProject(t, cliTwin, false)
	if err := os.Remove(filepath.Join(dir, ".faultline/twin.yaml")); err != nil {
		t.Fatal(err)
	}
	if _, _, code, _ := runCLI(t, nil, "--dir", dir, "validate"); code != exitcode.Usage {
		t.Fatalf("missing twin: code %d", code)
	}
}
