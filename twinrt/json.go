package twinrt

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
)

// MarshalJSON encodes v per SPEC.md §15.3: bool, number, enum member string,
// ref as "actor#i" or null, record as object, set and sequence as array
// (sets in canonical order), map as array of [key, value] pairs sorted by
// key, and opt as null or {"some": <elem>}.
func (v Value) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	if err := v.writeJSON(&b); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

func (v Value) writeJSON(b *bytes.Buffer) error {
	if v.t == nil {
		return fmt.Errorf("twinrt: cannot marshal zero Value")
	}
	switch v.t.Kind {
	case KindBool:
		b.WriteString(strconv.FormatBool(v.i != 0))
	case KindInt:
		b.WriteString(strconv.FormatInt(v.i, 10))
	case KindEnum:
		writeJSONString(b, v.EnumName())
	case KindRef:
		if v.i < 0 {
			b.WriteString("null")
		} else {
			writeJSONString(b, v.t.Actor+"#"+strconv.FormatInt(v.i, 10))
		}
	case KindRecord:
		b.WriteByte('{')
		for i, f := range v.s {
			if i > 0 {
				b.WriteByte(',')
			}
			writeJSONString(b, v.t.Fields[i].Name)
			b.WriteByte(':')
			if err := f.writeJSON(b); err != nil {
				return err
			}
		}
		b.WriteByte('}')
	case KindSet, KindSeq:
		b.WriteByte('[')
		for i, e := range v.s {
			if i > 0 {
				b.WriteByte(',')
			}
			if err := e.writeJSON(b); err != nil {
				return err
			}
		}
		b.WriteByte(']')
	case KindMap:
		b.WriteByte('[')
		for i := 0; i < len(v.s); i += 2 {
			if i > 0 {
				b.WriteByte(',')
			}
			b.WriteByte('[')
			if err := v.s[i].writeJSON(b); err != nil {
				return err
			}
			b.WriteByte(',')
			if err := v.s[i+1].writeJSON(b); err != nil {
				return err
			}
			b.WriteByte(']')
		}
		b.WriteByte(']')
	case KindOpt:
		if v.i == 0 {
			b.WriteString("null")
		} else {
			b.WriteString(`{"some":`)
			if err := v.s[0].writeJSON(b); err != nil {
				return err
			}
			b.WriteByte('}')
		}
	default:
		return fmt.Errorf("twinrt: unknown kind %q", v.t.Kind)
	}
	return nil
}

func writeJSONString(b *bytes.Buffer, s string) {
	enc, _ := json.Marshal(s)
	b.Write(enc)
}

// ParseValue decodes the §15.3 JSON encoding of a value of type t, checking
// ranges, enum members, instance indexes, and collection limits.
func ParseValue(t *TypeRef, data []byte) (Value, error) {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	var raw any
	if err := dec.Decode(&raw); err != nil {
		return Value{}, fmt.Errorf("parse %s value: %w", t, err)
	}
	if err := expectEOF(dec); err != nil {
		return Value{}, fmt.Errorf("parse %s value: %w", t, err)
	}
	if err := checkDuplicateMembers(data); err != nil {
		return Value{}, fmt.Errorf("parse %s value: %w", t, err)
	}
	return FromJSON(t, raw)
}

// FromJSON converts a decoded JSON value (from a decoder with UseNumber) to
// a Value of type t.
func FromJSON(t *TypeRef, raw any) (Value, error) {
	bad := func(format string, a ...any) (Value, error) {
		return Value{}, fmt.Errorf("%s: "+format, append([]any{t}, a...)...)
	}
	switch t.Kind {
	case KindBool:
		b, ok := raw.(bool)
		if !ok {
			return bad("want bool, got %v", raw)
		}
		return Value{t: t, i: b2i(b)}, nil
	case KindInt:
		n, ok := raw.(json.Number)
		if !ok {
			return bad("want integer, got %v", raw)
		}
		i, err := strconv.ParseInt(n.String(), 10, 64)
		if err != nil {
			return bad("want integer, got %s", n)
		}
		if i < t.Lo || i > t.Hi {
			return bad("%d out of range", i)
		}
		return Value{t: t, i: i}, nil
	case KindEnum:
		s, ok := raw.(string)
		if !ok {
			return bad("want enum member string, got %v", raw)
		}
		idx := t.EnumIndex(s)
		if idx < 0 {
			return bad("unknown member %q", s)
		}
		return Value{t: t, i: int64(idx)}, nil
	case KindRef:
		if raw == nil {
			return Value{t: t, i: -1}, nil
		}
		s, ok := raw.(string)
		if !ok {
			return bad("want \"actor#i\" or null, got %v", raw)
		}
		r, err := ParseInstanceRef(s)
		if err != nil || r.Actor != t.Actor {
			return bad("bad instance ref %q", s)
		}
		if r.Index < 0 || r.Index >= t.count {
			return bad("instance %q out of range", s)
		}
		return Value{t: t, i: int64(r.Index)}, nil
	case KindRecord:
		m, ok := raw.(map[string]any)
		if !ok {
			return bad("want object, got %v", raw)
		}
		if len(m) != len(t.Fields) {
			return bad("want %d fields, got %d", len(t.Fields), len(m))
		}
		fs := make([]Value, len(t.Fields))
		for i := range t.Fields {
			fr, ok := m[t.Fields[i].Name]
			if !ok {
				return bad("missing field %q", t.Fields[i].Name)
			}
			f, err := FromJSON(&t.Fields[i].Type, fr)
			if err != nil {
				return Value{}, err
			}
			fs[i] = f
		}
		return Value{t: t, s: fs}, nil
	case KindSet:
		arr, ok := raw.([]any)
		if !ok {
			return bad("want array, got %v", raw)
		}
		elems := make([]Value, 0, len(arr))
		for _, r := range arr {
			e, err := FromJSON(t.Elem, r)
			if err != nil {
				return Value{}, err
			}
			elems = append(elems, e)
		}
		slices.SortFunc(elems, Compare)
		for i := 1; i < len(elems); i++ {
			if Equal(elems[i-1], elems[i]) {
				return bad("duplicate element %s", elems[i])
			}
		}
		if len(elems) == 0 {
			elems = nil
		}
		return Value{t: t, s: elems}, nil
	case KindSeq:
		arr, ok := raw.([]any)
		if !ok {
			return bad("want array, got %v", raw)
		}
		if len(arr) > t.MaxLen {
			return bad("length %d exceeds %d", len(arr), t.MaxLen)
		}
		s := make([]Value, len(arr))
		for i, r := range arr {
			e, err := FromJSON(t.Elem, r)
			if err != nil {
				return Value{}, err
			}
			s[i] = e
		}
		return Value{t: t, s: s}, nil
	case KindMap:
		arr, ok := raw.([]any)
		if !ok {
			return bad("want array of [key, value], got %v", raw)
		}
		type entry struct{ k, v Value }
		entries := make([]entry, 0, len(arr))
		for _, r := range arr {
			pair, ok := r.([]any)
			if !ok || len(pair) != 2 {
				return bad("want [key, value] pair, got %v", r)
			}
			k, err := FromJSON(t.Key, pair[0])
			if err != nil {
				return Value{}, err
			}
			val, err := FromJSON(t.Elem, pair[1])
			if err != nil {
				return Value{}, err
			}
			entries = append(entries, entry{k, val})
		}
		slices.SortFunc(entries, func(a, b entry) int { return Compare(a.k, b.k) })
		var flat []Value
		for i, e := range entries {
			if i > 0 && Equal(entries[i-1].k, e.k) {
				return bad("duplicate key %s", e.k)
			}
			flat = append(flat, e.k, e.v)
		}
		return Value{t: t, s: flat}, nil
	case KindOpt:
		if raw == nil {
			return Value{t: t}, nil
		}
		m, ok := raw.(map[string]any)
		if !ok || len(m) != 1 {
			return bad(`want null or {"some": ...}, got %v`, raw)
		}
		inner, ok := m["some"]
		if !ok {
			return bad(`want {"some": ...}, got %v`, raw)
		}
		e, err := FromJSON(t.Elem, inner)
		if err != nil {
			return Value{}, err
		}
		return Value{t: t, i: 1, s: []Value{e}}, nil
	}
	return bad("unknown kind")
}

func b2i(b bool) int64 {
	if b {
		return 1
	}
	return 0
}

// CanonicalJSON renders v as canonical JSON (SPEC.md §6.3.3): no
// insignificant whitespace, object keys sorted by byte order, numbers as
// written, no HTML escaping.
func CanonicalJSON(v any) ([]byte, error) {
	first, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	if err := checkDuplicateMembers(first); err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(first))
	dec.UseNumber()
	var generic any
	if err := dec.Decode(&generic); err != nil {
		return nil, err
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(generic); err != nil {
		return nil, err
	}
	return bytes.TrimRight(b.Bytes(), "\n"), nil
}

// ParseInstanceRef parses "actor#i".
func ParseInstanceRef(s string) (InstanceRef, error) {
	actor, idx, ok := strings.Cut(s, "#")
	if !ok || actor == "" {
		return InstanceRef{}, fmt.Errorf("instance ref %q: want actor#index", s)
	}
	n, err := strconv.Atoi(idx)
	if err != nil || n < 0 {
		return InstanceRef{}, fmt.Errorf("instance ref %q: bad index", s)
	}
	return InstanceRef{Actor: actor, Index: n}, nil
}

// expectEOF reports an error if dec has any input left besides whitespace.
func expectEOF(dec *json.Decoder) error {
	var extra json.RawMessage
	if err := dec.Decode(&extra); err != io.EOF { //nolint:errorlint // io.EOF is returned unwrapped
		if err == nil {
			return errors.New("trailing data after value")
		}
		return err
	}
	return nil
}

// checkDuplicateMembers rejects JSON objects (at any depth) that repeat a
// member name; decoding into a map would silently keep only the last one.
// data must already be known to be valid JSON.
func checkDuplicateMembers(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.UseNumber()
	type frame struct {
		object bool
		key    bool // next string token is a member name
		seen   map[string]bool
	}
	var stack []*frame
	for {
		tok, err := dec.Token()
		if err == io.EOF { //nolint:errorlint // io.EOF is returned unwrapped
			return nil
		}
		if err != nil {
			return err
		}
		var top *frame
		if len(stack) > 0 {
			top = stack[len(stack)-1]
		}
		if d, ok := tok.(json.Delim); ok {
			switch d {
			case '{', '[':
				if top != nil && top.object {
					top.key = true
				}
				stack = append(stack, &frame{object: d == '{', key: d == '{', seen: map[string]bool{}})
			case '}', ']':
				stack = stack[:len(stack)-1]
			}
			continue
		}
		if top == nil || !top.object {
			continue
		}
		if top.key {
			name, _ := tok.(string)
			if top.seen[name] {
				return fmt.Errorf("duplicate object member %q", name)
			}
			top.seen[name] = true
			top.key = false
			continue
		}
		top.key = true
	}
}
