package ir

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func twinFiles(t *testing.T) []string {
	t.Helper()
	files, err := filepath.Glob("testdata/*.twin.yaml")
	if err != nil || len(files) < 2 {
		t.Fatalf("testdata IRs: %v %v", files, err)
	}
	return files
}

func jsonSibling(path string) string { return strings.TrimSuffix(path, ".yaml") + ".json" }

// TestRoundTrip: load → write → load yields an equal Twin with the same
// hash, and writing is a fixed point.
func TestRoundTrip(t *testing.T) {
	for _, path := range twinFiles(t) {
		t.Run(filepath.Base(path), func(t *testing.T) {
			a := mustLoad(t, path)
			out, err := Write(a)
			if err != nil {
				t.Fatal(err)
			}
			b, err := Parse(out, FormatYAML)
			if err != nil {
				t.Fatalf("reload written YAML: %v\n%s", err, out)
			}
			if !Equal(a, b) {
				t.Errorf("round trip changed the IR:\n%s\nvs\n%s", WriteJSON(a), WriteJSON(b))
			}
			if Hash(a) != Hash(b) {
				t.Error("round trip changed the hash")
			}
			out2, err := Write(b)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(out, out2) {
				t.Errorf("writer output not stable:\n%s\nvs\n%s", out, out2)
			}
			c, err := Parse(WriteJSON(a), FormatJSON)
			if err != nil {
				t.Fatalf("reload written JSON: %v", err)
			}
			if !Equal(a, c) || Hash(a) != Hash(c) {
				t.Error("JSON round trip changed the IR")
			}
		})
	}
}

// TestYAMLAndJSONFormsEqual: each testdata IR and its checked-in JSON form
// load to equal Twins with equal hashes (PLAN.md D2).
func TestYAMLAndJSONFormsEqual(t *testing.T) {
	for _, path := range twinFiles(t) {
		t.Run(filepath.Base(path), func(t *testing.T) {
			y := mustLoad(t, path)
			jp := jsonSibling(path)
			if *update {
				if err := os.WriteFile(jp, WriteJSON(y), 0o644); err != nil {
					t.Fatal(err)
				}
			}
			j := mustLoad(t, jp)
			if !Equal(y, j) {
				t.Errorf("YAML and JSON forms differ")
			}
			if Hash(y) != Hash(j) {
				t.Errorf("hash YAML %s != JSON %s", Hash(y), Hash(j))
			}
		})
	}
}

func TestWriterGolden(t *testing.T) {
	tw := mustLoad(t, examplePath)
	got, err := Write(tw)
	if err != nil {
		t.Fatal(err)
	}
	golden := "testdata/orderservice.golden.yaml"
	if *update {
		if err := os.WriteFile(golden, got, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatalf("%v (run go test -update to create)", err)
	}
	if !bytes.Equal(got, want) {
		t.Errorf("writer output differs from %s:\n%s", golden, got)
	}
}

func TestWriterFieldOrder(t *testing.T) {
	tw := mustLoad(t, examplePath)
	out, err := Write(tw)
	if err != nil {
		t.Fatal(err)
	}
	s := string(out)
	order := []string{"\nversion:", "\nname:", "\ndescription:", "\nsources:", "\ntypes:", "\nconstants:", "\nglobals:", "\nactors:", "\nchannels:", "\nactions:", "\ninvariants:", "\nterminal:", "\nfaults:", "\nobserve:", "\nassumptions:"}
	last := -1
	for _, k := range order {
		i := strings.Index("\n"+s, k)
		if i < 0 || i < last {
			t.Fatalf("key %q out of §6.2 order in:\n%s", k, s)
		}
		last = i
	}
}

// TestWriterQuotesAmbiguousStrings: strings that would resolve to another
// kind if written plain survive a round trip.
func TestWriterQuotesAmbiguousStrings(t *testing.T) {
	tw := mustParse(t, minimal)
	tw.Description = "true"
	tw.Assumptions = []Assumption{{Text: "123"}, {Text: "null"}, {Text: "0777"}, {Text: "on"}, {Text: "- dash: colon # hash"}, {Text: "two\nlines"}, {Text: "  leading\nspace"}, {Text: "trailing\n"}, {Text: "blank\n\n"}, {Text: "spaces  "}}
	tw.Actions[0].Effect.Text = "if x < 2 {\n  x = x + 1\n}"
	out, err := Write(tw)
	if err != nil {
		t.Fatal(err)
	}
	back, err := Parse(out, FormatYAML)
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if !Equal(tw, back) {
		t.Errorf("round trip changed values:\n%s", out)
	}
}

func TestEqualIgnoresPositionsOnly(t *testing.T) {
	a := mustParse(t, minimal)
	b := mustParse(t, "\n\n"+minimal)
	if a.Actions[0].Pos == b.Actions[0].Pos || !Equal(a, b) {
		t.Error("Equal should ignore positions")
	}
	b.Actions[0].Atomic = false
	if Equal(a, b) {
		t.Error("Equal ignored a semantic change")
	}
}
