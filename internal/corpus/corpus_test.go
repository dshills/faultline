package corpus

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/dshills/faultline/twinrt"
)

func schema() *twinrt.Schema {
	return &twinrt.Schema{
		Name:   "t",
		Actors: []twinrt.ActorSchema{{Name: "server", Count: 2}},
		Actions: []twinrt.ActionSchema{
			{Name: "Pay", Actor: "server", Params: []twinrt.FieldRef{{Name: "id", Type: *twinrt.IntType(0, 2)}}},
		},
	}
}

func trace(kind twinrt.TraceKind, id int64) twinrt.Trace {
	return twinrt.Trace{
		TraceVersion: twinrt.TraceVersion,
		Twin:         twinrt.TraceTwin{Name: "t", IRSHA256: "h"},
		Kind:         kind,
		Violation:    "Inv",
		Events: []twinrt.Event{{Type: twinrt.EventAction, Instance: twinrt.InstanceRef{Actor: "server"},
			Action: "Pay", Params: map[string]twinrt.Value{"id": twinrt.Int(twinrt.IntType(0, 2), id)}}},
	}
}

func TestWriteDedupeAndLoad(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "corpus")
	id, wrote, err := Write(dir, trace(twinrt.TraceCounterexample, 1))
	if err != nil || !wrote {
		t.Fatalf("%v %v", wrote, err)
	}
	id2, wrote, err := Write(dir, trace(twinrt.TraceCounterexample, 1))
	if err != nil || wrote || id2 != id {
		t.Fatalf("dedupe failed: %v %v %v", id2, wrote, err)
	}
	if _, _, err := Write(dir, trace(twinrt.TraceDivergence, 2)); err != nil {
		t.Fatal(err)
	}
	// An obsolete trace: action renamed.
	bad := `{"trace_version":1,"twin":{"name":"t","ir_sha256":"h"},"kind":"counterexample","violation":"Inv","events":[{"type":"action","instance":"server#0","action":"Old","params":{}}]}`
	if err := os.WriteFile(filepath.Join(dir, "000000000000.trace.json"), []byte(bad), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "111111111111.trace.json"), []byte("{"), 0o644); err != nil {
		t.Fatal(err)
	}
	ents, err := Load(dir, schema(), Counterexamples)
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 3 {
		t.Fatalf("got %d entries", len(ents))
	}
	if !ents[0].Obsolete || ents[1].Err == nil || ents[1].Obsolete || ents[2].Err != nil || ents[2].ID != id {
		t.Fatalf("unexpected entries: %+v", ents)
	}
	all, _ := Load(dir, schema(), All)
	div, _ := Load(dir, schema(), Divergences)
	if len(all) != 4 || len(div) != 1 {
		t.Fatalf("all=%d div=%d", len(all), len(div))
	}
}

func TestLoadMissingDir(t *testing.T) {
	ents, err := Load(filepath.Join(t.TempDir(), "nope"), schema(), All)
	if err != nil || ents != nil {
		t.Fatalf("%v %v", ents, err)
	}
}

func TestConcurrentWriteDedupes(t *testing.T) {
	dir := t.TempDir()
	const n = 16
	wrote := make(chan bool, n)
	for range n {
		go func() {
			_, w, err := Write(dir, trace(twinrt.TraceCounterexample, 2))
			if err != nil {
				t.Error(err)
			}
			wrote <- w
		}()
	}
	count := 0
	for range n {
		if <-wrote {
			count++
		}
	}
	if count != 1 {
		t.Fatalf("%d writers reported a new file", count)
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 {
		t.Fatalf("%d files left (temp files leaked?)", len(ents))
	}
}
