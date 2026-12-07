package codegen

import (
	"bytes"
	"errors"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/dshills/faultline/internal/expr"
	"github.com/dshills/faultline/internal/ir"
	"github.com/dshills/faultline/internal/validate"
)

var update = flag.Bool("update", false, "rewrite golden files")

var goldenIRs = []string{"counter", "pingpong", "ledger", "adversarial"}

func goldenResult(t *testing.T, name string) *Result {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "golden", name+".twin.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	return generate(t, data, ir.FormatYAML)
}

func TestGolden(t *testing.T) {
	for _, name := range goldenIRs {
		t.Run(name, func(t *testing.T) {
			r := goldenResult(t, name)
			if again := goldenResult(t, name); !bytes.Equal(again.Source, r.Source) {
				t.Fatal("generation is not deterministic")
			}
			checkSource(t, name, r.Source)
			path := filepath.Join("testdata", "golden", name+".go.golden")
			if *update {
				if err := os.WriteFile(path, r.Source, 0o644); err != nil {
					t.Fatal(err)
				}
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("%v (run with -update)", err)
			}
			if !bytes.Equal(r.Source, want) {
				t.Errorf("generated source differs from %s (run with -update and review the diff)", path)
			}
		})
	}
}

// TestGoldenCompiles builds and vets the golden packages, so the goldens
// stay valid Go.
func TestGoldenCompiles(t *testing.T) {
	if testing.Short() {
		t.Skip("builds a temp module")
	}
	dir := tempModule(t)
	for _, name := range goldenIRs {
		writePackage(t, dir, "golden/"+name, goldenResult(t, name))
	}
	goTool(t, dir, "vet", "./...")
}

// TestOrderServiceSize records the generated size of the §6.2–6.10 example
// (target ≤ 300 code lines, §18.3; failure only above the V-WARN-6 limit).
func TestOrderServiceSize(t *testing.T) {
	tw, err := ir.Load("../expr/testdata/orderservice.twin.yaml")
	if err != nil {
		t.Fatal(err)
	}
	r := generateTwin(t, tw)
	t.Logf("orderservice: %d lines, %d code lines (excluding blank and comment lines)", r.Lines, r.CodeLines)
	if r.CodeLines > validate.MaxGeneratedLines {
		t.Errorf("orderservice generates %d code lines, above %d", r.CodeLines, validate.MaxGeneratedLines)
	}
	if r.CodeLines > 300 {
		t.Logf("above the 300-line target")
	}
	if w := r.SizeWarning(); w != nil {
		t.Errorf("unexpected V-WARN-6: %s", w.Msg)
	}
}

// TestSizeWarning checks V-WARN-6 on both sides of the threshold.
func TestSizeWarning(t *testing.T) {
	var b strings.Builder
	b.WriteString("version: 1\nname: big\nglobals:\n  - {name: g, type: \"int[0..9]\", durability: durable}\nactors: [{name: n, count: 1}]\nactions:\n")
	for i := 0; i < 80; i++ {
		fmt.Fprintf(&b, "  - name: A%d\n    actor: n\n    guard: g < 9\n    effect: |\n      g = g + 1\n      if g > 3 {\n        g = 0\n      }\n", i)
	}
	big := generate(t, []byte(b.String()), ir.FormatYAML)
	w := big.SizeWarning()
	if big.Lines <= validate.MaxGeneratedLines || w == nil || w.ID != expr.WarnGenSize {
		t.Errorf("big twin: %d lines, warning %v", big.Lines, w)
	}
	small := goldenResult(t, "counter")
	if small.SizeWarning() != nil {
		t.Errorf("counter twin (%d lines) warned", small.Lines)
	}
}

func TestCodeLines(t *testing.T) {
	src := "// c\npackage p\n\n/* a\nb */\nvar x = 1 // t\n/* one */ var y = 2\n\t\n"
	if n := CodeLines([]byte(src)); n != 3 {
		t.Errorf("CodeLines = %d, want 3", n)
	}
}

// TestDocWrittenOnce: doc.go is written on first generation only, even
// when edited afterwards (PLAN task 7a); twin_gen.go is always rewritten.
func TestDocWrittenOnce(t *testing.T) {
	r := goldenResult(t, "counter")
	dir := filepath.Join(t.TempDir(), "internal", "faultlinetwin")
	wrote, err := WriteFiles(dir, r)
	if err != nil || !wrote {
		t.Fatalf("first WriteFiles: wrote=%v err=%v", wrote, err)
	}
	doc := filepath.Join(dir, DocFile)
	got, err := os.ReadFile(doc)
	if err != nil || !bytes.Equal(got, r.Doc) {
		t.Fatalf("doc.go = %q, %v", got, err)
	}
	edited := []byte("// Package countertwin is mine now.\npackage countertwin\n")
	if err := os.WriteFile(doc, edited, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, GenFile), []byte("stale"), 0o644); err != nil {
		t.Fatal(err)
	}
	wrote, err = WriteFiles(dir, goldenResult(t, "counter"))
	if err != nil || wrote {
		t.Fatalf("second WriteFiles: wrote=%v err=%v", wrote, err)
	}
	if got, _ := os.ReadFile(doc); !bytes.Equal(got, edited) {
		t.Errorf("doc.go was overwritten: %q", got)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, GenFile)); !bytes.Equal(got, r.Source) {
		t.Errorf("twin_gen.go not regenerated")
	}
}

// TestDocPackageMismatch: after a rename, an existing doc.go with the old
// package clause is reported (ErrDocPackage) and nothing is written.
func TestDocPackageMismatch(t *testing.T) {
	dir := t.TempDir()
	doc := []byte("package oldtwin\n")
	if err := os.WriteFile(filepath.Join(dir, DocFile), doc, 0o644); err != nil {
		t.Fatal(err)
	}
	r := goldenResult(t, "counter")
	if _, err := WriteFiles(dir, r); !errors.Is(err, ErrDocPackage) || !strings.Contains(err.Error(), "oldtwin") {
		t.Fatalf("WriteFiles err = %v, want ErrDocPackage", err)
	}
	if _, err := os.Stat(filepath.Join(dir, GenFile)); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("twin_gen.go written despite the mismatch: %v", err)
	}
	if _, err := WriteDocIfAbsent(dir, r.Doc); !errors.Is(err, ErrDocPackage) {
		t.Errorf("WriteDocIfAbsent err = %v", err)
	}
	// A doc.go that does not parse is reported too.
	if err := os.WriteFile(filepath.Join(dir, DocFile), []byte("not go"), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteFiles(dir, r); err == nil {
		t.Error("unparsable doc.go accepted")
	}
}

// TestWriteLeavesNoPartialFiles: a failed write leaves neither doc.go nor
// a temporary file behind.
func TestWriteLeavesNoPartialFiles(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("permissions are not enforced for root")
	}
	r := goldenResult(t, "counter")
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o755) })
	if _, err := WriteFiles(dir, r); err == nil {
		t.Fatal("WriteFiles into a read-only directory succeeded")
	}
	if _, err := WriteDocIfAbsent(dir, r.Doc); err == nil {
		t.Fatal("WriteDocIfAbsent into a read-only directory succeeded")
	}
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(ents) != 0 {
		t.Errorf("left files behind: %v", ents)
	}
	// Successful writes leave no temporary files either.
	ok := t.TempDir()
	if _, err := WriteFiles(ok, r); err != nil {
		t.Fatal(err)
	}
	ents, _ = os.ReadDir(ok)
	if len(ents) != 2 {
		t.Errorf("files after WriteFiles: %v", ents)
	}
}

func TestPackageName(t *testing.T) {
	for in, want := range map[string]string{"orderservice": "orderservicetwin", "ping-pong": "pingpongtwin", "My_Twin2": "mytwin2twin", "9x": "x9xtwin"} {
		if got := PackageName(in); got != want {
			t.Errorf("PackageName(%q) = %q, want %q", in, got, want)
		}
	}
	if r := goldenResult(t, "pingpong"); r.Package != "pingpongtwin" || !bytes.Contains(r.Source, []byte("\npackage pingpongtwin\n")) {
		t.Errorf("package %q", r.Package)
	}
}

func TestHeaderAndOptions(t *testing.T) {
	data, err := os.ReadFile(filepath.Join("testdata", "golden", "counter.twin.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	tw, err := ir.Parse(data, ir.FormatYAML)
	if err != nil {
		t.Fatal(err)
	}
	c, _ := expr.Check(tw)
	r, err := Generate(tw, c, Options{Version: "v1.2.3", Package: "custom"})
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf("// Code generated by faultline v1.2.3 from .faultline/twin.yaml (sha256 %s). DO NOT EDIT.\n", ir.Hash(tw))
	if !strings.HasPrefix(string(r.Source), want) {
		t.Errorf("header = %q", strings.SplitN(string(r.Source), "\n", 2)[0])
	}
	if !bytes.Contains(r.Source, []byte("\npackage custom\n")) || !bytes.Contains(r.Doc, []byte("package custom\n")) {
		t.Error("package override not applied")
	}
}

func TestGenerateRejectsUncheckedTwin(t *testing.T) {
	data := []byte("version: 1\nname: bad\nactors: [{name: n, count: 1}]\nactions:\n  - name: A\n    actor: n\n    effect: y = 1\n")
	tw, err := ir.Parse(data, ir.FormatYAML)
	if err != nil {
		t.Fatal(err)
	}
	c, ds := expr.Check(tw)
	if !expr.HasErrors(ds) {
		t.Fatal("expected check errors")
	}
	if _, err := Generate(tw, c, Options{}); !errors.Is(err, ErrNotChecked) {
		t.Errorf("err = %v, want ErrNotChecked", err)
	}
	if _, err := Generate(tw, nil, Options{}); !errors.Is(err, ErrNotChecked) {
		t.Errorf("nil checked: err = %v", err)
	}
}

// TestGeneratedIdentifiers parses every golden package and checks that no
// package-level identifier is a Go keyword, a predeclared identifier, or
// the runtime import name, and that none is declared twice (go vet in
// TestGoldenCompiles catches the latter too; this names the culprit).
func TestGeneratedIdentifiers(t *testing.T) {
	for _, name := range goldenIRs {
		r := goldenResult(t, name)
		f, err := parser.ParseFile(token.NewFileSet(), name+".go", r.Source, 0)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		seen := map[string]bool{}
		check := func(id string) {
			switch {
			case token.IsKeyword(id), types.Universe.Lookup(id) != nil, id == "twinrt":
				t.Errorf("%s: generated identifier %q is reserved", name, id)
			case seen[id]:
				t.Errorf("%s: identifier %q declared twice", name, id)
			}
			seen[id] = true
		}
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				check(d.Name.Name)
			case *ast.GenDecl:
				for _, s := range d.Specs {
					if vs, ok := s.(*ast.ValueSpec); ok {
						for _, n := range vs.Names {
							if n.Name != "_" {
								check(n.Name)
							}
						}
					}
				}
			}
		}
	}
}
