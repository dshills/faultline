package expr

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// TestInjectionCorpus checks that every program in testdata/injection is
// rejected with a safety diagnostic (V-SAFE-*) in every position: as a
// guard, an effect, an invariant, and on_restart.
func TestInjectionCorpus(t *testing.T) {
	files, err := filepath.Glob("testdata/injection/*.txt")
	if err != nil || len(files) < 30 {
		t.Fatalf("corpus: %v (%d files)", err, len(files))
	}
	tw := example(t)
	positions := []struct {
		name   string
		action int
		mode   Mode
	}{
		{"guard", actPay, ModeExpr},
		{"effect", actPay, ModeBlock},
		{"invariant", invariant, ModeExpr},
		{"on_restart", invariant, ModeBlock},
	}
	for _, f := range files {
		data, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		text := strings.TrimRight(string(data), "\n")
		for _, p := range positions {
			_, ds := CheckSnippet(tw, p.action, text, p.mode)
			safe := false
			for _, d := range ds {
				if strings.HasPrefix(d.ID, "V-SAFE-") {
					safe = true
				}
			}
			if !safe {
				t.Errorf("%s as %s: not rejected by a safety check:\n%s", filepath.Base(f), p.name, diagIDs(ds))
			}
		}
	}
}
