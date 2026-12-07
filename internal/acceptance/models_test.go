// Package acceptance holds acceptance tests over the reference models of
// SPEC.md §16.2 (testdata/models).
package acceptance

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dshills/faultline/internal/expr"
	"github.com/dshills/faultline/internal/ir"
	"github.com/dshills/faultline/internal/validate"
)

// modelsDir is the reference-model directory relative to this package.
const modelsDir = "../../testdata/models"

// referenceModels lists the models of SPEC.md §16.2.
var referenceModels = []string{
	"lost_update",
	"torn_transfer",
	"double_apply",
	"stale_leader",
	"cache_after_crash",
	"order_lifecycle",
}

var variants = []string{"buggy", "fixed"}

// loadModel loads and validates one reference twin against the SPEC.md
// its sources.spec.path names (relative to the model directory).
func loadModel(t *testing.T, model, variant string) (*ir.Twin, *validate.Result) {
	t.Helper()
	dir := filepath.Join(modelsDir, model)
	twinPath := filepath.Join(dir, variant+".twin.yaml")
	tw, err := ir.Load(twinPath)
	if err != nil {
		if ds, ok := validate.LoadDiagnostics(err); ok {
			for _, d := range ds {
				t.Errorf("%s: %s", twinPath, d.String())
			}
			t.FailNow()
		}
		t.Fatalf("load %s: %v", twinPath, err)
	}
	if tw.Sources.Spec == nil {
		t.Fatalf("%s: sources.spec is missing", twinPath)
	}
	specPath := filepath.Join(dir, filepath.FromSlash(tw.Sources.Spec.Path))
	data, err := os.ReadFile(specPath)
	if err != nil {
		t.Fatalf("read spec for %s: %v", twinPath, err)
	}
	in := validate.Inputs{Spec: &validate.Document{
		Name: filepath.ToSlash(filepath.Join("testdata/models", model, tw.Sources.Spec.Path)),
		Data: data,
	}}
	return tw, validate.Validate(tw, in)
}

func TestReferenceModelsValidate(t *testing.T) {
	for _, model := range referenceModels {
		for _, variant := range variants {
			t.Run(model+"/"+variant, func(t *testing.T) {
				tw, res := loadModel(t, model, variant)
				for _, d := range res.Diagnostics {
					switch {
					case d.Severity == expr.Error:
						t.Errorf("error: %s", d.String())
					case d.ID == expr.WarnStale:
						// The recorded spec hash must track SPEC.md.
						t.Errorf("stale spec hash: %s", d.String())
					default:
						t.Logf("warning: %s", d.String())
					}
				}
				t.Logf("state-space bound: %s", validate.FormatBound(res.StateSpace))
				if strings.TrimSpace(tw.Description) == "" {
					t.Error("description is empty")
				}
				if tw.Name != model {
					t.Errorf("name = %q, want %q", tw.Name, model)
				}
			})
		}
	}
}

func TestReferenceModelsVariantsDiffer(t *testing.T) {
	for _, model := range referenceModels {
		t.Run(model, func(t *testing.T) {
			buggy, _ := loadModel(t, model, "buggy")
			fixed, _ := loadModel(t, model, "fixed")
			if buggy.Description == fixed.Description {
				t.Error("buggy and fixed descriptions are identical")
			}
			if ir.Hash(buggy) == ir.Hash(fixed) {
				t.Error("buggy and fixed IR hashes are identical")
			}
		})
	}
}

// TestReferenceModelsNegativeControl checks that the validation above is
// not vacuous: against a truncated spec, refs fall outside the document
// (V-REF-2 errors) and the recorded hash no longer matches (V-WARN-5).
func TestReferenceModelsNegativeControl(t *testing.T) {
	tw, _ := loadModel(t, "lost_update", "buggy")
	res := validate.Validate(tw, validate.Inputs{Spec: &validate.Document{
		Name: "testdata/models/lost_update/SPEC.md",
		Data: []byte("# truncated\n"),
	}})
	var refErr, stale bool
	for _, d := range res.Diagnostics {
		refErr = refErr || (d.Severity == expr.Error && strings.HasPrefix(d.ID, "V-REF"))
		stale = stale || d.ID == expr.WarnStale
	}
	if !refErr {
		t.Error("truncated spec: want a V-REF error")
	}
	if !stale {
		t.Error("truncated spec: want V-WARN-5")
	}
}

// TestReferenceModelsComplete guards against a model directory being
// added or removed without updating referenceModels.
func TestReferenceModelsComplete(t *testing.T) {
	entries, err := os.ReadDir(modelsDir)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, e := range entries {
		if e.IsDir() {
			got = append(got, e.Name())
		}
	}
	want := map[string]bool{}
	for _, m := range referenceModels {
		want[m] = true
	}
	for _, m := range got {
		if !want[m] {
			t.Errorf("unexpected model directory %s", m)
		}
		delete(want, m)
	}
	for m := range want {
		t.Errorf("missing model directory %s", m)
	}
}
