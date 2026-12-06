package twinrt

import "encoding/binary"

// Encoder builds the canonical binary encoding of a state (SPEC.md §8.1).
// Generated code writes every state component in a fixed order. Two states
// are equal iff their encodings are equal.
type Encoder struct {
	buf []byte
}

// Reset clears the encoder for reuse.
func (e *Encoder) Reset() { e.buf = e.buf[:0] }

// Bytes returns the encoding so far. The slice aliases the encoder's buffer.
func (e *Encoder) Bytes() []byte { return e.buf }

// Int appends a signed integer (zig-zag varint).
func (e *Encoder) Int(n int64) { e.buf = binary.AppendVarint(e.buf, n) }

// Uint appends an unsigned integer (varint).
func (e *Encoder) Uint(n uint64) { e.buf = binary.AppendUvarint(e.buf, n) }

// Bool appends a boolean.
func (e *Encoder) Bool(b bool) {
	if b {
		e.buf = append(e.buf, 1)
	} else {
		e.buf = append(e.buf, 0)
	}
}

// Value appends a value. Structure comes from the type, so no type tags are
// written: scalars are one varint; collections are a length then elements;
// options are a tag then the element when present.
func (e *Encoder) Value(v Value) {
	switch v.t.Kind {
	case KindBool:
		e.Bool(v.i != 0)
	case KindInt, KindEnum, KindRef:
		e.Int(v.i)
	case KindRecord:
		for _, f := range v.s {
			e.Value(f)
		}
	case KindOpt:
		e.Bool(v.i != 0)
		if v.i != 0 {
			e.Value(v.s[0])
		}
	default: // set, map (flattened pairs), seq
		e.Uint(uint64(len(v.s)))
		for _, x := range v.s {
			e.Value(x)
		}
	}
}

// EncodeValue returns the canonical encoding of a single value.
func EncodeValue(v Value) []byte {
	var e Encoder
	e.Value(v)
	return e.Bytes()
}
