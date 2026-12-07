package cli

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dshills/faultline/internal/exitcode"
	"github.com/dshills/faultline/internal/freeze"
	"github.com/dshills/faultline/internal/ir"
)

const explainTwin = `version: 1
name: tiny
sources:
  spec: { path: specs/SPEC.md, sha256: "SPECHASH" }
types:
  Slot: int[0..1]
globals:
  - name: used
    type: set<Slot>
    durability: durable
    refs: ["SPEC.md:2"]
actors:
  - name: node
    count: 2
    state:
      - { name: used_local, type: bool, durability: volatile }
  - name: peer
    count: 1
    state:
      - { name: used_local, type: bool, durability: volatile }
actions:
  - name: Use
    actor: node
    params: [{ name: s, type: Slot }]
    guard: "!has(used, s)"
    effect: add(used, s)
    refs: ["SPEC.md:3-4"]
invariants:
  - name: Small
    expr: len(used) <= 2
    refs: ["specs/SPEC.md:4"]
`

func TestExplain(t *testing.T) {
	dir := validateProject(t, explainTwin, false)
	out, e, code, _ := runCLI(t, nil, "--dir", dir, "explain", "Use")
	if code != 0 {
		t.Fatalf("code %d: %s", code, e)
	}
	for _, want := range []string{"action Use", `guard: "!has(used, s)"`, "SPEC.md:3-4", "3  line", "4  line"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in:\n%s", want, out)
		}
	}
	out, _, code, _ = runCLI(t, nil, "--dir", dir, "--format", "json", "explain", "Small")
	var rep explainReport
	if code != 0 || json.Unmarshal([]byte(out), &rep) != nil || rep.Kind != "invariant" || len(rep.Sources) != 1 || len(rep.Sources[0].Lines) != 1 {
		t.Fatalf("code %d json %s", code, out)
	}
	out, _, code, _ = runCLI(t, nil, "--dir", dir, "explain", "Slot")
	if code != 0 || !strings.Contains(out, "Slot: int[0..1]") {
		t.Fatalf("type: code %d\n%s", code, out)
	}
	if _, _, code, _ = runCLI(t, nil, "--dir", dir, "explain", "node.used_local"); code != 0 {
		t.Fatalf("qualified state: code %d", code)
	}
	_, e, code, _ = runCLI(t, nil, "--dir", dir, "explain", "used_local")
	if code != exitcode.Usage || !strings.Contains(e, "state node.used_local") || !strings.Contains(e, "state peer.used_local") {
		t.Fatalf("ambiguous: code %d %s", code, e)
	}
	if _, _, code, _ = runCLI(t, nil, "--dir", dir, "explain", "Nope"); code != exitcode.Usage {
		t.Fatalf("unknown: code %d", code)
	}
}

func TestStatus(t *testing.T) {
	dir := validateProject(t, cliTwin, false)
	out, _, code, _ := runCLI(t, nil, "--dir", dir, "status")
	if code != 0 || !strings.Contains(out, "freeze:    not_frozen") || !strings.Contains(out, "twin:      tiny") {
		t.Fatalf("code %d\n%s", code, out)
	}
	if _, _, code, _ = runCLI(t, nil, "--dir", dir, "status", "--strict"); code != exitcode.FreezeState {
		t.Fatalf("strict not frozen: code %d", code)
	}

	// Freeze by hand: lock matching the current twin, generated file and spec.
	tw, err := ir.Load(filepath.Join(dir, ".faultline/twin.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	gen := filepath.Join(dir, "internal/faultlinetwin/twin_gen.go")
	if err := os.MkdirAll(filepath.Dir(gen), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(gen, []byte("package tinytwin\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	spec, _ := os.ReadFile(filepath.Join(dir, "specs/SPEC.md"))
	lock := &freeze.Lock{LockVersion: freeze.LockVersion, FrozenAt: "2026-12-06T00:00:00Z", FaultlineVersion: "dev", TwinrtVersion: "1.0.0",
		IRSHA256: ir.Hash(tw), GeneratedSHA256: ir.HashBytes([]byte("package tinytwin\n")),
		Spec: freeze.FileHash{Path: "specs/SPEC.md", SHA256: ir.HashBytes(spec)}, Evidence: freeze.Evidence{Mode: "swarm"}}
	if err := freeze.WriteLock(filepath.Join(dir, ".faultline/faultline.lock"), lock); err != nil {
		t.Fatal(err)
	}
	out, _, code, _ = runCLI(t, nil, "--dir", dir, "--format", "json", "status", "--strict")
	if code != 0 || !strings.Contains(out, `"state": "fresh"`) {
		t.Fatalf("fresh: code %d\n%s", code, out)
	}
	// Document drift: reported, exit 5 only with --strict.
	if err := os.WriteFile(filepath.Join(dir, "specs/SPEC.md"), append(spec, "more\n"...), 0o644); err != nil {
		t.Fatal(err)
	}
	out, _, code, _ = runCLI(t, nil, "--dir", dir, "status")
	if code != 0 || !strings.Contains(out, "stale: documents changed") {
		t.Fatalf("drift: code %d\n%s", code, out)
	}
	if _, _, code, _ = runCLI(t, nil, "--dir", dir, "status", "--strict"); code != exitcode.FreezeState {
		t.Fatalf("strict drift: code %d", code)
	}
	// Edited generated code.
	if err := os.WriteFile(gen, []byte("package tinytwin // edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out, _, _, _ = runCLI(t, nil, "--dir", dir, "status")
	if !strings.Contains(out, "freeze:    stale: generated code edited") {
		t.Fatalf("edited:\n%s", out)
	}
}
