package report

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var update = flag.Bool("update", false, "rewrite golden files")

func sample() Report {
	run, seed := 4120, uint64(8823114)
	return Report{
		FaultlineVersion: "0.1.0",
		Command:          "run",
		Twin:             Twin{Name: "orderservice", IRSHA256: "3f9a2c1e0000"},
		Config:           json.RawMessage(`{"mode":"swarm","seed":8823114}`),
		Result:           "fail",
		Stats:            json.RawMessage(`{"runs_completed":4121,"states_checked":98213}`),
		Coverage:         json.RawMessage(`{}`),
		Mode:             "swarm",
		Seed:             seed,
		ExitCode:         1,
		Violations: []Violation{{
			Invariant: "NoShipWithoutPayment", Kind: "invariant", Run: &run, Seed: &seed,
			OriginalLength: 37, Length: 2, Minimal: true,
			TraceFile:  ".faultline/corpus/a41f0c92d7e3.trace.json",
			Refs:       []string{"SPEC.md:101"},
			Details:    []string{"db_orders[0].status == shipped", "has(payments, 0) == false"},
			ActionRefs: []NamedRefs{{Name: "Pay", Refs: []string{"SPEC.md:44-49"}}, {Name: "Ship", Refs: []string{"SPEC.md:55-58"}}},
			Steps: []Step{
				{Index: 1, Event: json.RawMessage(`{"type":"partial","instance":"server#0","action":"Pay","params":{"id":0},"cut":1}`),
					Diff: []Change{
						{Path: "db_orders[0].status", Before: json.RawMessage(`"pending"`), After: json.RawMessage(`"paid"`)},
						{Path: "server#0.up", Before: json.RawMessage(`true`), After: json.RawMessage(`false`)},
					}},
				{Index: 2, Event: json.RawMessage(`{"type":"action","instance":"server#1","action":"Ship","params":{"id":0}}`),
					Diff: []Change{{Path: "db_orders[0].status", Before: json.RawMessage(`"paid"`), After: json.RawMessage(`"shipped"`)}}},
			},
		}},
	}
}

func golden(t *testing.T, name string, got []byte) {
	t.Helper()
	p := filepath.Join("testdata", name)
	if *update {
		if err := os.WriteFile(p, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if string(want) != string(got) {
		t.Fatalf("%s mismatch:\n--- got\n%s\n--- want\n%s", name, got, want)
	}
}

func TestTextGolden(t *testing.T) {
	golden(t, "fail.txt", []byte(Text(sample(), TextOptions{})))
	pass := sample()
	pass.Result, pass.Violations, pass.ExitCode = "pass", nil, 0
	golden(t, "pass.txt", []byte(Text(pass, TextOptions{})))
}

func TestTextColor(t *testing.T) {
	if s := Text(sample(), TextOptions{Color: true}); !strings.Contains(s, "\x1b[31m") {
		t.Fatal("no color codes")
	}
	if s := Text(sample(), TextOptions{}); strings.Contains(s, "\x1b[") {
		t.Fatal("color codes with color off")
	}
}

func TestJSONGolden(t *testing.T) {
	b, err := JSON(sample())
	if err != nil {
		t.Fatal(err)
	}
	golden(t, "fail.json", b)
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"faultline_version", "command", "twin", "config", "result", "stats", "coverage", "violations", "warnings", "exit_code"} {
		if _, ok := m[k]; !ok {
			t.Errorf("missing %s", k)
		}
	}
}
