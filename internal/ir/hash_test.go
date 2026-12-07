package ir

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dshills/faultline/twinrt"
)

func hashOf(t *testing.T, src string) string {
	t.Helper()
	return Hash(mustParse(t, src))
}

// reformatted is the minimal IR with different formatting, comments, key
// order, quoting, flow/block styles, block-scalar chomping, type-expression
// whitespace, and explicit defaults.
const reformatted = `# a comment
invariants:
- refs:
  - 'SPEC.md:2-2'     # same line range written differently
  expr: "x >= 0"
  name: Small
actions:
- refs: [SPEC.md:1]
  effect: |-
    x = x + 1
  guard: |
    x < 2
  atomic: true          # the default, written out
  params: []
  actor: node
  name: Step
actors:
- state:
  - {name: x, type: "T", durability: durable, init: 0}   # explicit zero value
  count: N
  name: node
  refs: []
constants: {N: 2}
types:
  T: "int[ 0 .. 2 ]"
name: "mini"
version: !!int 1
description: ""
faults:
  messages: {drop: true, duplicate: true, reorder: true, max_per_run: 4, channels: []}
  global_crash: {enabled: true, max_per_run: 1}
  partial_write: {enabled: true}
  crash_restart: {actors: [node], max_per_run: 3}
`

func TestHashStability(t *testing.T) {
	base := hashOf(t, minimal)
	if len(base) != 64 {
		t.Fatalf("hash %q is not hex sha256", base)
	}
	if got := hashOf(t, reformatted); got != base {
		t.Errorf("reformatted IR hash %s != %s\nbase:  %s\nreformatted: %s",
			got, base, CanonicalJSON(mustParse(t, minimal)), CanonicalJSON(mustParse(t, reformatted)))
	}
	// Same IR as JSON, with different whitespace.
	js, err := Parse(WriteJSON(mustParse(t, minimal)), FormatJSON)
	if err != nil {
		t.Fatal(err)
	}
	if Hash(js) != base {
		t.Error("JSON form hashes differently")
	}
	compact := new(bytes.Buffer)
	if err := json.Compact(compact, WriteJSON(js)); err != nil {
		t.Fatal(err)
	}
	if h := Hash(mustParseJSON(t, compact.Bytes())); h != base {
		t.Error("compact JSON hashes differently")
	}
}

func mustParseJSON(t *testing.T, data []byte) *Twin {
	t.Helper()
	tw, err := Parse(data, FormatJSON)
	if err != nil {
		t.Fatal(err)
	}
	return tw
}

func TestHashChangesOnSemanticChange(t *testing.T) {
	base := hashOf(t, minimal)
	mutations := map[string][2]string{
		"name":             {"name: mini", "name: mini2"},
		"type bound":       {"T: int[0..2]", "T: int[0..3]"},
		"constant":         {"N: 2", "N: 3"},
		"durability":       {"durability: durable", "durability: volatile"},
		"init":             {"durability: durable", "durability: durable\n        init: 1"},
		"guard":            {"guard: x < 2", "guard: x < 1"},
		"effect":           {"effect: x = x + 1", "effect: x = x + 2"},
		"atomic":           {"effect: x = x + 1", "effect: x = x + 1\n    atomic: false"},
		"returns":          {"effect: x = x + 1", "effect: x = x + 1\n    returns: bool"},
		"invariant expr":   {"expr: x >= 0", "expr: x >= 1"},
		"invariant name":   {"name: Small", "name: Smaller"},
		"refs":             {`"SPEC.md:2"`, `"SPEC.md:3"`},
		"count literal":    {"count: N", "count: 2"},
		"terminal":         {"invariants:", "terminal: x == 2\ninvariants:"},
		"faults disabled":  {"invariants:", "faults:\n  partial_write: {enabled: false}\ninvariants:"},
		"crash actors":     {"invariants:", "faults:\n  crash_restart: {actors: []}\ninvariants:"},
		"budget":           {"invariants:", "faults:\n  messages: {max_per_run: 5}\ninvariants:"},
		"observe":          {"invariants:", "observe: [node.x]\ninvariants:"},
		"assumption":       {"invariants:", "assumptions: [{text: hi}]\ninvariants:"},
		"description":      {"name: mini", "name: mini\ndescription: d"},
		"sources":          {"name: mini", "name: mini\nsources: {spec: {path: SPEC.md}}"},
		"param":            {"guard: x < 2", "params: [{name: p, type: bool}]\n    guard: x < 2"},
		"type declaration": {"T: int[0..2]", "T: int[0..2]\n  V: bool"},
	}
	seen := map[string]string{base: "base"}
	for name, m := range mutations {
		src := strings.Replace(minimal, m[0], m[1], 1)
		if src == minimal {
			t.Fatalf("mutation %q did not apply", name)
		}
		h := hashOf(t, src)
		if prev, dup := seen[h]; dup {
			t.Errorf("mutation %q hashes the same as %q", name, prev)
		}
		seen[h] = name
	}
}

// TestCanonicalJSONMatchesTwinrt: the hash input is canonical JSON in the
// exact sense of twinrt.CanonicalJSON (§6.3.3).
func TestCanonicalJSONMatchesTwinrt(t *testing.T) {
	for _, path := range twinFiles(t) {
		tw := mustLoad(t, path)
		got := CanonicalJSON(tw)
		var generic any
		dec := json.NewDecoder(bytes.NewReader(got))
		dec.UseNumber()
		if err := dec.Decode(&generic); err != nil {
			t.Fatalf("%s: canonical JSON does not parse: %v", path, err)
		}
		want, err := twinrt.CanonicalJSON(generic)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s: canonical JSON differs from twinrt.CanonicalJSON:\n%s\n%s", path, got, want)
		}
	}
}

func TestCanonicalJSONMakesDefaultsExplicit(t *testing.T) {
	s := string(CanonicalJSON(mustParse(t, minimal)))
	for _, want := range []string{
		`"atomic":true`, `"guard":"x < 2"`, `"init":0`, `"terminal":"false"`,
		`"crash_restart":{"actors":["node"],"max_per_run":3,"refs":[]}`,
		`"messages":{"channels":[],"drop":true,"duplicate":true,"max_per_run":4,"refs":[],"reorder":true}`,
		`"global_crash":{"enabled":true,"max_per_run":1,"refs":[]}`,
		`"params":[]`, `"observe":[]`,
	} {
		if !strings.Contains(s, want) {
			t.Errorf("canonical JSON lacks %s:\n%s", want, s)
		}
	}
	// Omitted guard becomes "true".
	s = string(CanonicalJSON(mustParse(t, strings.Replace(minimal, "    guard: x < 2\n", "", 1))))
	if !strings.Contains(s, `"guard":"true"`) {
		t.Errorf("omitted guard not explicit:\n%s", s)
	}
}

func TestHashExampleStable(t *testing.T) {
	// The example's hash must not depend on comments: strip every comment
	// and compare.
	data, err := os.ReadFile(examplePath)
	if err != nil {
		t.Fatal(err)
	}
	var stripped []string
	for _, l := range strings.Split(string(data), "\n") {
		if i := strings.Index(l, "  #"); i >= 0 && !strings.Contains(l[:i], "|") && !strings.Contains(l, "durable write") {
			l = strings.TrimRight(l[:i], " ")
		}
		if strings.HasPrefix(strings.TrimSpace(l), "#") {
			continue
		}
		stripped = append(stripped, l)
	}
	a := mustLoad(t, examplePath)
	b := mustParse(t, strings.Join(stripped, "\n"))
	if Hash(a) != Hash(b) {
		t.Errorf("comments changed the hash")
	}
}

func TestSourceHash(t *testing.T) {
	p := filepath.Join(t.TempDir(), "SPEC.md")
	if err := os.WriteFile(p, []byte("abc"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := SourceHash(p)
	const want = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	if err != nil || got != want {
		t.Errorf("SourceHash = %s, %v; want %s", got, err, want)
	}
	if _, err := SourceHash(filepath.Join(t.TempDir(), "nope")); err == nil {
		t.Error("SourceHash of a missing file succeeded")
	}
}
