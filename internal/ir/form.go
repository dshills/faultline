package ir

import (
	"bytes"
	"encoding/json"
	"sort"
	"strconv"
	"strings"
)

// The document form is an ordered, format-neutral tree built from a Twin. It
// drives the YAML writer, the JSON writer, equality, and the IR hash, so all
// of them agree on what the IR contains.
//
// Node types: *omap, []any (block list), flowList, string, text (a string
// that may be written as a block scalar), quoted (a string written
// double-quoted), int64, bool.

type omap struct {
	keys []string
	vals []any
	flow bool
}

func (m *omap) set(k string, v any) {
	m.keys = append(m.keys, k)
	m.vals = append(m.vals, v)
}

type (
	flowList []any
	text     string // expression text: trailing whitespace is not significant
	rawText  string // descriptive text: written exactly
	quoted   string
)

// formOptions selects between the written form (defaults omitted where the
// source may omit them) and the explicit form used for hashing (§6.1: every
// default made explicit).
type formOptions struct {
	explicit bool
}

func buildForm(t *Twin, o formOptions) *omap {
	root := &omap{}
	root.set("version", int64(t.Version))
	root.set("name", t.Name)
	if t.Description != "" || o.explicit {
		root.set("description", rawText(t.Description))
	}
	if t.Sources.Spec != nil || t.Sources.Plan != nil {
		src := &omap{}
		for _, kv := range []struct {
			key string
			s   *Source
		}{{"spec", t.Sources.Spec}, {"plan", t.Sources.Plan}} {
			if kv.s == nil {
				continue
			}
			sm := &omap{flow: true}
			sm.set("path", kv.s.Path)
			if kv.s.SHA256 != "" || o.explicit {
				sm.set("sha256", quoted(kv.s.SHA256))
			}
			src.set(kv.key, sm)
		}
		root.set("sources", src)
	} else if o.explicit {
		root.set("sources", &omap{})
	}
	if len(t.Types) > 0 || o.explicit {
		tm := &omap{}
		for _, d := range t.Types {
			tm.set(d.Name, typeText(d.TypeExpr))
		}
		root.set("types", tm)
	}
	if len(t.Constants) > 0 || o.explicit {
		cm := &omap{}
		for _, c := range t.Constants {
			if c.Kind == ConstBool {
				cm.set(c.Name, c.Bool)
			} else {
				cm.set(c.Name, c.Int)
			}
		}
		root.set("constants", cm)
	}
	if len(t.Globals) > 0 || o.explicit {
		root.set("globals", variablesForm(t.Globals, o))
	}
	if len(t.Actors) > 0 || o.explicit {
		l := make([]any, 0, len(t.Actors))
		for i := range t.Actors {
			a := &t.Actors[i]
			m := &omap{}
			m.set("name", a.Name)
			if a.CountConst != "" {
				m.set("count", a.CountConst)
			} else {
				m.set("count", int64(a.Count))
			}
			if len(a.State) > 0 || o.explicit {
				m.set("state", variablesForm(a.State, o))
			}
			if a.OnRestart != nil {
				m.set("on_restart", text(a.OnRestart.Text))
			}
			setRefs(m, a.Refs, o)
			l = append(l, m)
		}
		root.set("actors", l)
	}
	if len(t.Channels) > 0 || o.explicit {
		l := make([]any, 0, len(t.Channels))
		for i := range t.Channels {
			c := &t.Channels[i]
			m := &omap{}
			m.set("name", c.Name)
			m.set("from", c.From)
			m.set("to", c.To)
			m.set("message", typeText(c.MessageExpr))
			m.set("capacity", int64(c.Capacity))
			m.set("ordering", string(c.Ordering))
			setRefs(m, c.Refs, o)
			l = append(l, m)
		}
		root.set("channels", l)
	}
	if len(t.Actions) > 0 || o.explicit {
		l := make([]any, 0, len(t.Actions))
		for i := range t.Actions {
			l = append(l, actionForm(&t.Actions[i], o))
		}
		root.set("actions", l)
	}
	if len(t.Invariants) > 0 || o.explicit {
		l := make([]any, 0, len(t.Invariants))
		for _, inv := range t.Invariants {
			m := &omap{}
			m.set("name", inv.Name)
			m.set("expr", text(inv.Expr.Text))
			setRefs(m, inv.Refs, o)
			l = append(l, m)
		}
		root.set("invariants", l)
	}
	switch {
	case t.Terminal != nil:
		root.set("terminal", text(t.Terminal.Text))
	case o.explicit:
		root.set("terminal", text("false"))
	}
	if o.explicit || !t.Faults.IsDefault() {
		root.set("faults", faultsForm(t, o))
	}
	if len(t.Observe) > 0 || o.explicit {
		l := make([]any, 0, len(t.Observe))
		for _, ob := range t.Observe {
			l = append(l, ob.Text)
		}
		root.set("observe", l)
	}
	if len(t.Assumptions) > 0 || o.explicit {
		l := make([]any, 0, len(t.Assumptions))
		for _, a := range t.Assumptions {
			m := &omap{}
			m.set("text", rawText(a.Text))
			setRefs(m, a.Refs, o)
			l = append(l, m)
		}
		root.set("assumptions", l)
	}
	return root
}

func typeText(e *TypeExpr) string {
	if e == nil {
		return ""
	}
	return e.String()
}

func setRefs(m *omap, refs []Ref, o formOptions) {
	if len(refs) == 0 && !o.explicit {
		return
	}
	l := make(flowList, 0, len(refs))
	for _, r := range refs {
		l = append(l, quoted(r.String()))
	}
	m.set("refs", l)
}

func variablesForm(vars []Variable, o formOptions) []any {
	l := make([]any, 0, len(vars))
	for i := range vars {
		v := &vars[i]
		m := &omap{}
		m.set("name", v.Name)
		m.set("type", typeText(v.TypeExpr))
		m.set("durability", string(v.Durability))
		switch {
		case v.Init != nil:
			m.set("init", literalForm(v.Init.Text))
		case o.explicit && v.Type != nil:
			m.set("init", literalForm(v.Type.ZeroLiteral()))
		}
		setRefs(m, v.Refs, o)
		l = append(l, m)
	}
	return l
}

// literalForm renders an init literal the way it is written: integers and
// booleans as YAML scalars, "{}" as an empty mapping, anything else as a
// string.
func literalForm(s string) any {
	switch {
	case s == "{}":
		return &omap{flow: true}
	case s == "true" || s == "false":
		return s == "true"
	case intRE.MatchString(s):
		if v, err := strconv.ParseInt(s, 10, 64); err == nil {
			return v
		}
	}
	return text(s)
}

func actionForm(a *Action, o formOptions) *omap {
	m := &omap{}
	m.set("name", a.Name)
	m.set("actor", a.Actor)
	if len(a.Params) > 0 || o.explicit {
		l := make([]any, 0, len(a.Params))
		for _, p := range a.Params {
			pm := &omap{flow: true}
			pm.set("name", p.Name)
			pm.set("type", typeText(p.TypeExpr))
			l = append(l, pm)
		}
		m.set("params", l)
	}
	if a.Receive != nil {
		rm := &omap{flow: true}
		rm.set("channel", a.Receive.Channel)
		rm.set("as", a.Receive.As)
		m.set("receive", rm)
	}
	switch {
	case a.Guard != nil:
		m.set("guard", text(a.Guard.Text))
	case o.explicit:
		m.set("guard", text("true"))
	}
	if a.Effect.Text != "" || o.explicit {
		m.set("effect", text(a.Effect.Text))
	}
	if !a.Atomic || o.explicit {
		m.set("atomic", a.Atomic)
	}
	if a.ReturnsExpr != nil {
		m.set("returns", typeText(a.ReturnsExpr))
	}
	setRefs(m, a.Refs, o)
	return m
}

func stringsFlow(s []string) flowList {
	l := make(flowList, 0, len(s))
	for _, v := range s {
		l = append(l, v)
	}
	return l
}

func faultsForm(t *Twin, o formOptions) *omap {
	f := &t.Faults
	root := &omap{}

	cr := &omap{}
	switch {
	case o.explicit:
		cr.set("actors", stringsFlow(t.CrashActors()))
	case f.CrashRestart.Actors != nil:
		cr.set("actors", stringsFlow(f.CrashRestart.Actors))
	}
	cr.set("max_per_run", int64(f.CrashRestart.MaxPerRun))
	setRefs(cr, f.CrashRestart.Refs, o)
	root.set("crash_restart", cr)

	pw := &omap{}
	pw.set("enabled", f.PartialWrite.Enabled)
	setRefs(pw, f.PartialWrite.Refs, o)
	root.set("partial_write", pw)

	gc := &omap{}
	gc.set("enabled", f.GlobalCrash.Enabled)
	gc.set("max_per_run", int64(f.GlobalCrash.MaxPerRun))
	setRefs(gc, f.GlobalCrash.Refs, o)
	root.set("global_crash", gc)

	ms := &omap{}
	ms.set("drop", f.Messages.Drop)
	ms.set("duplicate", f.Messages.Duplicate)
	ms.set("reorder", f.Messages.Reorder)
	switch {
	case o.explicit:
		ms.set("channels", stringsFlow(t.MessageFaultChannels()))
	case f.Messages.Channels != nil:
		ms.set("channels", stringsFlow(f.Messages.Channels))
	}
	ms.set("max_per_run", int64(f.Messages.MaxPerRun))
	setRefs(ms, f.Messages.Refs, o)
	root.set("messages", ms)
	return root
}

// writeJSONForm renders a form node as JSON. With sorted set, object keys are
// sorted by byte order and no whitespace is emitted (canonical JSON, §6.3.3);
// otherwise keys keep form order and output is indented by two spaces.
func writeJSONForm(b *bytes.Buffer, v any, sorted bool, indent string) {
	nl := func(ind string) {
		if !sorted {
			b.WriteByte('\n')
			b.WriteString(ind)
		}
	}
	switch x := v.(type) {
	case *omap:
		if len(x.keys) == 0 {
			b.WriteString("{}")
			return
		}
		idx := make([]int, len(x.keys))
		for i := range idx {
			idx[i] = i
		}
		if sorted {
			sort.Slice(idx, func(a, c int) bool { return x.keys[idx[a]] < x.keys[idx[c]] })
		}
		b.WriteByte('{')
		for n, i := range idx {
			if n > 0 {
				b.WriteByte(',')
			}
			nl(indent + "  ")
			writeJSONString(b, x.keys[i])
			b.WriteByte(':')
			if !sorted {
				b.WriteByte(' ')
			}
			writeJSONForm(b, x.vals[i], sorted, indent+"  ")
		}
		nl(indent)
		b.WriteByte('}')
	case []any:
		writeJSONList(b, x, sorted, indent, nl)
	case flowList:
		writeJSONList(b, x, sorted, indent, nl)
	case string:
		writeJSONString(b, x)
	case text:
		writeJSONString(b, string(x))
	case rawText:
		writeJSONString(b, string(x))
	case quoted:
		writeJSONString(b, string(x))
	case int64:
		b.WriteString(strconv.FormatInt(x, 10))
	case bool:
		b.WriteString(strconv.FormatBool(x))
	default:
		b.WriteString("null")
	}
}

func writeJSONList(b *bytes.Buffer, l []any, sorted bool, indent string, nl func(string)) {
	if len(l) == 0 {
		b.WriteString("[]")
		return
	}
	b.WriteByte('[')
	for i, e := range l {
		if i > 0 {
			b.WriteByte(',')
		}
		nl(indent + "  ")
		writeJSONForm(b, e, sorted, indent+"  ")
	}
	nl(indent)
	b.WriteByte(']')
}

// writeJSONString writes s as a JSON string without HTML escaping, matching
// encoding/json with SetEscapeHTML(false) (as twinrt.CanonicalJSON does).
func writeJSONString(b *bytes.Buffer, s string) {
	var sb bytes.Buffer
	enc := json.NewEncoder(&sb)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(s) // encoding a string cannot fail
	b.Write(bytes.TrimRight(sb.Bytes(), "\n"))
}

// isMultiline reports whether a text value needs a block scalar.
func isMultiline(s string) bool { return strings.Contains(s, "\n") }
