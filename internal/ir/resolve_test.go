package ir

import (
	"strings"
	"testing"
)

// Tests for the D2 node-level scalar resolver (PLAN.md §0.2 D2, Phase 3 risks).

func TestYAML11WordsAreStrings(t *testing.T) {
	src := strings.Replace(minimal, "  T: int[0..2]", "  T: int[0..2]\n  Switch: enum{on, off, yes, no}", 1)
	src = strings.Replace(src, "        durability: durable\n", `        durability: durable
      - name: sw
        type: Switch
        durability: volatile
        init: off
`, 1)
	src = strings.Replace(src, "    guard: x < 2\n", "    params:\n      - {name: no, type: Switch}\n      - {name: yes, type: bool}\n    guard: x < 2\n", 1)
	src += "observe: [on, off]\n"
	tw := mustParse(t, src)
	if got := tw.TypeDecl("Switch").Type.Members; strings.Join(got, ",") != "on,off,yes,no" {
		t.Errorf("members = %v", got)
	}
	if init := tw.Actors[0].State[1].Init; init == nil || init.Text != "off" {
		t.Errorf("init = %+v, want string \"off\"", init)
	}
	if p := tw.Actions[0].Params; p[0].Name != "no" || p[1].Name != "yes" {
		t.Errorf("params = %+v", p)
	}
	if tw.Observe[0].Text != "on" || tw.Observe[1].Text != "off" {
		t.Errorf("observe = %+v", tw.Observe)
	}
}

func TestYAML11BooleanConstantRejected(t *testing.T) {
	src := strings.Replace(minimal, "  N: 2", "  N: 2\n  F: yes", 1)
	wantErr(t, src, FormatYAML, `constant must be an integer or boolean literal, found string "yes"`)
	src = strings.Replace(minimal, "  N: 2", "  N: 2\n  F: true\n  G: false\n  H: -5\n  Z: 0", 1)
	tw := mustParse(t, src)
	if c := tw.Constant("F"); c.Kind != ConstBool || !c.Bool {
		t.Errorf("F = %+v", c)
	}
	if c := tw.Constant("G"); c.Kind != ConstBool || c.Bool {
		t.Errorf("G = %+v", c)
	}
	if c := tw.Constant("H"); c.Kind != ConstInt || c.Int != -5 {
		t.Errorf("H = %+v", c)
	}
	if c := tw.Constant("Z"); c.Kind != ConstInt || c.Int != 0 {
		t.Errorf("Z = %+v", c)
	}
}

func TestNonDecimalIntegersRejected(t *testing.T) {
	for _, lit := range []string{"0777", "0o17", "0x1F", "1_000", "+5", "1e3", "1.0", ".5", "0b101"} {
		t.Run(lit, func(t *testing.T) {
			src := strings.Replace(minimal, "  N: 2", "  N: "+lit, 1)
			wantErr(t, src, FormatYAML, "constant must be an integer or boolean literal")
			src = strings.Replace(minimal, "count: N", "count: "+lit, 1)
			wantErr(t, src, FormatYAML, "actors[0].count")
			src = strings.Replace(minimal, "version: 1", "version: "+lit, 1)
			wantErr(t, src, FormatYAML, "expected an integer")
		})
	}
	// Explicit !!int still requires plain decimal.
	wantErr(t, strings.Replace(minimal, "version: 1", "version: !!int 0x1", 1), FormatYAML, "integers are plain decimal")
	// Plain decimal works, including through an explicit tag.
	mustParse(t, strings.Replace(minimal, "version: 1", "version: !!int 1", 1))
	mustParse(t, strings.Replace(minimal, "version: 1", `version: !!int "1"`, 1))
}

func TestIntOverflowRejected(t *testing.T) {
	wantErr(t, strings.Replace(minimal, "  N: 2", "  N: 9223372036854775808", 1), FormatYAML, "out of range")
}

func TestTagsRestricted(t *testing.T) {
	bad := []string{
		"description: !!binary aGVsbG8=",
		"description: !custom hello",
		"description: !!float 1.5",
		"description: !!timestamp 2001-12-14",
		"observe: !!set {a: null}",
		"observe: !weird [a]",
		"description: !!bool yes",
		"description: !!null x",
	}
	for _, line := range bad {
		t.Run(line, func(t *testing.T) {
			list := parseErr(t, minimal+line+"\n", FormatYAML)
			if !strings.Contains(list.Error(), "tag") && !strings.Contains(list.Error(), "must be") {
				t.Errorf("error %q does not mention the tag", list.Error())
			}
		})
	}
	// Allowed explicit tags.
	tw := mustParse(t, minimal+"description: !!str 5\nobserve: !!seq [x]\nterminal: !!bool false\n")
	if tw.Description != "5" || tw.Observe[0].Text != "x" || tw.Terminal.Text != "false" {
		t.Errorf("description %q observe %v terminal %v", tw.Description, tw.Observe, tw.Terminal)
	}
	mustParse(t, strings.Replace(minimal, "invariants:", "invariants: !!seq", 1))
	mustParse(t, strings.Replace(minimal, "constants:", "constants: !!map", 1))
}

func TestDuplicateKeysRejected(t *testing.T) {
	wantErr(t, minimal+"name: other\n", FormatYAML, `duplicate key "name"`)
	wantErr(t, strings.Replace(minimal, "  N: 2", "  N: 2\n  N: 3", 1), FormatYAML, `duplicate key "N"`)
	wantErr(t, strings.Replace(minimal, "    guard: x < 2", "    guard: x < 2\n    guard: x < 1", 1), FormatYAML, `duplicate key "guard"`)
	// Quoting does not make a key distinct.
	wantErr(t, minimal+`"name": other`+"\n", FormatYAML, `duplicate key "name"`)
	wantErr(t, `{"version": 1, "name": "a", "name": "b"}`, FormatJSON, `duplicate key "name"`)
}

func TestAnchorsAndAliasesRejected(t *testing.T) {
	wantErr(t, strings.Replace(minimal, `refs: ["SPEC.md:1"]`, `refs: &r ["SPEC.md:1"]`, 1), FormatYAML, "anchors are not allowed")
	src := strings.Replace(minimal, `refs: ["SPEC.md:1"]`, `refs: &r ["SPEC.md:1"]`, 1)
	src = strings.Replace(src, `refs: ["SPEC.md:2"]`, `refs: *r`, 1)
	wantErr(t, src, FormatYAML, "aliases are not allowed")
	// Merge keys need an alias or are unknown keys.
	wantErr(t, minimal+"faults:\n  <<: {}\n", FormatYAML, `unknown key "<<"`)
}

func TestNullAndEmpty(t *testing.T) {
	// Empty plain value is null, which is not a string.
	wantErr(t, strings.Replace(minimal, "name: mini", "name:", 1), FormatYAML, "expected a string, found null")
	// "~" is not null under the JSON schema: it is a string, and fails the name pattern.
	wantErr(t, strings.Replace(minimal, "name: mini", "name: ~", 1), FormatYAML, `name "~" must match`)
	// Quoted words are always strings.
	wantErr(t, strings.Replace(minimal, "version: 1", `version: "1"`, 1), FormatYAML, `expected an integer, found string "1"`)
}

func TestExpressionScalarsMayBeBoolOrInt(t *testing.T) {
	tw := mustParse(t, strings.Replace(minimal, "guard: x < 2", "guard: true", 1)+"terminal: false\n")
	if tw.Actions[0].Guard.Text != "true" || tw.Terminal.Text != "false" {
		t.Errorf("guard %+v terminal %+v", tw.Actions[0].Guard, tw.Terminal)
	}
}

func TestGenericMatchesDocument(t *testing.T) {
	g, err := Generic([]byte(minimal), FormatYAML)
	if err != nil {
		t.Fatal(err)
	}
	m := g.(map[string]any)
	if m["name"] != "mini" || m["version"].(interface{ String() string }).String() != "1" {
		t.Errorf("generic = %v", m)
	}
	if _, err := Generic([]byte("a: &x 1\nb: *x\n"), FormatYAML); err == nil {
		t.Error("Generic accepted an alias")
	}
}

func TestJSONEscapesAndWhitespace(t *testing.T) {
	src := "{\n\t\"version\":1,\n\t\"name\":\"mini\",\"description\":\"a\\/b \\\\/ \\u00e9\\ttab \\\"q\\\"\"}"
	tw, err := Parse([]byte(src), FormatJSON)
	if err != nil {
		t.Fatal(err)
	}
	if want := "a/b \\/ é\ttab \"q\""; tw.Description != want {
		t.Errorf("description = %q, want %q", tw.Description, want)
	}
	// JSON numbers that are not plain integers are not integers.
	for _, num := range []string{"1.0", "1e0", "1.5", "-0.5", "1E3"} {
		wantErr(t, `{"version": 1, "name": "mini", "description": `+num+`}`, FormatJSON, "number "+num+" is not allowed")
	}
	wantErr(t, `{"version": 1, "name": "mini", "description": 10000000000000000000000}`, FormatJSON, "out of range")
	// Strings are never numbers, and numbers never strings.
	wantErr(t, `{"version": "1", "name": "mini"}`, FormatJSON, `expected an integer, found string "1"`)
	wantErr(t, `{"version": 1, "name": "mini", "description": 5}`, FormatJSON, "expected a string, found integer 5")
	wantErr(t, `{"version": 1, "name": "mini"} {}`, FormatJSON, "invalid JSON")
}

func TestJSONSurrogates(t *testing.T) {
	tw, err := Parse([]byte(`{"version": 1, "name": "mini", "description": "\ud83d\ude00 \ud83d x \ude00 \ud83d\u0041"}`), FormatJSON)
	if err != nil {
		t.Fatal(err)
	}
	// Same decoding as encoding/json: pairs combine, lone surrogates become U+FFFD.
	if want := "\U0001F600 \uFFFD x \uFFFD \uFFFDA"; tw.Description != want {
		t.Errorf("description = %q, want %q", tw.Description, want)
	}
}

func TestJSONPositionsAfterEscapes(t *testing.T) {
	src := "{\"version\": 1, \"name\": \"mini\", \"description\": \"a\\/b\",\n" +
		" \"terminal\": \"x \\u003e 1 \\n&& y\", \"bogus\": 1}"
	list := parseErr(t, src, FormatJSON)
	// bogus is on line 2 at column 35 (runes, 1-based), unaffected by the \/ escape.
	if e := list[0]; e.Pos != (Pos{Line: 2, Col: 35}) {
		t.Errorf("unknown-key position = %+v", e.Pos)
	}
	tw, err := Parse([]byte(strings.Replace(src, `, "bogus": 1`, "", 1)), FormatJSON)
	if err != nil {
		t.Fatal(err)
	}
	term := tw.Terminal
	if term.Text != "x > 1 \n&& y" {
		t.Fatalf("terminal = %q", term.Text)
	}
	// Columns: the string's quote is at col 14 on line 2, its content at 15;
	// the \u003e escape spans cols 17-22.
	for _, c := range []struct{ line, col, want int }{{1, 1, 15}, {1, 3, 17}, {1, 5, 24}, {2, 1, 28}, {2, 4, 31}} {
		if got := term.PosAt(c.line, c.col); got != (Pos{Line: 2, Col: c.want}) {
			t.Errorf("PosAt(%d,%d) = %+v, want col %d", c.line, c.col, got, c.want)
		}
	}
}

func TestJSONNestingBounded(t *testing.T) {
	deep := `{"version": 1, "name": "mini", "assumptions": ` + strings.Repeat("[", 200) + strings.Repeat("]", 200) + "}"
	wantErr(t, deep, FormatJSON, "nested deeper than")
}

func TestTaggedScalarPositions(t *testing.T) {
	tw := mustParse(t, strings.Replace(minimal, "guard: x < 2", `guard: !!str "x < 2"`, 1)+"terminal: !!str x\n")
	if g := tw.Actions[0].Guard.Pos; g.Col != 19 {
		t.Errorf("tagged quoted guard col = %d, want 19", g.Col)
	}
	if p := tw.Terminal.Pos; p.Col != 17 {
		t.Errorf("tagged plain terminal col = %d, want 17", p.Col)
	}
}

func TestYAMLNestingBounded(t *testing.T) {
	deep := "name: x\nconstants:\n  a: " + strings.Repeat("[", 5000) + strings.Repeat("]", 5000) + "\n"
	if _, err := Parse([]byte(deep), FormatYAML); err == nil || !strings.Contains(err.Error(), "nested deeper") {
		t.Fatalf("err = %v", err)
	}
}
