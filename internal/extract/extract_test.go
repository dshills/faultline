package extract

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dshills/faultline/internal/exitcode"
	"github.com/dshills/faultline/internal/ir"
	"github.com/dshills/faultline/internal/llm/fake"
)

const spec = `# Counter
Intro text without rules.

## Storage
The counter must equal completed increments.

## Workers
Workers never skip a read.

## Ops
Operators always page on errors.
`

const validIR = `{"version":1,"name":"counter",
 "globals":[{"name":"counter","type":"int[0..2]","durability":"durable","refs":["SPEC.md:5"]}],
 "actors":[{"name":"w","count":2,"state":[]}],
 "actions":[{"name":"Inc","actor":"w","guard":"counter < 2","effect":"counter = counter + 1","refs":["SPEC.md:5"]}],
 "invariants":[{"name":"Small","expr":"counter <= 2","refs":["SPEC.md:5"]}],
 "assumptions":[{"text":"two workers","refs":["SPEC.md:2"]}]}`

func opts(t *testing.T, texts ...string) (Options, *fake.Provider) {
	t.Helper()
	dir := t.TempDir()
	p := fake.NewFromTexts(texts...)
	return Options{
		Provider: p, ProviderName: "fake", Model: "m",
		Spec:              Doc{Name: "SPEC.md", Data: []byte(spec)},
		MaxRepairAttempts: 2,
		Validate:          func(*ir.Twin, []Doc) ([]string, []string) { return nil, nil },
		TwinPath:          filepath.Join(dir, "twin.yaml"), BakPath: filepath.Join(dir, "twin.yaml.bak"),
		RejectedPath: filepath.Join(dir, "twin.rejected.yaml"), CoveragePath: filepath.Join(dir, "coverage.json"),
		CacheDir: filepath.Join(dir, "cache"),
	}, p
}

func TestExtractValid(t *testing.T) {
	o, _ := opts(t, validIR)
	r, err := Run(context.Background(), o)
	if err != nil {
		t.Fatal(err)
	}
	if r.Repairs != 0 || r.Twin.Sources.Spec == nil || r.Twin.Sources.Spec.SHA256 != ir.HashBytes([]byte(spec)) {
		t.Fatalf("%+v", r)
	}
	y, _ := os.ReadFile(o.TwinPath)
	if _, err := ir.Parse(y, ir.FormatYAML); err != nil {
		t.Fatalf("written twin.yaml does not load: %v\n%s", err, y)
	}
	// Coverage: 3 normative sections, Storage (lines 4-6) referenced.
	if len(r.Coverage.Uncovered) != 2 || r.Coverage.Uncovered[0].Heading != "Workers" || r.Coverage.Uncovered[1].Heading != "Ops" {
		t.Fatalf("uncovered %+v", r.Coverage.Uncovered)
	}
	if len(r.Coverage.Assumptions) != 1 {
		t.Fatalf("assumptions %+v", r.Coverage.Assumptions)
	}
	// Second extraction with --force hits the cache and backs up.
	o2 := o
	o2.Provider = fake.NewFromTexts()
	o2.Force = true
	r2, err := Run(context.Background(), o2)
	if err != nil || !r2.CacheHit || !r2.BackedUp {
		t.Fatalf("cache: %+v %v", r2, err)
	}
}

func TestExtractRefusesWithoutForce(t *testing.T) {
	o, _ := opts(t, validIR)
	if err := os.WriteFile(o.TwinPath, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := Run(context.Background(), o)
	if exitcode.FromError(err) != exitcode.Usage {
		t.Fatalf("err = %v", err)
	}
}

func TestExtractRepair(t *testing.T) {
	o, p := opts(t, `{"version":1}`, validIR)
	r, err := Run(context.Background(), o)
	if err != nil || r.Repairs != 1 {
		t.Fatalf("%+v %v", r, err)
	}
	reqs := p.Requests()
	if len(reqs) != 2 || !strings.Contains(reqs[1].User, "Diagnostics:") {
		t.Fatal("repair prompt missing diagnostics")
	}
}

func TestExtractGivesUp(t *testing.T) {
	o, _ := opts(t, `{"version":1}`, `{"version":1}`, `not json`)
	_, err := Run(context.Background(), o)
	if exitcode.FromError(err) != exitcode.Extraction {
		t.Fatalf("err = %v", err)
	}
	if b, err := os.ReadFile(o.RejectedPath); err != nil || !strings.Contains(string(b), "Rejected") {
		t.Fatalf("rejected file: %s %v", b, err)
	}
	if _, err := os.Stat(o.TwinPath); err == nil {
		t.Fatal("twin.yaml written on failure")
	}
}

func TestValidatorErrorsTriggerRepair(t *testing.T) {
	o, _ := opts(t, validIR, validIR)
	calls := 0
	o.Validate = func(*ir.Twin, []Doc) ([]string, []string) {
		calls++
		if calls == 1 {
			return []string{"V-TYPE-1: bad"}, nil
		}
		return nil, []string{"V-WARN-1: meh"}
	}
	r, err := Run(context.Background(), o)
	if err != nil || r.Repairs != 1 || len(r.Warnings) != 1 {
		t.Fatalf("%+v %v", r, err)
	}
}

func TestPromptContents(t *testing.T) {
	s := SystemPrompt()
	for _, want := range []string{"Model only what", "durable", "exactly once", "assumptions", "Expression and Statement Language", "Worked examples"} {
		if !strings.Contains(s, want) {
			t.Errorf("system prompt lacks %q", want)
		}
	}
	if NumberLines([]byte("a\nb\n")) != "1: a\n2: b\n" {
		t.Fatal("numbering")
	}
}

func TestExamplesLoad(t *testing.T) {
	ex := mustRead("examples.md")
	parts := strings.Split(ex, "```json\n")
	if len(parts) != 3 {
		t.Fatalf("want 2 JSON examples, got %d", len(parts)-1)
	}
	for i, p := range parts[1:] {
		body, _, ok := strings.Cut(p, "```")
		if !ok {
			t.Fatalf("example %d: unterminated block", i+1)
		}
		if _, err := ir.Parse([]byte(body), ir.FormatJSON); err != nil {
			t.Errorf("example %d does not load: %v", i+1, err)
		}
	}
}

func TestExtractNoClobberRace(t *testing.T) {
	o, _ := opts(t, validIR)
	o.Validate = func(*ir.Twin, []Doc) ([]string, []string) {
		// Simulates a hand-written twin.yaml appearing mid-extraction.
		_ = os.WriteFile(o.TwinPath, []byte("mine"), 0o644)
		return nil, nil
	}
	_, err := Run(context.Background(), o)
	if exitcode.FromError(err) != exitcode.Usage {
		t.Fatalf("want usage error, got %v", err)
	}
	if b, _ := os.ReadFile(o.TwinPath); string(b) != "mine" {
		t.Fatalf("twin.yaml replaced: %q", b)
	}
}

func TestExtractNoCacheSkipsWrite(t *testing.T) {
	o, _ := opts(t, validIR)
	o.NoCache = true
	if _, err := Run(context.Background(), o); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(o.CacheDir); !os.IsNotExist(err) {
		t.Fatalf("cache written despite NoCache: %v", err)
	}
}

func TestSections(t *testing.T) {
	doc := "# A\n" +
		"```go\n~~~\n# not a heading\n```\n" +
		"   ## B ##\n" +
		"````\n```\n# still code\n````\n" +
		"\nC title\n=====\n" +
		"para\nD two\n---\n" +
		"\n- item\n---\n" +
		"#nospace\n"
	got := Sections([]byte(doc))
	var names []string
	for _, s := range got {
		names = append(names, s.Heading)
	}
	if strings.Join(names, "|") != "A|B|C title|para D two" {
		t.Fatalf("got %q (%+v)", names, got)
	}
}

func TestResolveDoc(t *testing.T) {
	names := []string{"specs/SPEC.md", "specs/PLAN.md"}
	for ref, want := range map[string]int{"specs/SPEC.md": 0, "SPEC.md": 0, "PLAN.md": 1, "x/specs/PLAN.md": 1, "OTHER.md": -1} {
		if got := ResolveDoc(ref, names); got != want {
			t.Errorf("%s: got %d want %d", ref, got, want)
		}
	}
	if got := ResolveDoc("SPEC.md", []string{"a/SPEC.md", "b/SPEC.md"}); got != -1 {
		t.Errorf("ambiguous: got %d", got)
	}
}
