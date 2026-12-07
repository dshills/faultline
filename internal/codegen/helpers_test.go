package codegen

import (
	"bytes"
	"go/ast"
	"go/importer"
	"go/parser"
	"go/token"
	"go/types"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/dshills/faultline/internal/expr"
	"github.com/dshills/faultline/internal/ir"
)

// generate parses an IR document, checks it, and generates its package.
func generate(t testing.TB, data []byte, format ir.Format) *Result {
	t.Helper()
	tw, err := ir.Parse(data, format)
	if err != nil {
		t.Fatalf("parse IR: %v", err)
	}
	return generateTwin(t, tw)
}

func generateTwin(t testing.TB, tw *ir.Twin) *Result {
	t.Helper()
	c, ds := expr.Check(tw)
	if expr.HasErrors(ds) {
		var b strings.Builder
		for _, d := range ds {
			b.WriteString(d.String() + "\n")
		}
		t.Fatalf("check IR %s:\n%s", tw.Name, b.String())
	}
	r, err := Generate(tw, c, Options{Version: "test"})
	if err != nil {
		t.Fatalf("generate %s: %v", tw.Name, err)
	}
	return r
}

// tempModule creates a throwaway module that resolves the faultline module
// to this repository with a replace directive (§10.2 environment).
func tempModule(t testing.TB) string {
	t.Helper()
	root, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	mod := "module codegentest\n\ngo 1.23\n\nrequire github.com/dshills/faultline v0.0.0\n\nreplace github.com/dshills/faultline => " + strconv.Quote(root) + "\n"
	writeFile(t, filepath.Join(dir, "go.mod"), []byte(mod))
	return dir
}

func writeFile(t testing.TB, path string, data []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, data, 0o644); err != nil {
		t.Fatal(err)
	}
}

// writePackage writes a generated package into dir/rel.
func writePackage(t testing.TB, dir, rel string, r *Result) {
	t.Helper()
	pdir := filepath.Join(dir, filepath.FromSlash(rel))
	if err := os.MkdirAll(pdir, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := WriteFiles(pdir, r); err != nil {
		t.Fatal(err)
	}
}

// goTool runs the go command in dir with the normalized build environment.
func goTool(t testing.TB, dir string, args ...string) []byte {
	t.Helper()
	cmd := exec.Command("go", args...)
	cmd.Dir = dir
	env := []string{}
	for _, kv := range os.Environ() {
		switch strings.SplitN(kv, "=", 2)[0] {
		case "GOFLAGS", "GOPROXY", "GOWORK", "GOTOOLCHAIN", "CGO_ENABLED":
			continue
		}
		env = append(env, kv)
	}
	env = append(env, "GOFLAGS=-mod=mod", "GOPROXY=off", "GOWORK=off", "GOTOOLCHAIN=local", "CGO_ENABLED=0")
	cmd.Env = env
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("go %s: %v\n%s\n%s", strings.Join(args, " "), err, stderr.String(), stdout.String())
	}
	return stdout.Bytes()
}

// generatedOutputs returns every generated source the §17 checks cover:
// the golden files and the twelve reference models (testdata/models) run
// through Generate.
func generatedOutputs(t *testing.T) map[string][]byte {
	t.Helper()
	out := map[string][]byte{}
	goldens, err := filepath.Glob(filepath.Join("testdata", "golden", "*.go.golden"))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range goldens {
		data, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		out[p] = data
	}
	models, err := filepath.Glob(filepath.Join("..", "..", "testdata", "models", "*", "*.twin.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range models {
		tw, err := ir.Load(p)
		if err != nil {
			t.Fatalf("%s: %v", p, err)
		}
		out[p] = generateTwin(t, tw).Source
	}
	if len(goldens) < 4 || len(models) < 12 {
		t.Fatalf("found %d goldens and %d reference models, want at least 4 and 12", len(goldens), len(models))
	}
	return out
}

// runtimeRefs type-checks a generated file against the twinrt sources and
// returns every twinrt object it references by name: package-level
// identifiers as "Name", fields and methods as "Type.Name".
func runtimeRefs(t *testing.T, fset *token.FileSet, imp types.Importer, name string, src []byte) map[string]token.Position {
	t.Helper()
	f, err := parser.ParseFile(fset, name, src, 0)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	info := &types.Info{Uses: map[*ast.Ident]types.Object{}, Selections: map[*ast.SelectorExpr]*types.Selection{}}
	conf := types.Config{Importer: imp}
	if _, err := conf.Check("gen", fset, []*ast.File{f}, info); err != nil {
		t.Fatalf("%s: type-check: %v", name, err)
	}
	refs := map[string]token.Position{}
	for id, obj := range info.Uses {
		if obj == nil || obj.Pkg() == nil || obj.Pkg().Path() != RuntimeImport {
			continue
		}
		key := obj.Name()
		switch o := obj.(type) {
		case *types.Func:
			if recv := o.Type().(*types.Signature).Recv(); recv != nil {
				key = recvName(recv.Type()) + "." + key
			}
		case *types.Var:
			if o.IsField() {
				key = ownerOfField(info, id, o) + "." + key
			}
		}
		if _, ok := refs[key]; !ok {
			refs[key] = fset.Position(id.Pos())
		}
	}
	return refs
}

func recvName(t types.Type) string {
	if p, ok := t.(*types.Pointer); ok {
		t = p.Elem()
	}
	if n, ok := t.(*types.Named); ok {
		return n.Obj().Name()
	}
	return t.String()
}

// ownerOfField names the struct type declaring field v. Fields are
// reached through selectors (x.V) or composite-literal keys (Name: ...).
func ownerOfField(info *types.Info, id *ast.Ident, v *types.Var) string {
	for sel, s := range info.Selections {
		if sel.Sel == id {
			return recvName(s.Recv())
		}
	}
	scope := v.Pkg().Scope()
	for _, n := range scope.Names() {
		tn, ok := scope.Lookup(n).(*types.TypeName)
		if !ok {
			continue
		}
		if st, ok := tn.Type().Underlying().(*types.Struct); ok {
			for i := 0; i < st.NumFields(); i++ {
				if st.Field(i) == v {
					return n
				}
			}
		}
	}
	return "?"
}

// TestGeneratedRuntimeAllowList is §17 / PLAN Phase 13 checks (a) and (c):
// every generated file imports exactly twinrt, and every twinrt
// identifier, field, and method it references is in runtimeHelpers.
func TestGeneratedRuntimeAllowList(t *testing.T) {
	if testing.Short() {
		t.Skip("type-checks twinrt from source")
	}
	fset := token.NewFileSet()
	imp := importer.ForCompiler(fset, "source", nil)
	used := map[string]bool{}
	for name, src := range generatedOutputs(t) {
		f, err := parser.ParseFile(token.NewFileSet(), name, src, parser.ImportsOnly)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if len(f.Imports) != 1 || f.Imports[0].Path.Value != strconv.Quote(RuntimeImport) || f.Imports[0].Name != nil {
			t.Errorf("%s: imports must be exactly %q", name, RuntimeImport)
		}
		for ref, pos := range runtimeRefs(t, fset, imp, name, src) {
			used[ref] = true
			if !RuntimeHelperAllowed(ref) {
				t.Errorf("%s: references twinrt %s, which is not in the codegen helper allow-list", pos, ref)
			}
		}
	}
	t.Logf("%d of %d allow-listed twinrt identifiers are used by the covered outputs", len(used), len(runtimeHelpers))
}

// TestRuntimeHelpersExist keeps the allow-list honest: every entry names
// an exported twinrt identifier, field, or method.
func TestRuntimeHelpersExist(t *testing.T) {
	if testing.Short() {
		t.Skip("type-checks twinrt from source")
	}
	pkg, err := importer.ForCompiler(token.NewFileSet(), "source", nil).Import(RuntimeImport)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range RuntimeHelpers() {
		typ, member, qualified := strings.Cut(name, ".")
		obj := pkg.Scope().Lookup(typ)
		if obj == nil || !obj.Exported() {
			t.Errorf("allow-list entry %s: twinrt has no exported %s", name, typ)
			continue
		}
		if !qualified {
			continue
		}
		if o, _, _ := types.LookupFieldOrMethod(types.NewPointer(obj.Type()), true, pkg, member); o == nil || !o.Exported() {
			t.Errorf("allow-list entry %s: %s has no exported field or method %s", name, typ, member)
		}
	}
}

// TestRuntimeAllowListRejects is the negative control: a file that reaches
// a twinrt API outside the list (here Replay) is reported.
func TestRuntimeAllowListRejects(t *testing.T) {
	if testing.Short() {
		t.Skip("type-checks twinrt from source")
	}
	src := []byte("package p\n\nimport \"github.com/dshills/faultline/twinrt\"\n\nvar _ = twinrt.Replay\n\nfunc f(x *twinrt.Exec) { x.Set(0, twinrt.Bool(true)); _ = x.Err() }\n")
	fset := token.NewFileSet()
	refs := runtimeRefs(t, fset, importer.ForCompiler(fset, "source", nil), "neg.go", src)
	var bad []string
	for ref := range refs {
		if !RuntimeHelperAllowed(ref) {
			bad = append(bad, ref)
		}
	}
	sort.Strings(bad)
	if strings.Join(bad, ",") != "Exec.Err,Replay" {
		t.Errorf("disallowed refs = %v, want [Exec.Err Replay]", bad)
	}
}
