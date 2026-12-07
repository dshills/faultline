package report

import (
	"bytes"
	"encoding/json"
	"os"
	"testing"

	"github.com/dshills/faultline/schemas"
	"github.com/santhosh-tekuri/jsonschema/v6"
)

func reportSchema(t *testing.T) *jsonschema.Schema {
	t.Helper()
	c := jsonschema.NewCompiler()
	const base = "https://github.com/dshills/faultline/schemas/"
	for name, data := range map[string][]byte{base + "report.schema.json": schemas.Report, base + "trace.schema.json": schemas.Trace} {
		doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if err := c.AddResource(name, doc); err != nil {
			t.Fatal(err)
		}
	}
	s, err := c.Compile(base + "report.schema.json")
	if err != nil {
		t.Fatalf("compile: %v", err)
	}
	return s
}

func validate(t *testing.T, s *jsonschema.Schema, data []byte) error {
	t.Helper()
	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return s.Validate(v)
}

// TestReportSchema validates the golden report and a minimal passing
// report, and checks that the schema rejects malformed reports.
func TestReportSchema(t *testing.T) {
	s := reportSchema(t)
	golden, err := os.ReadFile("testdata/fail.json")
	if err != nil {
		t.Fatal(err)
	}
	if err := validate(t, s, golden); err != nil {
		t.Errorf("golden fail.json rejected: %v", err)
	}
	pass, err := JSON(Report{FaultlineVersion: "dev", Command: "run", Twin: Twin{Name: "x", IRSHA256: "ab"}, Result: "pass"})
	if err != nil {
		t.Fatal(err)
	}
	if err := validate(t, s, pass); err != nil {
		t.Errorf("minimal report rejected: %v", err)
	}
	var m map[string]any
	if err := json.Unmarshal(golden, &m); err != nil {
		t.Fatal(err)
	}
	bad := []func(map[string]any){
		func(m map[string]any) { m["result"] = "maybe" },
		func(m map[string]any) { delete(m, "exit_code") },
		func(m map[string]any) { m["violations"].([]any)[0].(map[string]any)["kind"] = "oops" },
		func(m map[string]any) {
			m["violations"].([]any)[0].(map[string]any)["steps"].([]any)[0].(map[string]any)["event"] = map[string]any{"type": "nope"}
		},
	}
	for i, mutate := range bad {
		var c map[string]any
		_ = json.Unmarshal(golden, &c)
		mutate(c)
		b, _ := json.Marshal(c)
		if validate(t, s, b) == nil {
			t.Errorf("mutation %d accepted", i)
		}
	}
}
