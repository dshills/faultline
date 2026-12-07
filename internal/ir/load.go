package ir

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/dshills/faultline/internal/exitcode"
)

// Format is the serialization of an IR document.
type Format int

// Formats.
const (
	FormatYAML Format = iota
	FormatJSON
)

func (f Format) String() string {
	if f == FormatJSON {
		return "JSON"
	}
	return "YAML"
}

// FormatForPath picks the format from a file extension: ".json" is JSON,
// anything else YAML.
func FormatForPath(path string) Format {
	if strings.EqualFold(filepath.Ext(path), ".json") {
		return FormatJSON
	}
	return FormatYAML
}

// Load reads and parses the IR file at path. A file that cannot be read is
// a usage error (exitcode.Usage); an invalid IR is a model error
// (exitcode.Model) wrapping an ErrorList whose entries carry the file name.
func Load(path string) (*Twin, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, exitcode.Wrap(exitcode.Usage, fmt.Errorf("read twin %s: %w", path, err))
	}
	t, err := Parse(data, FormatForPath(path))
	if err != nil {
		if list, ok := asErrorList(err); ok {
			for _, e := range list {
				e.File = path
			}
		}
		return nil, err
	}
	return t, nil
}

func asErrorList(err error) (ErrorList, bool) {
	if ce, ok := err.(*exitcode.Error); ok { //nolint:errorlint // own wrapper
		if l, ok := ce.Err.(ErrorList); ok { //nolint:errorlint // own wrapper
			return l, true
		}
	}
	return nil, false
}

// Parse parses an IR document. On failure it returns an exitcode.Model error
// wrapping an ErrorList with every problem found, sorted by position.
func Parse(data []byte, format Format) (*Twin, error) {
	top, d := parseDocument(data, format)
	if top == nil {
		d.errs.sort()
		return nil, exitcode.Wrap(exitcode.Model, d.errs)
	}
	dec := &decoder{doc: d}
	t := dec.twin(top)
	if len(d.errs) > 0 {
		d.errs.sort()
		return nil, exitcode.Wrap(exitcode.Model, d.errs)
	}
	return t, nil
}

type typeSite struct {
	expr *TypeExpr
	text Expr
	path string
}

type decoder struct {
	*doc
	sites  []typeSite
	counts []countSite
}

type countSite struct {
	actor int // index into Twin.Actors
	node  *yaml.Node
	path  string
}

var sha256RE = regexp.MustCompile(`^[0-9a-f]{64}$`)

// fields checks that n is a mapping with only the given keys and returns its
// entries by key.
func (d *decoder) fields(n *yaml.Node, path string, keys ...string) map[string]*yaml.Node {
	if n.Kind != yaml.MappingNode {
		d.errorf(n, path, RuleSyntax, "expected a mapping, found %s", d.describe(n))
		return nil
	}
	out := make(map[string]*yaml.Node, len(n.Content)/2)
	for i := 0; i+1 < len(n.Content); i += 2 {
		k := d.scalars[n.Content[i]].s
		known := false
		for _, want := range keys {
			if k == want {
				known = true
				break
			}
		}
		if !known {
			d.errorf(n.Content[i], joinPath(path, k), RuleSyntax, "unknown key %q", k)
			continue
		}
		out[k] = n.Content[i+1]
	}
	return out
}

func (d *decoder) describe(n *yaml.Node) string {
	switch n.Kind {
	case yaml.MappingNode:
		return "a mapping"
	case yaml.SequenceNode:
		return "a list"
	}
	s := d.scalars[n]
	if s.kind == sStr {
		return fmt.Sprintf("string %q", s.s)
	}
	return fmt.Sprintf("%s %s", s.kind, s.s)
}

func (d *decoder) required(m map[string]*yaml.Node, parent *yaml.Node, path, key string) *yaml.Node {
	n, ok := m[key]
	if !ok && m != nil {
		d.errorf(parent, path, RuleSyntax, "missing required key %q", key)
	}
	return n
}

func (d *decoder) str(n *yaml.Node, path string) string {
	if n == nil {
		return ""
	}
	s, ok := d.scalars[n]
	if n.Kind != yaml.ScalarNode || !ok || s.kind != sStr {
		d.errorf(n, path, RuleSyntax, "expected a string, found %s", d.describe(n))
		return ""
	}
	return s.s
}

func (d *decoder) name(n *yaml.Node, path string, re *regexp.Regexp, pattern string) string {
	s := d.str(n, path)
	if n != nil && s != "" && !re.MatchString(s) {
		d.errorf(n, path, RuleName, "name %q must match %s", s, pattern)
	}
	if n != nil && s == "" && d.scalars[n].kind == sStr {
		d.errorf(n, path, RuleName, "name must not be empty")
	}
	return s
}

func (d *decoder) ident(n *yaml.Node, path string) string {
	return d.name(n, path, identRE, "[A-Za-z_][A-Za-z0-9_]*")
}

func (d *decoder) integer(n *yaml.Node, path string) (int64, bool) {
	if n == nil {
		return 0, false
	}
	s, ok := d.scalars[n]
	if n.Kind != yaml.ScalarNode || !ok || s.kind != sInt {
		msg := fmt.Sprintf("expected an integer, found %s", d.describe(n))
		if ok && s.kind == sStr && looksNumeric(s.s) {
			msg += " (integers must be plain decimal)"
		}
		d.errorf(n, path, RuleSyntax, "%s", msg)
		return 0, false
	}
	return s.i, true
}

func looksNumeric(s string) bool {
	s = strings.TrimPrefix(strings.TrimPrefix(s, "-"), "+")
	return s != "" && isDigit(s[0])
}

func (d *decoder) boolean(n *yaml.Node, path string, def bool) bool {
	if n == nil {
		return def
	}
	s, ok := d.scalars[n]
	if n.Kind != yaml.ScalarNode || !ok || s.kind != sBool {
		d.errorf(n, path, RuleSyntax, "expected true or false, found %s", d.describe(n))
		return def
	}
	return s.b
}

func (d *decoder) list(n *yaml.Node, path string) []*yaml.Node {
	if n == nil {
		return nil
	}
	if n.Kind != yaml.SequenceNode {
		d.errorf(n, path, RuleSyntax, "expected a list, found %s", d.describe(n))
		return nil
	}
	return n.Content
}

// strList decodes a list of strings. It returns nil when n is nil and a
// non-nil (possibly empty) slice otherwise.
func (d *decoder) strList(n *yaml.Node, path string) []string {
	if n == nil {
		return nil
	}
	items := d.list(n, path)
	out := make([]string, 0, len(items))
	for i, c := range items {
		out = append(out, d.str(c, indexPath(path, i)))
	}
	return out
}

// text decodes a scalar string with its position. Integer and boolean
// scalars are accepted and rendered canonically (an expression such as
// `true` or `0` is not a string under the JSON schema).
func (d *decoder) text(n *yaml.Node, path, what string) (Expr, bool) {
	if n == nil {
		return Expr{}, false
	}
	s, ok := d.scalars[n]
	if n.Kind != yaml.ScalarNode || !ok || s.kind == sNull {
		d.errorf(n, path, RuleSyntax, "expected %s, found %s", what, d.describe(n))
		return Expr{}, false
	}
	pos, block := d.contentPos(n)
	e := Expr{Text: strings.TrimRight(s.s, " \t\r\n"), Pos: pos, block: block}
	if pm, ok := d.posMaps[n]; ok {
		e.posMap = pm[:len(e.Text)+1]
	}
	return e, true
}

func (d *decoder) expr(n *yaml.Node, path string) *Expr {
	e, ok := d.text(n, path, "an expression")
	if !ok {
		return nil
	}
	return &e
}

// initLiteral decodes `init`: a scalar literal or the empty mapping `{}`.
func (d *decoder) initLiteral(n *yaml.Node, path string) *Expr {
	if n == nil {
		return nil
	}
	if n.Kind == yaml.MappingNode {
		if len(n.Content) != 0 {
			d.errorf(n, path, RuleSyntax, "init must be a literal; only the empty collection {} may be written as a mapping")
			return nil
		}
		return &Expr{Text: "{}", Pos: Pos{Line: n.Line, Col: n.Column}}
	}
	if n.Kind != yaml.ScalarNode {
		d.errorf(n, path, RuleSyntax, "init must be a literal, found %s", d.describe(n))
		return nil
	}
	e, ok := d.text(n, path, "a literal (omit init for the zero value)")
	if !ok {
		return nil
	}
	return &e
}

func (d *decoder) refs(n *yaml.Node, path string) []Ref {
	items := d.list(n, path)
	var out []Ref
	for i, c := range items {
		p := indexPath(path, i)
		s := d.str(c, p)
		if s == "" && d.scalars[c].kind != sStr {
			continue
		}
		r, err := ParseRef(s)
		pos, _ := d.contentPos(c)
		if err != nil {
			d.errorAt(pos, p, RuleRef, "%v", err)
			continue
		}
		r.Pos = pos
		out = append(out, r)
	}
	return out
}

// typeExpr parses a type-expression scalar and schedules its resolution.
func (d *decoder) typeExpr(n *yaml.Node, path string) *TypeExpr {
	e, ok := d.text(n, path, "a type")
	if !ok {
		return nil
	}
	te, err := ParseTypeExpr(e.Text)
	if err != nil {
		se := err.(*SyntaxError) //nolint:errorlint // ParseTypeExpr returns only *SyntaxError
		d.errorAt(textPos(e, se.Offset), path, RuleType, "invalid type %q: %s", e.Text, se.Msg)
		return nil
	}
	d.sites = append(d.sites, typeSite{expr: te, text: e, path: path})
	return te
}

// textPos maps a byte offset in e.Text to a file position.
func textPos(e Expr, off int) Pos {
	if off > len(e.Text) {
		off = len(e.Text)
	}
	before := e.Text[:off]
	line := 1 + strings.Count(before, "\n")
	col := off - strings.LastIndexByte(before, '\n')
	return e.PosAt(line, col)
}

func posOf(n *yaml.Node) Pos {
	if n == nil {
		return Pos{}
	}
	return Pos{Line: n.Line, Col: n.Column}
}

var topKeys = []string{
	"version", "name", "description", "sources", "types", "constants", "globals", "actors",
	"channels", "actions", "invariants", "terminal", "faults", "observe", "assumptions",
}

func (d *decoder) twin(top *yaml.Node) *Twin {
	t := &Twin{}
	m := d.fields(top, "", topKeys...)
	if m == nil {
		return t
	}
	if v, ok := d.integer(d.required(m, top, "", "version"), "version"); ok {
		t.Version = int(v)
		if v != Version {
			d.errorf(m["version"], "version", RuleSyntax, "unsupported IR version %d; must be %d", v, Version)
		}
	}
	if n := d.required(m, top, "", "name"); n != nil {
		t.Name = d.name(n, "name", twinNameRE, "[a-z][a-z0-9_]*")
		if len(t.Name) > MaxNameLen {
			d.errorf(n, "name", RuleName, "name %q is longer than %d characters", t.Name, MaxNameLen)
		}
	}
	if n := m["description"]; n != nil {
		t.Description = d.str(n, "description")
	}
	if n := m["sources"]; n != nil {
		t.Sources = d.sources(n)
	}
	if n := m["constants"]; n != nil {
		t.Constants = d.constants(n)
	}
	if n := m["types"]; n != nil {
		t.Types = d.typeDecls(n)
	}
	for i, n := range d.list(m["globals"], "globals") {
		t.Globals = append(t.Globals, d.variable(n, indexPath("globals", i)))
	}
	for i, n := range d.list(m["actors"], "actors") {
		t.Actors = append(t.Actors, d.actor(n, indexPath("actors", i), i))
	}
	for i, n := range d.list(m["channels"], "channels") {
		t.Channels = append(t.Channels, d.channel(n, indexPath("channels", i)))
	}
	for i, n := range d.list(m["actions"], "actions") {
		t.Actions = append(t.Actions, d.action(n, indexPath("actions", i)))
	}
	for i, n := range d.list(m["invariants"], "invariants") {
		t.Invariants = append(t.Invariants, d.invariant(n, indexPath("invariants", i)))
	}
	if n := m["terminal"]; n != nil {
		t.Terminal = d.expr(n, "terminal")
	}
	t.Faults = d.faults(m["faults"])
	for i, n := range d.list(m["observe"], "observe") {
		p := indexPath("observe", i)
		if e, ok := d.text(n, p, "a variable name"); ok {
			if d.scalars[n].kind != sStr {
				d.errorf(n, p, RuleSyntax, "expected a variable name, found %s", d.describe(n))
				continue
			}
			t.Observe = append(t.Observe, Observe{Text: e.Text, Pos: e.Pos})
		}
	}
	for i, n := range d.list(m["assumptions"], "assumptions") {
		t.Assumptions = append(t.Assumptions, d.assumption(n, indexPath("assumptions", i)))
	}
	d.resolveTypes(t)
	return t
}

func (d *decoder) sources(n *yaml.Node) Sources {
	var s Sources
	m := d.fields(n, "sources", "spec", "plan")
	one := func(key string) *Source {
		sn := m[key]
		if sn == nil {
			return nil
		}
		p := joinPath("sources", key)
		sm := d.fields(sn, p, "path", "sha256")
		if sm == nil {
			return nil
		}
		src := &Source{Pos: posOf(sn)}
		src.Path = d.str(d.required(sm, sn, p, "path"), joinPath(p, "path"))
		if h := sm["sha256"]; h != nil {
			src.SHA256 = d.str(h, joinPath(p, "sha256"))
			if d.scalars[h].kind == sStr && !sha256RE.MatchString(src.SHA256) {
				d.errorf(h, joinPath(p, "sha256"), RuleSyntax, "sha256 must be 64 lowercase hex digits")
			}
		}
		return src
	}
	if m != nil {
		s.Spec = one("spec")
		s.Plan = one("plan")
	}
	return s
}

func (d *decoder) constants(n *yaml.Node) []Constant {
	if n.Kind != yaml.MappingNode {
		d.errorf(n, "constants", RuleSyntax, "expected a mapping, found %s", d.describe(n))
		return nil
	}
	var out []Constant
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		name := d.scalars[k].s
		p := joinPath("constants", name)
		if !identRE.MatchString(name) {
			d.errorf(k, p, RuleName, "constant name %q must match [A-Za-z_][A-Za-z0-9_]*", name)
		}
		c := Constant{Name: name, Pos: posOf(k)}
		s, ok := d.scalars[v]
		switch {
		case v.Kind == yaml.ScalarNode && ok && s.kind == sInt:
			c.Kind, c.Int = ConstInt, s.i
		case v.Kind == yaml.ScalarNode && ok && s.kind == sBool:
			c.Kind, c.Bool = ConstBool, s.b
		default:
			d.errorf(v, p, RuleSyntax, "constant must be an integer or boolean literal, found %s", d.describe(v))
			continue
		}
		out = append(out, c)
	}
	return out
}

func (d *decoder) typeDecls(n *yaml.Node) []TypeDecl {
	if n.Kind != yaml.MappingNode {
		d.errorf(n, "types", RuleSyntax, "expected a mapping, found %s", d.describe(n))
		return nil
	}
	out := make([]TypeDecl, 0, len(n.Content)/2)
	for i := 0; i+1 < len(n.Content); i += 2 {
		k := n.Content[i]
		name := d.scalars[k].s
		p := joinPath("types", name)
		if !identRE.MatchString(name) {
			d.errorf(k, p, RuleName, "type name %q must match [A-Za-z_][A-Za-z0-9_]*", name)
		} else if _, kw := typeKeywords[name]; kw {
			d.errorf(k, p, RuleName, "type name %q is a reserved type keyword", name)
		}
		out = append(out, TypeDecl{Name: name, Pos: posOf(k)})
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		td := &out[i/2]
		td.TypeExpr = d.typeExpr(n.Content[i+1], joinPath("types", td.Name))
	}
	return out
}

func (d *decoder) variable(n *yaml.Node, path string) Variable {
	v := Variable{Pos: posOf(n)}
	m := d.fields(n, path, "name", "type", "durability", "init", "refs")
	if m == nil {
		return v
	}
	v.Name = d.ident(d.required(m, n, path, "name"), joinPath(path, "name"))
	if tn := d.required(m, n, path, "type"); tn != nil {
		v.TypeExpr = d.typeExpr(tn, joinPath(path, "type"))
	}
	if dn := d.required(m, n, path, "durability"); dn != nil {
		s := d.str(dn, joinPath(path, "durability"))
		switch Durability(s) {
		case Durable, Volatile:
			v.Durability = Durability(s)
		default:
			if d.scalars[dn].kind == sStr {
				d.errorf(dn, joinPath(path, "durability"), RuleSyntax, "durability must be durable or volatile, found %q", s)
			}
		}
	}
	v.Init = d.initLiteral(m["init"], joinPath(path, "init"))
	v.Refs = d.refs(m["refs"], joinPath(path, "refs"))
	return v
}

func (d *decoder) actor(n *yaml.Node, path string, idx int) Actor {
	a := Actor{Pos: posOf(n)}
	m := d.fields(n, path, "name", "count", "state", "on_restart", "refs")
	if m == nil {
		return a
	}
	a.Name = d.ident(d.required(m, n, path, "name"), joinPath(path, "name"))
	if cn := d.required(m, n, path, "count"); cn != nil {
		d.counts = append(d.counts, countSite{actor: idx, node: cn, path: joinPath(path, "count")})
	}
	for i, sn := range d.list(m["state"], joinPath(path, "state")) {
		a.State = append(a.State, d.variable(sn, indexPath(joinPath(path, "state"), i)))
	}
	if rn := m["on_restart"]; rn != nil {
		a.OnRestart = d.expr(rn, joinPath(path, "on_restart"))
	}
	a.Refs = d.refs(m["refs"], joinPath(path, "refs"))
	return a
}

func (d *decoder) channel(n *yaml.Node, path string) Channel {
	c := Channel{Pos: posOf(n)}
	m := d.fields(n, path, "name", "from", "to", "message", "capacity", "ordering", "refs")
	if m == nil {
		return c
	}
	c.Name = d.ident(d.required(m, n, path, "name"), joinPath(path, "name"))
	c.From = d.str(d.required(m, n, path, "from"), joinPath(path, "from"))
	c.To = d.str(d.required(m, n, path, "to"), joinPath(path, "to"))
	if mn := d.required(m, n, path, "message"); mn != nil {
		c.MessageExpr = d.typeExpr(mn, joinPath(path, "message"))
	}
	if cn := d.required(m, n, path, "capacity"); cn != nil {
		if v, ok := d.integer(cn, joinPath(path, "capacity")); ok {
			if v < MinCapacity || v > MaxCapacity {
				d.errorf(cn, joinPath(path, "capacity"), RuleType, "capacity %d outside %d..%d", v, MinCapacity, MaxCapacity)
			} else {
				c.Capacity = int(v)
			}
		}
	}
	if on := d.required(m, n, path, "ordering"); on != nil {
		s := d.str(on, joinPath(path, "ordering"))
		switch Ordering(s) {
		case FIFO, Unordered:
			c.Ordering = Ordering(s)
		default:
			if d.scalars[on].kind == sStr {
				d.errorf(on, joinPath(path, "ordering"), RuleSyntax, "ordering must be fifo or unordered, found %q", s)
			}
		}
	}
	c.Refs = d.refs(m["refs"], joinPath(path, "refs"))
	return c
}

func (d *decoder) action(n *yaml.Node, path string) Action {
	a := Action{Pos: posOf(n), Atomic: true}
	m := d.fields(n, path, "name", "actor", "params", "receive", "guard", "effect", "atomic", "returns", "refs")
	if m == nil {
		return a
	}
	a.Name = d.ident(d.required(m, n, path, "name"), joinPath(path, "name"))
	a.Actor = d.str(d.required(m, n, path, "actor"), joinPath(path, "actor"))
	pp := joinPath(path, "params")
	for i, pn := range d.list(m["params"], pp) {
		p := indexPath(pp, i)
		param := Param{Pos: posOf(pn)}
		if fm := d.fields(pn, p, "name", "type"); fm != nil {
			param.Name = d.ident(d.required(fm, pn, p, "name"), joinPath(p, "name"))
			if tn := d.required(fm, pn, p, "type"); tn != nil {
				param.TypeExpr = d.typeExpr(tn, joinPath(p, "type"))
			}
		}
		a.Params = append(a.Params, param)
	}
	if rn := m["receive"]; rn != nil {
		rp := joinPath(path, "receive")
		if rm := d.fields(rn, rp, "channel", "as"); rm != nil {
			a.Receive = &Receive{Pos: posOf(rn)}
			a.Receive.Channel = d.str(d.required(rm, rn, rp, "channel"), joinPath(rp, "channel"))
			a.Receive.As = d.ident(d.required(rm, rn, rp, "as"), joinPath(rp, "as"))
		}
	}
	if gn := m["guard"]; gn != nil {
		a.Guard = d.expr(gn, joinPath(path, "guard"))
	}
	if en := m["effect"]; en != nil {
		if e := d.expr(en, joinPath(path, "effect")); e != nil {
			a.Effect = *e
		}
	}
	a.Atomic = d.boolean(m["atomic"], joinPath(path, "atomic"), true)
	if rn := m["returns"]; rn != nil {
		a.ReturnsExpr = d.typeExpr(rn, joinPath(path, "returns"))
	}
	a.Refs = d.refs(m["refs"], joinPath(path, "refs"))
	return a
}

func (d *decoder) invariant(n *yaml.Node, path string) Invariant {
	inv := Invariant{Pos: posOf(n)}
	m := d.fields(n, path, "name", "expr", "refs")
	if m == nil {
		return inv
	}
	inv.Name = d.ident(d.required(m, n, path, "name"), joinPath(path, "name"))
	if e := d.expr(d.required(m, n, path, "expr"), joinPath(path, "expr")); e != nil {
		inv.Expr = *e
	}
	inv.Refs = d.refs(m["refs"], joinPath(path, "refs"))
	return inv
}

func (d *decoder) assumption(n *yaml.Node, path string) Assumption {
	a := Assumption{Pos: posOf(n)}
	m := d.fields(n, path, "text", "refs")
	if m == nil {
		return a
	}
	a.Text = d.str(d.required(m, n, path, "text"), joinPath(path, "text"))
	a.Refs = d.refs(m["refs"], joinPath(path, "refs"))
	return a
}

func (d *decoder) maxPerRun(n *yaml.Node, path string, def int) int {
	if n == nil {
		return def
	}
	v, ok := d.integer(n, path)
	if !ok {
		return def
	}
	if v < 0 || v > 1<<20 {
		d.errorf(n, path, RuleType, "max_per_run %d outside 0..%d", v, 1<<20)
		return def
	}
	return int(v)
}

func (d *decoder) faults(n *yaml.Node) Faults {
	f := DefaultFaults()
	if n == nil {
		return f
	}
	m := d.fields(n, "faults", "crash_restart", "partial_write", "global_crash", "messages")
	if m == nil {
		return f
	}
	if g := m["crash_restart"]; g != nil {
		p := "faults.crash_restart"
		if gm := d.fields(g, p, "actors", "max_per_run", "refs"); gm != nil {
			f.CrashRestart.Actors = d.strList(gm["actors"], joinPath(p, "actors"))
			f.CrashRestart.MaxPerRun = d.maxPerRun(gm["max_per_run"], joinPath(p, "max_per_run"), DefaultCrashMaxPerRun)
			f.CrashRestart.Refs = d.refs(gm["refs"], joinPath(p, "refs"))
		}
	}
	if g := m["partial_write"]; g != nil {
		p := "faults.partial_write"
		if gm := d.fields(g, p, "enabled", "refs"); gm != nil {
			f.PartialWrite.Enabled = d.boolean(gm["enabled"], joinPath(p, "enabled"), true)
			f.PartialWrite.Refs = d.refs(gm["refs"], joinPath(p, "refs"))
		}
	}
	if g := m["global_crash"]; g != nil {
		p := "faults.global_crash"
		if gm := d.fields(g, p, "enabled", "max_per_run", "refs"); gm != nil {
			f.GlobalCrash.Enabled = d.boolean(gm["enabled"], joinPath(p, "enabled"), true)
			f.GlobalCrash.MaxPerRun = d.maxPerRun(gm["max_per_run"], joinPath(p, "max_per_run"), DefaultGlobalCrashMaxPerRun)
			f.GlobalCrash.Refs = d.refs(gm["refs"], joinPath(p, "refs"))
		}
	}
	if g := m["messages"]; g != nil {
		p := "faults.messages"
		if gm := d.fields(g, p, "drop", "duplicate", "reorder", "channels", "max_per_run", "refs"); gm != nil {
			f.Messages.Drop = d.boolean(gm["drop"], joinPath(p, "drop"), true)
			f.Messages.Duplicate = d.boolean(gm["duplicate"], joinPath(p, "duplicate"), true)
			f.Messages.Reorder = d.boolean(gm["reorder"], joinPath(p, "reorder"), true)
			f.Messages.Channels = d.strList(gm["channels"], joinPath(p, "channels"))
			f.Messages.MaxPerRun = d.maxPerRun(gm["max_per_run"], joinPath(p, "max_per_run"), DefaultMessageMaxPerRun)
			f.Messages.Refs = d.refs(gm["refs"], joinPath(p, "refs"))
		}
	}
	return f
}

// resolveTypes evaluates actor counts and resolves every type expression.
func (d *decoder) resolveTypes(t *Twin) {
	r := &resolver{
		consts: map[string]*Constant{},
		actors: map[string]int{},
		decls:  map[string]int{},
		twin:   t,
		state:  make([]int, len(t.Types)),
	}
	for i := range t.Constants {
		if _, dup := r.consts[t.Constants[i].Name]; !dup {
			r.consts[t.Constants[i].Name] = &t.Constants[i]
		}
	}
	d.resolveCounts(t, r)
	for i := range t.Types {
		if _, dup := r.decls[t.Types[i].Name]; !dup {
			r.decls[t.Types[i].Name] = i
		}
	}
	siteFor := map[*TypeExpr]typeSite{}
	for _, s := range d.sites {
		siteFor[s.expr] = s
	}
	reporter := func(s typeSite) reportFunc {
		return func(off int, rule, format string, args ...any) {
			d.errorAt(textPos(s.text, off), s.path, rule, format, args...)
		}
	}
	r.resolve = func(i int) {
		r.state[i] = visiting
		td := &t.Types[i]
		if td.TypeExpr != nil {
			if rt := r.typeOf(td.TypeExpr, reporter(siteFor[td.TypeExpr])); rt != nil {
				named := *rt
				named.Name = td.Name
				td.Type = &named
			}
		}
		r.state[i] = done
	}
	for i := range t.Types {
		if r.state[i] == unvisited {
			r.resolve(i)
		}
	}
	resolve := func(e *TypeExpr) *Type {
		if e == nil {
			return nil
		}
		return r.typeOf(e, reporter(siteFor[e]))
	}
	for i := range t.Globals {
		t.Globals[i].Type = resolve(t.Globals[i].TypeExpr)
	}
	for i := range t.Actors {
		a := &t.Actors[i]
		for j := range a.State {
			a.State[j].Type = resolve(a.State[j].TypeExpr)
		}
	}
	for i := range t.Channels {
		t.Channels[i].Message = resolve(t.Channels[i].MessageExpr)
	}
	for i := range t.Actions {
		a := &t.Actions[i]
		for j := range a.Params {
			a.Params[j].Type = resolve(a.Params[j].TypeExpr)
		}
		a.Returns = resolve(a.ReturnsExpr)
	}
}

func (d *decoder) resolveCounts(t *Twin, r *resolver) {
	for _, cs := range d.counts {
		a := &t.Actors[cs.actor]
		s := d.scalars[cs.node]
		var v int64
		switch {
		case cs.node.Kind == yaml.ScalarNode && s.kind == sInt:
			v = s.i
		case cs.node.Kind == yaml.ScalarNode && s.kind == sStr:
			c, ok := r.consts[s.s]
			if !ok {
				d.errorf(cs.node, cs.path, RuleType, "count %q is not a constant", s.s)
				continue
			}
			if c.Kind != ConstInt {
				d.errorf(cs.node, cs.path, RuleType, "constant %q is not an integer", s.s)
				continue
			}
			a.CountConst = s.s
			v = c.Int
		default:
			d.errorf(cs.node, cs.path, RuleSyntax, "count must be an integer or a constant name, found %s", d.describe(cs.node))
			continue
		}
		if v < MinCount || v > MaxCount {
			d.errorf(cs.node, cs.path, RuleType, "count %d outside %d..%d", v, MinCount, MaxCount)
			continue
		}
		a.Count = int(v)
	}
	for i := range t.Actors {
		if _, dup := r.actors[t.Actors[i].Name]; !dup {
			r.actors[t.Actors[i].Name] = t.Actors[i].Count
		}
	}
}
