package ir

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// This file implements the node-level scalar resolver of PLAN.md D2: the
// YAML library only builds a node tree; Faultline resolves every scalar
// itself under the YAML 1.2 JSON schema and rejects anything outside the
// subset allowed by SPEC.md §6.1.

type scalarKind int

const (
	sNull scalarKind = iota
	sStr
	sInt
	sBool
)

func (k scalarKind) String() string {
	switch k {
	case sStr:
		return "string"
	case sInt:
		return "integer"
	case sBool:
		return "boolean"
	}
	return "null"
}

type scalar struct {
	kind scalarKind
	s    string // sStr: the string; otherwise the canonical text
	i    int64
	b    bool
}

var intRE = regexp.MustCompile(`^-?(0|[1-9][0-9]*)$`)

// doc is a parsed source document plus the scalar resolutions and the
// errors collected so far.
type doc struct {
	lines   []string
	errs    ErrorList
	scalars map[*yaml.Node]scalar
	// posMaps maps decoded string scalars (JSON input) to the source
	// position of each decoded byte, plus one entry for the end.
	posMaps map[*yaml.Node][]Pos
	depth   int  // current walk depth
	tooDeep bool // nesting error already reported
}

func (d *doc) errorf(n *yaml.Node, path, rule, format string, args ...any) {
	var pos Pos
	if n != nil {
		pos = Pos{Line: n.Line, Col: n.Column}
	}
	d.errorAt(pos, path, rule, format, args...)
}

func (d *doc) errorAt(pos Pos, path, rule, format string, args ...any) {
	d.errs = append(d.errs, &Error{Path: path, Pos: pos, Rule: rule, Msg: fmt.Sprintf(format, args...)})
}

var yamlLineRE = regexp.MustCompile(`line (\d+)`)

// parseDocument parses data into a node tree and resolves it. It returns nil
// if the document could not be parsed or violates the allowed subset.
func parseDocument(data []byte, format Format) (*yaml.Node, *doc) {
	d := &doc{lines: strings.Split(string(data), "\n"), scalars: map[*yaml.Node]scalar{}, posMaps: map[*yaml.Node][]Pos{}}
	if format == FormatJSON && !json.Valid(data) {
		var anyv any
		err := json.Unmarshal(data, &anyv)
		var se *json.SyntaxError
		if errors.As(err, &se) {
			// Offset is just past the offending byte.
			d.errorAt(offsetPos(data, max(int(se.Offset)-1, 0)), "", RuleSyntax, "invalid JSON: %v", err)
		} else {
			d.errorAt(Pos{}, "", RuleSyntax, "invalid JSON: %v", err)
		}
		return nil, d
	}
	if format == FormatJSON {
		top := d.parseJSON(data)
		if len(d.errs) > 0 {
			return nil, d
		}
		d.walk(top, "")
		if len(d.errs) > 0 {
			return nil, d
		}
		return top, d
	}
	dec := yaml.NewDecoder(bytes.NewReader(data))
	var root yaml.Node
	if err := dec.Decode(&root); err != nil {
		if errors.Is(err, io.EOF) {
			d.errorAt(Pos{}, "", RuleSyntax, "empty document")
			return nil, d
		}
		d.errorAt(yamlErrPos(err), "", RuleSyntax, "invalid %s: %v", format, err)
		return nil, d
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err != nil {
			d.errorAt(yamlErrPos(err), "", RuleSyntax, "invalid %s: %v", format, err)
		} else {
			d.errorf(&extra, "", RuleSyntax, "multiple documents are not allowed")
		}
		return nil, d
	}
	if root.Kind == yaml.DocumentNode {
		if len(root.Content) == 0 {
			d.errorAt(Pos{}, "", RuleSyntax, "empty document")
			return nil, d
		}
		if root.Anchor != "" || root.Style&yaml.TaggedStyle != 0 {
			d.errorf(&root, "", RuleSyntax, "document tags and anchors are not allowed")
		}
	}
	top := &root
	if root.Kind == yaml.DocumentNode {
		top = root.Content[0]
	}
	d.walk(top, "")
	if len(d.errs) > 0 {
		return nil, d
	}
	return top, d
}

func yamlErrPos(err error) Pos {
	if m := yamlLineRE.FindStringSubmatch(err.Error()); m != nil {
		if n, e := strconv.Atoi(m[1]); e == nil {
			return Pos{Line: n, Col: 1}
		}
	}
	return Pos{}
}

func offsetPos(data []byte, off int) Pos {
	if off > len(data) {
		off = len(data)
	}
	line := 1 + bytes.Count(data[:off], []byte("\n"))
	col := off - bytes.LastIndexByte(data[:off], '\n')
	return Pos{Line: line, Col: col}
}

func joinPath(base, key string) string {
	if base == "" {
		return key
	}
	return base + "." + key
}

func indexPath(base string, i int) string { return fmt.Sprintf("%s[%d]", base, i) }

// explicitTag returns the node's explicit tag in short form, or "".
func explicitTag(n *yaml.Node) string {
	if n.Style&yaml.TaggedStyle == 0 {
		return ""
	}
	tag := n.Tag
	if strings.HasPrefix(tag, "tag:yaml.org,2002:") {
		tag = "!!" + strings.TrimPrefix(tag, "tag:yaml.org,2002:")
	}
	if tag == "" {
		tag = "!"
	}
	return tag
}

// walk enforces the allowed subset on the whole tree and resolves scalars.
func (d *doc) walk(n *yaml.Node, path string) {
	d.depth++
	defer func() { d.depth-- }()
	if d.depth > MaxNesting {
		if !d.tooDeep {
			d.tooDeep = true
			d.errorf(n, path, RuleSyntax, "document nested deeper than %d levels", MaxNesting)
		}
		return
	}
	if n.Kind == yaml.AliasNode {
		d.errorf(n, path, RuleSyntax, "aliases are not allowed")
		return
	}
	if n.Anchor != "" {
		d.errorf(n, path, RuleSyntax, "anchors are not allowed (&%s)", n.Anchor)
	}
	tag := explicitTag(n)
	switch n.Kind {
	case yaml.ScalarNode:
		if s, ok := d.resolveScalar(n, tag, path); ok {
			d.scalars[n] = s
		}
	case yaml.MappingNode:
		if tag != "" && tag != "!!map" {
			d.errorf(n, path, RuleSyntax, "tag %s is not allowed; only !!str, !!int, !!bool, !!null, !!map, !!seq", tag)
		}
		seen := map[string]*yaml.Node{}
		for i := 0; i+1 < len(n.Content); i += 2 {
			k, v := n.Content[i], n.Content[i+1]
			d.walk(k, path)
			key := k.Value
			if s, ok := d.scalars[k]; ok {
				if s.kind != sStr {
					d.errorf(k, path, RuleSyntax, "mapping key %q must be a string, not %s", k.Value, s.kind)
				}
				key = s.s
			} else if k.Kind != yaml.ScalarNode && k.Kind != yaml.AliasNode {
				d.errorf(k, path, RuleSyntax, "mapping keys must be strings")
			}
			if prev, dup := seen[key]; dup {
				d.errorf(k, joinPath(path, key), RuleSyntax, "duplicate key %q (first at line %d)", key, prev.Line)
			} else {
				seen[key] = k
			}
			d.walk(v, joinPath(path, key))
		}
	case yaml.SequenceNode:
		if tag != "" && tag != "!!seq" {
			d.errorf(n, path, RuleSyntax, "tag %s is not allowed; only !!str, !!int, !!bool, !!null, !!map, !!seq", tag)
		}
		for i, c := range n.Content {
			d.walk(c, indexPath(path, i))
		}
	default:
		d.errorf(n, path, RuleSyntax, "unsupported YAML node")
	}
}

// resolveScalar applies the YAML 1.2 JSON-schema resolution of PLAN.md D2.
func (d *doc) resolveScalar(n *yaml.Node, tag, path string) (scalar, bool) {
	v := n.Value
	switch tag {
	case "":
	case "!!str":
		return scalar{kind: sStr, s: v}, true
	case "!!int":
		return d.resolveInt(n, path)
	case "!!bool":
		if v == "true" || v == "false" {
			return scalar{kind: sBool, b: v == "true", s: v}, true
		}
		d.errorf(n, path, RuleSyntax, "!!bool value must be true or false, found %q", v)
		return scalar{}, false
	case "!!null":
		if v == "null" || v == "" {
			return scalar{kind: sNull, s: "null"}, true
		}
		d.errorf(n, path, RuleSyntax, "!!null value must be null, found %q", v)
		return scalar{}, false
	default:
		d.errorf(n, path, RuleSyntax, "tag %s is not allowed; only !!str, !!int, !!bool, !!null, !!map, !!seq", tag)
		return scalar{}, false
	}
	if n.Style&(yaml.SingleQuotedStyle|yaml.DoubleQuotedStyle|yaml.LiteralStyle|yaml.FoldedStyle) != 0 {
		return scalar{kind: sStr, s: v}, true
	}
	switch {
	case intRE.MatchString(v):
		return d.resolveInt(n, path)
	case v == "true" || v == "false":
		return scalar{kind: sBool, b: v == "true", s: v}, true
	case v == "null" || v == "":
		return scalar{kind: sNull, s: "null"}, true
	}
	return scalar{kind: sStr, s: v}, true
}

func (d *doc) resolveInt(n *yaml.Node, path string) (scalar, bool) {
	if !intRE.MatchString(n.Value) {
		d.errorf(n, path, RuleSyntax, "invalid integer %q: integers are plain decimal", n.Value)
		return scalar{}, false
	}
	i, err := strconv.ParseInt(n.Value, 10, 64)
	if err != nil {
		d.errorf(n, path, RuleSyntax, "integer %s out of range", n.Value)
		return scalar{}, false
	}
	return scalar{kind: sInt, i: i, s: strconv.FormatInt(i, 10)}, true
}

// contentPos returns the file position of the first character of a scalar's
// content and whether the scalar is a block scalar.
func (d *doc) contentPos(n *yaml.Node) (Pos, bool) {
	if pm, ok := d.posMaps[n]; ok {
		return pm[0], false
	}
	col := n.Column
	if n.Style&yaml.TaggedStyle != 0 && n.Line >= 1 && n.Line <= len(d.lines) {
		// The node starts at its tag; skip "!tag" and following blanks.
		line := d.lines[n.Line-1]
		i := runeIndexToByte(line, n.Column-1)
		for i < len(line) && line[i] != ' ' && line[i] != '\t' {
			i++
		}
		for i < len(line) && (line[i] == ' ' || line[i] == '\t') {
			i++
		}
		col = utf8.RuneCountInString(line[:i]) + 1
	}
	switch {
	case n.Style&(yaml.LiteralStyle|yaml.FoldedStyle) != 0:
		// Content starts on the line after the indicator, at the block's
		// indentation (taken from the first non-blank content line).
		indent := 0
		for i := n.Line; i < len(d.lines); i++ { // d.lines[n.Line] is the next line
			l := strings.TrimRight(d.lines[i], "\r")
			if strings.TrimSpace(l) == "" {
				continue
			}
			indent = len(l) - len(strings.TrimLeft(l, " "))
			break
		}
		return Pos{Line: n.Line + 1, Col: indent + 1}, true
	case n.Style&(yaml.SingleQuotedStyle|yaml.DoubleQuotedStyle) != 0:
		return Pos{Line: n.Line, Col: col + 1}, false
	}
	return Pos{Line: n.Line, Col: col}, false
}

// runeIndexToByte returns the byte offset of the rune with index r in s.
func runeIndexToByte(s string, r int) int {
	for i := range s {
		if r == 0 {
			return i
		}
		r--
	}
	return len(s)
}

// toGeneric converts a resolved tree into encoding/json-style values
// (map[string]any, []any, string, json.Number, bool, nil).
func (d *doc) toGeneric(n *yaml.Node) any {
	switch n.Kind {
	case yaml.MappingNode:
		m := make(map[string]any, len(n.Content)/2)
		for i := 0; i+1 < len(n.Content); i += 2 {
			m[d.scalars[n.Content[i]].s] = d.toGeneric(n.Content[i+1])
		}
		return m
	case yaml.SequenceNode:
		l := make([]any, 0, len(n.Content))
		for _, c := range n.Content {
			l = append(l, d.toGeneric(c))
		}
		return l
	}
	s := d.scalars[n]
	switch s.kind {
	case sInt:
		return json.Number(s.s)
	case sBool:
		return s.b
	case sStr:
		return s.s
	}
	return nil
}

// Generic parses data under the same rules as Parse and returns the document
// as encoding/json-style values (integers as json.Number), without decoding
// it into a Twin. It is used to validate raw documents against the IR JSON
// Schema.
func Generic(data []byte, format Format) (any, error) {
	top, d := parseDocument(data, format)
	if top == nil {
		d.errs.sort()
		return nil, d.errs
	}
	return d.toGeneric(top), nil
}
