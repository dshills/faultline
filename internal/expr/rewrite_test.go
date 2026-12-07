package expr

import (
	"strings"
	"testing"
)

func TestRewrite(t *testing.T) {
	tests := []struct {
		name, in string
		mode     Mode
		want     string
	}{
		{"at ident", "x@s", ModeExpr, "at ( x , s )"},
		{"at parenthesized then field", "x@(m.dst).f", ModeExpr, "at ( x , ( m . dst ) ) . f"},
		{"at in comparison", "len(wal@s) == 0", ModeExpr, "len ( at ( wal , s ) ) == 0"},
		{"all", "all(v in D, v > 1)", ModeExpr, "__all ( D , v , v > 1 )"},
		{"any nested domain", "any(v in instances(server), x@v == 1)", ModeExpr, "__any ( instances ( server ) , v , at ( x , v ) == 1 )"},
		{"empty", "a == {}", ModeExpr, "a == empty ( )"},
		{"record literal kept", "o == Order{status: paid}", ModeExpr, "o == Order { status : paid }"},
		{"hash comment", "f(x) # c '#'", ModeExpr, "f ( x )"},
		{"hash in string", `fail("a # b")`, ModeExpr, `fail ( "a # b" )`},
		{"let", "let x = 1", ModeBlock, blockPrefix + "x := 1\n}\n"},
		{"for", "for v in D { x = v }", ModeBlock, blockPrefix + "for v := range __in ( D ) { x = v }\n}\n"},
		{"choose", "choose c in instances(a) { send(ch, c, 1) }", ModeBlock, blockPrefix + "for c := range __choose ( instances ( a ) ) { send ( ch , c , 1 ) }\n}\n"},
		{"empty in assignment", "b = {}", ModeBlock, blockPrefix + "b = empty ( )\n}\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			src, ds := Rewrite(tt.in, tt.mode)
			if len(ds) > 0 {
				t.Fatalf("diagnostics: %v", ds)
			}
			if src.Go != tt.want {
				t.Errorf("Rewrite(%q) = %q, want %q", tt.in, src.Go, tt.want)
			}
		})
	}
}

func TestRewriteRejects(t *testing.T) {
	tests := []struct {
		in   string
		mode Mode
		id   string
	}{
		{"__all(D, v, true)", ModeExpr, SafeIdent},
		{"x := 1", ModeBlock, SafeNode},
		{"x@", ModeExpr, SafeParse},
		{"@x", ModeExpr, SafeParse},
		{"x@(a", ModeExpr, SafeParse},
		{"all(v, true)", ModeExpr, SafeCall}, // not the quantifier form, so a call to an unknown function
		{"for v in D x = v", ModeBlock, SafeParse},
	}
	for _, tt := range tests {
		_, ds := Parse(tt.in, tt.mode)
		if !hasID(ds, tt.id) {
			t.Errorf("Parse(%q): want %s, got\n%s", tt.in, tt.id, diagIDs(ds))
		}
	}
}

// TestPositions checks that diagnostics point at the original text, not
// at the rewritten Go.
func TestPositions(t *testing.T) {
	tw := example(t)
	tests := []struct {
		action    int
		mode      Mode
		text      string
		line, col int
	}{
		{actPay, ModeExpr, "has(payments, nope)", 1, 15},
		{actPay, ModeExpr, "len(wal@self) == nope", 1, 18},
		{invariant, ModeExpr, "all(i in OrderID, nope)", 1, 19},
		{actHandleRequest, ModeBlock, "let a = 1\nfor w in wal {\n  cache[w] = nope\n}", 3, 14},
		{actHandleRequest, ModeBlock, "# c\nchoose s in instances(server) { b = 1 }", 2, 33},
	}
	for _, tt := range tests {
		_, ds := CheckSnippet(tw, tt.action, tt.text, tt.mode)
		if len(ds) != 1 {
			t.Errorf("%q: want one diagnostic, got\n%s", tt.text, diagIDs(ds))
			continue
		}
		if ds[0].Line != tt.line || ds[0].Col != tt.col {
			t.Errorf("%q: at %d:%d, want %d:%d (%s)", tt.text, ds[0].Line, ds[0].Col, tt.line, tt.col, ds[0].Msg)
		}
	}
}

func TestParseLimits(t *testing.T) {
	if _, ds := Parse(strings.Repeat("1+", MaxTextLen), ModeExpr); !hasID(ds, SafeParse) {
		t.Errorf("long text: %s", diagIDs(ds))
	}
	if _, ds := Parse("", ModeExpr); !hasID(ds, SafeParse) {
		t.Errorf("empty: %s", diagIDs(ds))
	}
	deep := strings.Repeat("(", MaxDepth+5) + "1" + strings.Repeat(")", MaxDepth+5)
	if _, ds := Parse(deep, ModeExpr); !hasID(ds, SafeNode) {
		t.Errorf("deep: %s", diagIDs(ds))
	}
}
