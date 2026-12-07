// Package validate runs every static check of SPEC.md §7 on a loaded twin:
// safety and type checks of expressions (delegated to internal/expr),
// structural checks on declarations, traceability checks against the spec
// and plan, and warnings. It also computes the state-space bound (§6.3.4).
package validate

import (
	"bytes"
	"errors"
	"fmt"
	"math/big"
	"path"
	"regexp"
	"strings"

	"github.com/dshills/faultline/internal/expr"
	"github.com/dshills/faultline/internal/ir"
)

// Diagnostic is one validation finding (see expr.Diagnostic).
type Diagnostic = expr.Diagnostic

// Document is a source document (spec or plan) used by the traceability
// checks.
type Document struct {
	// Name is the configured path, slash-separated and relative to the
	// project root when possible (e.g. "specs/SPEC.md"). A reference
	// names this document when its FILE equals Name or path.Base(Name).
	Name string
	Data []byte
}

// Inputs are the documents the twin is checked against. Plan is nil when
// no plan is configured.
type Inputs struct {
	Spec *Document
	Plan *Document
}

// Result is the outcome of Validate.
type Result struct {
	Twin *ir.Twin
	// Checked is the typed program; it is complete (usable by codegen)
	// only when HasErrors() is false.
	Checked     *expr.Checked
	Diagnostics []Diagnostic // sorted by expr.SortDiagnostics
	// StateSpace is the upper bound on distinct model states (§6.3.4).
	StateSpace *big.Int
}

// HasErrors reports whether any diagnostic is an error.
func (r *Result) HasErrors() bool { return expr.HasErrors(r.Diagnostics) }

// MaxBindings is the V-TYPE-9 limit on an action's binding-count bound.
const MaxBindings = 1 << 20

var invariantNameRE = regexp.MustCompile(`^[A-Z][A-Za-z0-9]*$`)

// Validate runs every check on t, which must have loaded without errors
// (use LoadDiagnostics to convert load failures).
func Validate(t *ir.Twin, in Inputs) *Result {
	v := &validator{t: t, in: in}
	v.names()
	v.structure()
	v.faults()
	v.observe()
	v.refs()
	v.sources()

	checked, ds := expr.Check(t)
	exprErrors := expr.HasErrors(ds)
	v.diags = append(v.diags, ds...)
	v.bindings(checked)
	v.warnings(checked, exprErrors || expr.HasErrors(v.diags))

	expr.SortDiagnostics(v.diags)
	return &Result{Twin: t, Checked: checked, Diagnostics: v.diags, StateSpace: StateSpace(t)}
}

// LoadDiagnostics converts an error returned by ir.Load or ir.Parse into
// diagnostics. It reports false when err does not carry IR load errors
// (for example, an unreadable file).
func LoadDiagnostics(err error) ([]Diagnostic, bool) {
	var list ir.ErrorList
	if !errors.As(err, &list) {
		return nil, false
	}
	out := make([]Diagnostic, 0, len(list))
	for _, e := range list {
		id := e.Rule
		if id == "" {
			id = ir.RuleSyntax
		}
		p := e.Path
		if p == "" {
			p = "(document)"
		}
		out = append(out, Diagnostic{ID: id, Severity: expr.Error, Path: p, File: e.Pos, Msg: e.Msg})
	}
	expr.SortDiagnostics(out)
	return out, true
}

type validator struct {
	t     *ir.Twin
	in    Inputs
	diags []Diagnostic
}

func (v *validator) add(id string, sev expr.Severity, p string, pos ir.Pos, format string, args ...any) {
	v.diags = append(v.diags, Diagnostic{ID: id, Severity: sev, Path: p, File: pos, Msg: fmt.Sprintf(format, args...)})
}

func (v *validator) errorf(id, p string, pos ir.Pos, format string, args ...any) {
	v.add(id, expr.Error, p, pos, format, args...)
}

// names enforces V-TYPE-1 beyond what the loader checks: uniqueness within
// each namespace, the invariant name pattern, reserved words, and
// collisions in the shared expression namespace.
//
// Namespaces: types, constants, globals, actors, channels, and enum
// members share the expression namespace (an identifier in an expression
// must resolve to exactly one of them); members may repeat across enums
// because they are resolved by context. State variables are per actor and
// may not reuse an expression-namespace name (they would shadow it).
// Actions and invariants each form their own namespace. Params and the
// receive binding are per action and may not collide with each other, the
// actor's state, or the expression namespace.
func (v *validator) names() {
	t := v.t
	type decl struct{ kind, path string }
	shared := map[string]decl{}
	declare := func(name, kind, p string, pos ir.Pos) {
		if name == "" {
			return
		}
		if expr.ReservedNames[name] {
			v.errorf(expr.TypeNames, p, pos, "%s name %q is a reserved word", kind, name)
			return
		}
		if strings.HasPrefix(name, "__") {
			v.errorf(expr.TypeNames, p, pos, "%s name %q must not start with \"__\"", kind, name)
			return
		}
		if prev, ok := shared[name]; ok {
			v.errorf(expr.TypeNames, p, pos, "%s name %q is already declared as %s at %s", kind, name, prev.kind, prev.path)
			return
		}
		shared[name] = decl{kind, p}
	}
	for i := range t.Types {
		declare(t.Types[i].Name, "type", fmt.Sprintf("types.%s", t.Types[i].Name), t.Types[i].Pos)
	}
	for i := range t.Constants {
		declare(t.Constants[i].Name, "constant", fmt.Sprintf("constants.%s", t.Constants[i].Name), t.Constants[i].Pos)
	}
	for i := range t.Globals {
		declare(t.Globals[i].Name, "global", fmt.Sprintf("globals[%d].name", i), t.Globals[i].Pos)
	}
	for i := range t.Actors {
		declare(t.Actors[i].Name, "actor", fmt.Sprintf("actors[%d].name", i), t.Actors[i].Pos)
	}
	for i := range t.Channels {
		declare(t.Channels[i].Name, "channel", fmt.Sprintf("channels[%d].name", i), t.Channels[i].Pos)
	}
	members := map[string]bool{}
	for _, e := range enumMembers(t) {
		if members[e] {
			continue
		}
		members[e] = true
		if prev, ok := shared[e]; ok {
			v.errorf(expr.TypeNames, prev.path, ir.Pos{}, "%s name %q collides with an enum member of the same name", prev.kind, e)
			continue
		}
		if expr.ReservedNames[e] {
			v.errorf(expr.TypeNames, "types", ir.Pos{}, "enum member %q is a reserved word", e)
		}
	}

	for i := range t.Actors {
		a := &t.Actors[i]
		seen := map[string]bool{}
		for j := range a.State {
			s := &a.State[j]
			p := fmt.Sprintf("actors[%d].state[%d].name", i, j)
			switch {
			case seen[s.Name]:
				v.errorf(expr.TypeNames, p, s.Pos, "duplicate state variable %q in actor %s", s.Name, a.Name)
			case expr.ReservedNames[s.Name] || strings.HasPrefix(s.Name, "__"):
				v.errorf(expr.TypeNames, p, s.Pos, "state variable name %q is reserved", s.Name)
			case shared[s.Name].kind != "":
				v.errorf(expr.TypeNames, p, s.Pos, "state variable %q shadows %s %q", s.Name, shared[s.Name].kind, s.Name)
			case members[s.Name]:
				v.errorf(expr.TypeNames, p, s.Pos, "state variable %q collides with an enum member", s.Name)
			}
			seen[s.Name] = true
		}
	}

	actions := map[string]bool{}
	for i := range t.Actions {
		a := &t.Actions[i]
		if actions[a.Name] {
			v.errorf(expr.TypeNames, fmt.Sprintf("actions[%d].name", i), a.Pos, "duplicate action name %q", a.Name)
		}
		actions[a.Name] = true
		actor := t.Actor(a.Actor)
		local := map[string]bool{}
		check := func(name, p string, pos ir.Pos) {
			switch {
			case local[name]:
				v.errorf(expr.TypeNames, p, pos, "duplicate name %q in action %s", name, a.Name)
			case expr.ReservedNames[name] || strings.HasPrefix(name, "__"):
				v.errorf(expr.TypeNames, p, pos, "name %q is reserved", name)
			case shared[name].kind != "":
				v.errorf(expr.TypeNames, p, pos, "%q shadows %s %q", name, shared[name].kind, name)
			case members[name]:
				v.errorf(expr.TypeNames, p, pos, "%q collides with an enum member", name)
			case actor != nil && actor.StateVar(name) != nil:
				v.errorf(expr.TypeNames, p, pos, "%q shadows state variable %s.%s", name, actor.Name, name)
			}
			local[name] = true
		}
		for j := range a.Params {
			check(a.Params[j].Name, fmt.Sprintf("actions[%d].params[%d].name", i, j), a.Params[j].Pos)
		}
		if a.Receive != nil {
			check(a.Receive.As, fmt.Sprintf("actions[%d].receive.as", i), a.Receive.Pos)
		}
	}

	invs := map[string]bool{}
	for i := range t.Invariants {
		inv := &t.Invariants[i]
		p := fmt.Sprintf("invariants[%d].name", i)
		switch {
		case !invariantNameRE.MatchString(inv.Name):
			v.errorf(expr.TypeNames, p, inv.Pos, "invariant name %q must match [A-Z][A-Za-z0-9]*", inv.Name)
		case invs[inv.Name]:
			v.errorf(expr.TypeNames, p, inv.Pos, "duplicate invariant name %q", inv.Name)
		}
		invs[inv.Name] = true
	}
}

// enumMembers lists the members of every enum type in the twin, in
// declaration order (with repeats).
func enumMembers(t *ir.Twin) []string {
	var out []string
	seen := map[*ir.Type]bool{}
	var walk func(*ir.Type)
	walk = func(ty *ir.Type) {
		if ty == nil || seen[ty] {
			return
		}
		seen[ty] = true
		if ty.Kind == ir.KindEnum {
			out = append(out, ty.Members...)
		}
		for _, f := range ty.Fields {
			walk(f.Type)
		}
		walk(ty.Elem)
		walk(ty.Key)
	}
	for i := range t.Types {
		walk(t.Types[i].Type)
	}
	for i := range t.Globals {
		walk(t.Globals[i].Type)
	}
	for i := range t.Actors {
		for j := range t.Actors[i].State {
			walk(t.Actors[i].State[j].Type)
		}
	}
	for i := range t.Channels {
		walk(t.Channels[i].Message)
	}
	for i := range t.Actions {
		for j := range t.Actions[i].Params {
			walk(t.Actions[i].Params[j].Type)
		}
		walk(t.Actions[i].Returns)
	}
	return out
}

// structure enforces V-TYPE-2 for references between declarations that
// the loader leaves unresolved: channel endpoints, action actors, and
// receive channels.
func (v *validator) structure() {
	t := v.t
	for i := range t.Channels {
		c := &t.Channels[i]
		if t.Actor(c.From) == nil {
			v.errorf(expr.TypeResolve, fmt.Sprintf("channels[%d].from", i), c.Pos, "unknown actor %q", c.From)
		}
		if t.Actor(c.To) == nil {
			v.errorf(expr.TypeResolve, fmt.Sprintf("channels[%d].to", i), c.Pos, "unknown actor %q", c.To)
		}
	}
	for i := range t.Actions {
		a := &t.Actions[i]
		if t.Actor(a.Actor) == nil {
			v.errorf(expr.TypeResolve, fmt.Sprintf("actions[%d].actor", i), a.Pos, "unknown actor %q", a.Actor)
		}
		if a.Receive == nil {
			continue
		}
		c := t.Channel(a.Receive.Channel)
		switch {
		case c == nil:
			v.errorf(expr.TypeResolve, fmt.Sprintf("actions[%d].receive.channel", i), a.Receive.Pos, "unknown channel %q", a.Receive.Channel)
		case c.To != a.Actor:
			v.errorf(expr.TypeResolve, fmt.Sprintf("actions[%d].receive.channel", i), a.Receive.Pos,
				"channel %s delivers to actor %s, not to %s", c.Name, c.To, a.Actor)
		}
	}
}

// faults enforces V-TYPE-7.
func (v *validator) faults() {
	t := v.t
	f := &t.Faults
	seen := map[string]bool{}
	for i, a := range f.CrashRestart.Actors {
		p := fmt.Sprintf("faults.crash_restart.actors[%d]", i)
		switch {
		case t.Actor(a) == nil:
			v.errorf(expr.TypeFaults, p, ir.Pos{}, "unknown actor %q", a)
		case seen[a]:
			v.errorf(expr.TypeFaults, p, ir.Pos{}, "actor %q listed twice", a)
		}
		seen[a] = true
	}
	seen = map[string]bool{}
	for i, c := range f.Messages.Channels {
		p := fmt.Sprintf("faults.messages.channels[%d]", i)
		switch {
		case t.Channel(c) == nil:
			v.errorf(expr.TypeFaults, p, ir.Pos{}, "unknown channel %q", c)
		case seen[c]:
			v.errorf(expr.TypeFaults, p, ir.Pos{}, "channel %q listed twice", c)
		}
		seen[c] = true
	}
}

// observe enforces V-TYPE-8: each entry names a global or `actor.var`.
func (v *validator) observe() {
	t := v.t
	seen := map[string]bool{}
	for i, o := range v.t.Observe {
		p := fmt.Sprintf("observe[%d]", i)
		actor, name := o.Split()
		switch {
		case seen[o.Text]:
			v.errorf(expr.TypeObserve, p, o.Pos, "%q observed twice", o.Text)
		case actor == "" && t.Global(name) == nil:
			v.errorf(expr.TypeObserve, p, o.Pos, "unknown global %q", name)
		case actor != "" && t.Actor(actor) == nil:
			v.errorf(expr.TypeObserve, p, o.Pos, "unknown actor %q", actor)
		case actor != "" && t.Actor(actor).StateVar(name) == nil:
			v.errorf(expr.TypeObserve, p, o.Pos, "actor %s has no state variable %q", actor, name)
		}
		seen[o.Text] = true
	}
}

// refs enforces V-REF-1 and V-REF-2.
func (v *validator) refs() {
	t := v.t
	check := func(p string, refs []ir.Ref) {
		for j, r := range refs {
			v.checkRef(fmt.Sprintf("%s.refs[%d]", p, j), r)
		}
	}
	for i := range t.Globals {
		check(fmt.Sprintf("globals[%d]", i), t.Globals[i].Refs)
	}
	for i := range t.Actors {
		a := &t.Actors[i]
		check(fmt.Sprintf("actors[%d]", i), a.Refs)
		for j := range a.State {
			check(fmt.Sprintf("actors[%d].state[%d]", i, j), a.State[j].Refs)
		}
	}
	for i := range t.Channels {
		check(fmt.Sprintf("channels[%d]", i), t.Channels[i].Refs)
	}
	for i := range t.Actions {
		a := &t.Actions[i]
		p := fmt.Sprintf("actions[%d]", i)
		if len(a.Refs) == 0 {
			v.errorf(expr.RefMissing, p+".refs", a.Pos, "action %s has no spec or plan reference", a.Name)
		}
		check(p, a.Refs)
	}
	for i := range t.Invariants {
		inv := &t.Invariants[i]
		p := fmt.Sprintf("invariants[%d]", i)
		if len(inv.Refs) == 0 {
			v.errorf(expr.RefMissing, p+".refs", inv.Pos, "invariant %s has no spec or plan reference", inv.Name)
		}
		check(p, inv.Refs)
	}
	check("faults.crash_restart", t.Faults.CrashRestart.Refs)
	check("faults.partial_write", t.Faults.PartialWrite.Refs)
	check("faults.global_crash", t.Faults.GlobalCrash.Refs)
	check("faults.messages", t.Faults.Messages.Refs)
	for i := range t.Assumptions {
		check(fmt.Sprintf("assumptions[%d]", i), t.Assumptions[i].Refs)
	}
}

// checkRef enforces V-REF-2 for one reference (well-formedness was checked
// by the loader).
func (v *validator) checkRef(p string, r ir.Ref) {
	doc, which := v.document(r.File)
	if doc == nil {
		switch {
		case which != "":
			v.errorf(expr.RefRange, p, r.Pos, "reference %s names the %s, but no %s is configured", r, which, which)
		default:
			v.errorf(expr.RefRange, p, r.Pos, "reference %s names neither the spec (%s) nor the plan%s", r, docName(v.in.Spec), planHint(v.in.Plan))
		}
		return
	}
	if n := lineCount(doc.Data); r.End > n {
		v.errorf(expr.RefRange, p, r.Pos, "reference %s is beyond the end of %s (%d lines)", r, doc.Name, n)
	}
}

func docName(d *Document) string {
	if d == nil {
		return "none"
	}
	return d.Name
}

func planHint(d *Document) string {
	if d == nil {
		return ""
	}
	return " (" + d.Name + ")"
}

// document returns the document a reference FILE names. When it names a
// document that is not configured (PLAN.md without a plan), which is
// "plan" and the document is nil.
func (v *validator) document(file string) (doc *Document, which string) {
	matches := func(d *Document) bool {
		if d == nil {
			return false
		}
		name := strings.ReplaceAll(d.Name, "\\", "/")
		return file == name || file == path.Base(name)
	}
	switch {
	case matches(v.in.Spec):
		return v.in.Spec, "spec"
	case matches(v.in.Plan):
		return v.in.Plan, "plan"
	case v.in.Plan == nil && path.Base(file) == "PLAN.md":
		return nil, "plan"
	}
	return nil, ""
}

// lineCount returns the number of lines in data; a final line without a
// trailing newline counts.
func lineCount(data []byte) int {
	n := bytes.Count(data, []byte{'\n'})
	if len(data) > 0 && data[len(data)-1] != '\n' {
		n++
	}
	return n
}

// sources enforces V-REF-3: sources.spec.sha256 is present, and so is
// sources.plan.sha256 when sources.plan is recorded.
func (v *validator) sources() {
	s := v.t.Sources
	switch {
	case s.Spec == nil:
		v.errorf(expr.RefSources, "sources.spec", ir.Pos{}, "sources.spec is missing")
	case s.Spec.SHA256 == "":
		v.errorf(expr.RefSources, "sources.spec.sha256", s.Spec.Pos, "sources.spec.sha256 is missing")
	}
	if s.Plan != nil && s.Plan.SHA256 == "" {
		v.errorf(expr.RefSources, "sources.plan.sha256", s.Plan.Pos, "sources.plan.sha256 is missing")
	}
}

// bindings enforces V-TYPE-9.
func (v *validator) bindings(c *expr.Checked) {
	t := v.t
	limit := big.NewInt(MaxBindings)
	for i := range t.Actions {
		var effect *expr.Block
		if c != nil && c.Actions[i] != nil && c.Actions[i].Effect != nil {
			effect = c.Actions[i].Effect.Block
		}
		b, ok := BindingBound(t, &t.Actions[i], effect)
		if ok && b.Cmp(limit) > 0 {
			v.errorf(expr.TypeBindings, fmt.Sprintf("actions[%d]", i), t.Actions[i].Pos,
				"action %s has a binding-count bound of %s, above the limit of 2^20 (1048576); narrow param types, channel capacity, or choose domains",
				t.Actions[i].Name, b.String())
		}
	}
}

// BindingBound returns the V-TYPE-9 binding-count bound of action a: the
// instance count × the product of param domain sizes × (receive actions)
// capacity × sender count × the product of the choose domain sizes along
// any path of effect (nil when the effect did not check). ok is false when
// the action's actor or channel is unresolved.
func BindingBound(t *ir.Twin, a *ir.Action, effect *expr.Block) (bound *big.Int, ok bool) {
	actor := t.Actor(a.Actor)
	if actor == nil {
		return nil, false
	}
	b := big.NewInt(int64(actor.Count))
	for j := range a.Params {
		if ty := a.Params[j].Type; ty != nil {
			b.Mul(b, ty.RuntimeType().Cardinality())
		}
	}
	if a.Receive != nil {
		ch := t.Channel(a.Receive.Channel)
		if ch == nil {
			return nil, false
		}
		senders := 1
		if from := t.Actor(ch.From); from != nil {
			senders = from.Count
		}
		b.Mul(b, big.NewInt(int64(ch.Capacity)))
		b.Mul(b, big.NewInt(int64(senders)))
	}
	if effect != nil {
		b.Mul(b, expr.ChooseBound(effect))
	}
	return b, true
}
