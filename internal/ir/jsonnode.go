package ir

import (
	"strconv"
	"unicode/utf16"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

// MaxNesting bounds the nesting depth of JSON documents and of type and
// constant expressions, so hostile input yields an error instead of
// exhausting the stack.
const MaxNesting = 64

// parseJSON builds a yaml.Node tree from JSON input that has already passed
// json.Valid. It is used instead of the YAML parser so that every valid JSON
// string (including \/ and surrogate-pair escapes) decodes exactly as
// encoding/json decodes it, number tokens stay distinct from strings, and
// node positions refer to the original bytes. Strings become double-quoted
// scalars; integers, true, false, and null become plain scalars; any other
// number is an error. Columns count runes, as in the YAML parser.
func (d *doc) parseJSON(data []byte) *yaml.Node {
	s := &jsonScanner{d: d, data: data, line: 1, col: 1}
	return s.value(0)
}

type jsonScanner struct {
	d         *doc
	data      []byte
	i         int
	line, col int
}

func (s *jsonScanner) pos() Pos { return Pos{Line: s.line, Col: s.col} }

// adv consumes one byte.
func (s *jsonScanner) adv() {
	b := s.data[s.i]
	s.i++
	switch {
	case b == '\n':
		s.line++
		s.col = 1
	case b&0xC0 != 0x80: // first byte of a rune
		s.col++
	}
}

func (s *jsonScanner) ws() {
	for s.i < len(s.data) {
		switch s.data[s.i] {
		case ' ', '\t', '\n', '\r':
			s.adv()
		default:
			return
		}
	}
}

func (s *jsonScanner) node(kind yaml.Kind, p Pos) *yaml.Node {
	return &yaml.Node{Kind: kind, Line: p.Line, Column: p.Col}
}

func (s *jsonScanner) value(depth int) *yaml.Node {
	s.ws()
	p := s.pos()
	if depth > MaxNesting {
		s.d.errorAt(p, "", RuleSyntax, "document nested deeper than %d levels", MaxNesting)
		s.i = len(s.data)
		return s.node(yaml.ScalarNode, p)
	}
	if s.i >= len(s.data) {
		return s.node(yaml.ScalarNode, p)
	}
	switch s.data[s.i] {
	case '{':
		n := s.node(yaml.MappingNode, p)
		n.Style = yaml.FlowStyle
		s.adv()
		for s.ws(); s.i < len(s.data) && s.data[s.i] != '}'; s.ws() {
			n.Content = append(n.Content, s.value(depth+1)) // key
			s.ws()
			if s.i < len(s.data) && s.data[s.i] == ':' {
				s.adv()
			}
			n.Content = append(n.Content, s.value(depth+1))
			s.ws()
			if s.i < len(s.data) && s.data[s.i] == ',' {
				s.adv()
			}
		}
		if s.i < len(s.data) {
			s.adv()
		}
		return n
	case '[':
		n := s.node(yaml.SequenceNode, p)
		n.Style = yaml.FlowStyle
		s.adv()
		for s.ws(); s.i < len(s.data) && s.data[s.i] != ']'; s.ws() {
			n.Content = append(n.Content, s.value(depth+1))
			s.ws()
			if s.i < len(s.data) && s.data[s.i] == ',' {
				s.adv()
			}
		}
		if s.i < len(s.data) {
			s.adv()
		}
		return n
	case '"':
		return s.str(p)
	default:
		start := s.i
		for s.i < len(s.data) && !isJSONDelim(s.data[s.i]) {
			s.adv()
		}
		n := s.node(yaml.ScalarNode, p)
		n.Value = string(s.data[start:s.i])
		switch {
		case n.Value == "true" || n.Value == "false" || n.Value == "null" || intRE.MatchString(n.Value):
		default:
			s.d.errorAt(p, "", RuleSyntax, "number %s is not allowed: only plain decimal integers are supported", n.Value)
		}
		return n
	}
}

func isJSONDelim(c byte) bool {
	switch c {
	case ',', ']', '}', ':', ' ', '\t', '\n', '\r':
		return true
	}
	return false
}

// str decodes a JSON string, recording the source position of every
// decoded byte.
func (s *jsonScanner) str(p Pos) *yaml.Node {
	n := s.node(yaml.ScalarNode, p)
	n.Style = yaml.DoubleQuotedStyle
	s.adv() // opening quote
	var out []byte
	var posMap []Pos
	emit := func(r rune, at Pos) {
		before := len(out)
		out = utf8.AppendRune(out, r)
		for range len(out) - before {
			posMap = append(posMap, at)
		}
	}
	for s.i < len(s.data) && s.data[s.i] != '"' {
		at := s.pos()
		c := s.data[s.i]
		if c != '\\' {
			r, size := utf8.DecodeRune(s.data[s.i:])
			for range size {
				s.adv()
			}
			emit(r, at)
			continue
		}
		s.adv()
		e := s.data[s.i]
		s.adv()
		switch e {
		case 'b':
			emit('\b', at)
		case 'f':
			emit('\f', at)
		case 'n':
			emit('\n', at)
		case 'r':
			emit('\r', at)
		case 't':
			emit('\t', at)
		case 'u':
			r := s.hex4()
			if utf16.IsSurrogate(r) {
				if s.i+1 < len(s.data) && s.data[s.i] == '\\' && s.data[s.i+1] == 'u' {
					save, line, col := s.i, s.line, s.col
					s.adv()
					s.adv()
					if dec := utf16.DecodeRune(r, s.hex4()); dec != utf8.RuneError {
						r = dec
					} else {
						s.i, s.line, s.col = save, line, col
						r = utf8.RuneError
					}
				} else {
					r = utf8.RuneError
				}
			}
			emit(r, at)
		default: // '"', '\\', '/'
			emit(rune(e), at)
		}
	}
	end := s.pos()
	if s.i < len(s.data) {
		s.adv() // closing quote
	}
	n.Value = string(out)
	s.d.posMaps[n] = append(posMap, end)
	return n
}

func (s *jsonScanner) hex4() rune {
	if s.i+4 > len(s.data) {
		return utf8.RuneError
	}
	v, err := strconv.ParseUint(string(s.data[s.i:s.i+4]), 16, 32)
	for range 4 {
		s.adv()
	}
	if err != nil {
		return utf8.RuneError
	}
	return rune(v)
}
