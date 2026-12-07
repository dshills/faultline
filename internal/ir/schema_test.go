package ir

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/santhosh-tekuri/jsonschema/v6"
)

const schemaPath = "../../schemas/ir.schema.json"

func compileSchema(t *testing.T) *jsonschema.Schema {
	t.Helper()
	data, err := os.ReadFile(schemaPath)
	if err != nil {
		t.Fatal(err)
	}
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(data))
	if err != nil {
		t.Fatalf("schema is not JSON: %v", err)
	}
	c := jsonschema.NewCompiler()
	if err := c.AddResource("ir.schema.json", doc); err != nil {
		t.Fatal(err)
	}
	s, err := c.Compile("ir.schema.json")
	if err != nil {
		t.Fatalf("compile schema: %v", err)
	}
	return s
}

// TestSchemaAcceptsTestdata validates every testdata IR (YAML and JSON forms,
// and the writer's outputs) against schemas/ir.schema.json.
func TestSchemaAcceptsTestdata(t *testing.T) {
	s := compileSchema(t)
	files, err := filepath.Glob("testdata/*.yaml")
	if err != nil {
		t.Fatal(err)
	}
	jsonFiles, _ := filepath.Glob("testdata/*.json")
	files = append(files, jsonFiles...)
	for _, f := range files {
		t.Run(filepath.Base(f), func(t *testing.T) {
			data, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			g, err := Generic(data, FormatForPath(f))
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Validate(g); err != nil {
				t.Errorf("schema rejects %s: %v", f, err)
			}
			tw := mustLoad(t, f)
			g2, err := Generic(WriteJSON(tw), FormatJSON)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Validate(g2); err != nil {
				t.Errorf("schema rejects WriteJSON output: %v", err)
			}
		})
	}
}

// TestSchemaRejects shows the schema is not trivially permissive: each IR
// below is also rejected by the loader.
func TestSchemaRejects(t *testing.T) {
	s := compileSchema(t)
	cases := map[string][2]string{
		"unknown key":      {"name: mini", "name: mini\nbogus: 1"},
		"version":          {"version: 1", "version: 2"},
		"name pattern":     {"name: mini", "name: Mini"},
		"bad ref":          {`"SPEC.md:1"`, `"SPEC.md"`},
		"no durability":    {"        durability: durable\n", ""},
		"bad durability":   {"durability: durable", "durability: forever"},
		"count range":      {"count: N", "count: 9"},
		"action key typo":  {"guard: x < 2", "guards: x < 2"},
		"constant kind":    {"N: 2", "N: [2]"},
		"init list":        {"durability: durable", "durability: durable\n        init: [1]"},
		"capacity":         {"actions:", "channels:\n  - {name: c, from: node, to: node, message: T, capacity: 17, ordering: fifo}\nactions:"},
		"ordering":         {"actions:", "channels:\n  - {name: c, from: node, to: node, message: T, capacity: 1, ordering: lifo}\nactions:"},
		"faults key":       {"invariants:", "faults:\n  crash: {}\ninvariants:"},
		"missing inv expr": {"    expr: x >= 0\n", ""},
	}
	for name, m := range cases {
		t.Run(name, func(t *testing.T) {
			src := strings.Replace(minimal, m[0], m[1], 1)
			if src == minimal {
				t.Fatal("mutation did not apply")
			}
			if _, err := Parse([]byte(src), FormatYAML); err == nil {
				t.Error("loader accepted the IR")
			}
			g, err := Generic([]byte(src), FormatYAML)
			if err != nil {
				t.Fatal(err)
			}
			if err := s.Validate(g); err == nil {
				t.Error("schema accepted the IR")
			}
		})
	}
}
