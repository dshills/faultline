package ir

import (
	"fmt"
	"math"
	"strconv"
	"strings"
)

// TypeKind is the kind of a type expression or resolved type.
type TypeKind string

// Type kinds. KindNamed occurs only in TypeExpr (a reference to a declared
// type); resolved Types never have it.
const (
	KindBool   TypeKind = "bool"
	KindInt    TypeKind = "int"
	KindEnum   TypeKind = "enum"
	KindRef    TypeKind = "ref"
	KindRecord TypeKind = "record"
	KindSet    TypeKind = "set"
	KindMap    TypeKind = "map"
	KindSeq    TypeKind = "seq"
	KindOpt    TypeKind = "opt"
	KindNamed  TypeKind = "named"
)

// TypeExpr is a parsed type expression (§6.3) as written. Offsets are 0-based
// byte offsets into the source text of the expression.
type TypeExpr struct {
	Kind    TypeKind
	Name    string     // KindNamed: referenced type name
	Lo, Hi  *ConstExpr // KindInt
	Members []Ident    // KindEnum
	Actor   string     // KindRef
	Fields  []FieldExpr
	Elem    *TypeExpr  // set/seq/opt element, map value
	Key     *TypeExpr  // map key
	Size    *ConstExpr // KindSeq: N
	Offset  int
}

// Ident is an identifier with its offset.
type Ident struct {
	Name   string
	Offset int
}

// FieldExpr is a record field in a type expression.
type FieldExpr struct {
	Name   string
	Type   *TypeExpr
	Offset int
}

// ConstOp is a constant-expression node kind.
type ConstOp byte

// Constant expression node kinds.
const (
	ConstLit   ConstOp = 'n' // integer literal
	ConstName  ConstOp = 'c' // constant reference
	ConstParen ConstOp = '(' // parenthesized X
	ConstNeg   ConstOp = '~' // unary minus X
	ConstAdd   ConstOp = '+'
	ConstSub   ConstOp = '-'
	ConstMul   ConstOp = '*'
)

// ConstExpr is a constant expression in a type bound or size: integer
// literals, constant names, + - *, unary minus, and parentheses (§6.4).
type ConstExpr struct {
	Op     ConstOp
	Value  int64  // ConstLit
	Name   string // ConstName
	X, Y   *ConstExpr
	Offset int
}

// String renders the expression canonically (no spaces).
func (c *ConstExpr) String() string {
	var b strings.Builder
	c.write(&b)
	return b.String()
}

func (c *ConstExpr) write(b *strings.Builder) {
	switch c.Op {
	case ConstLit:
		b.WriteString(strconv.FormatInt(c.Value, 10))
	case ConstName:
		b.WriteString(c.Name)
	case ConstParen:
		b.WriteByte('(')
		c.X.write(b)
		b.WriteByte(')')
	case ConstNeg:
		b.WriteByte('-')
		c.X.write(b)
	default:
		c.X.write(b)
		b.WriteByte(byte(c.Op))
		c.Y.write(b)
	}
}

// String renders the type expression canonically, e.g.
// "record{status: Status, amount: int[0..3]}".
func (t *TypeExpr) String() string {
	var b strings.Builder
	t.write(&b)
	return b.String()
}

func (t *TypeExpr) write(b *strings.Builder) {
	switch t.Kind {
	case KindBool:
		b.WriteString("bool")
	case KindNamed:
		b.WriteString(t.Name)
	case KindInt:
		b.WriteString("int[")
		t.Lo.write(b)
		b.WriteString("..")
		t.Hi.write(b)
		b.WriteByte(']')
	case KindEnum:
		b.WriteString("enum{")
		for i, m := range t.Members {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(m.Name)
		}
		b.WriteByte('}')
	case KindRef:
		b.WriteString("ref<" + t.Actor + ">")
	case KindRecord:
		b.WriteString("record{")
		for i, f := range t.Fields {
			if i > 0 {
				b.WriteString(", ")
			}
			b.WriteString(f.Name + ": ")
			f.Type.write(b)
		}
		b.WriteByte('}')
	case KindSet, KindOpt:
		b.WriteString(string(t.Kind) + "<")
		t.Elem.write(b)
		b.WriteByte('>')
	case KindMap:
		b.WriteString("map<")
		t.Key.write(b)
		b.WriteString(", ")
		t.Elem.write(b)
		b.WriteByte('>')
	case KindSeq:
		b.WriteString("seq<")
		t.Elem.write(b)
		b.WriteString(", ")
		t.Size.write(b)
		b.WriteByte('>')
	}
}

// SyntaxError is a type-expression parse error at a byte offset.
type SyntaxError struct {
	Offset int
	Msg    string
}

func (e *SyntaxError) Error() string { return fmt.Sprintf("offset %d: %s", e.Offset, e.Msg) }

// ParseTypeExpr parses a type expression. Errors are *SyntaxError.
func ParseTypeExpr(s string) (*TypeExpr, error) {
	p := &typeParser{lx: lexer{src: s}}
	p.next()
	t := p.typeExpr()
	if p.err == nil && p.tok.kind != tEOF {
		p.fail(p.tok.off, "unexpected %s after type", p.tok)
	}
	if p.err != nil {
		return nil, p.err
	}
	return t, nil
}

// ParseConstExpr parses a constant expression. Errors are *SyntaxError.
func ParseConstExpr(s string) (*ConstExpr, error) {
	p := &typeParser{lx: lexer{src: s}}
	p.next()
	c := p.constExpr()
	if p.err == nil && p.tok.kind != tEOF {
		p.fail(p.tok.off, "unexpected %s after expression", p.tok)
	}
	if p.err != nil {
		return nil, p.err
	}
	return c, nil
}

type tokKind int

const (
	tEOF tokKind = iota
	tIdent
	tInt
	tPunct // single character in tok.text, or ".."
	tBad
)

type token struct {
	kind tokKind
	text string
	off  int
}

func (t token) String() string {
	switch t.kind {
	case tEOF:
		return "end of type"
	case tIdent:
		return fmt.Sprintf("identifier %q", t.text)
	case tInt:
		return fmt.Sprintf("integer %s", t.text)
	default:
		return fmt.Sprintf("%q", t.text)
	}
}

type lexer struct {
	src string
	pos int
}

func isIdentStart(c byte) bool {
	return c == '_' || (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

func (l *lexer) next() token {
	for l.pos < len(l.src) && (l.src[l.pos] == ' ' || l.src[l.pos] == '\t' || l.src[l.pos] == '\n' || l.src[l.pos] == '\r') {
		l.pos++
	}
	if l.pos >= len(l.src) {
		return token{kind: tEOF, off: l.pos}
	}
	start := l.pos
	c := l.src[l.pos]
	switch {
	case isIdentStart(c):
		for l.pos < len(l.src) && (isIdentStart(l.src[l.pos]) || isDigit(l.src[l.pos])) {
			l.pos++
		}
		return token{kind: tIdent, text: l.src[start:l.pos], off: start}
	case isDigit(c):
		for l.pos < len(l.src) && (isDigit(l.src[l.pos]) || isIdentStart(l.src[l.pos])) {
			l.pos++
		}
		return token{kind: tInt, text: l.src[start:l.pos], off: start}
	case c == '.' && l.pos+1 < len(l.src) && l.src[l.pos+1] == '.':
		l.pos += 2
		return token{kind: tPunct, text: "..", off: start}
	case strings.IndexByte("[]{}<>,:()+-*", c) >= 0:
		l.pos++
		return token{kind: tPunct, text: string(c), off: start}
	}
	l.pos++
	return token{kind: tBad, text: string(c), off: start}
}

type typeParser struct {
	lx    lexer
	tok   token
	err   *SyntaxError
	depth int // current nesting of types, parentheses, and unary minus
	ops   int // binary operators parsed so far
}

// maxConstOps bounds the binary operators in one expression; with
// MaxNesting it bounds the depth of every tree the parser returns, so
// recursive evaluation and printing cannot exhaust the stack.
const maxConstOps = 256

// enter records one more nesting level and reports whether it is allowed.
func (p *typeParser) enter() bool {
	p.depth++
	if p.depth > MaxNesting {
		p.fail(p.tok.off, "expression nested deeper than %d levels", MaxNesting)
		return false
	}
	return true
}

func (p *typeParser) leave() { p.depth-- }

func (p *typeParser) binop() bool {
	p.ops++
	if p.ops > maxConstOps {
		p.fail(p.tok.off, "more than %d operators in constant expression", maxConstOps)
		return false
	}
	return true
}

func (p *typeParser) next() { p.tok = p.lx.next() }

func (p *typeParser) fail(off int, format string, args ...any) {
	if p.err == nil {
		p.err = &SyntaxError{Offset: off, Msg: fmt.Sprintf(format, args...)}
	}
	// Stop the parse: jump to EOF.
	p.tok = token{kind: tEOF, off: len(p.lx.src)}
	p.lx.pos = len(p.lx.src)
}

func (p *typeParser) is(punct string) bool { return p.tok.kind == tPunct && p.tok.text == punct }

func (p *typeParser) expect(punct string) int {
	off := p.tok.off
	if !p.is(punct) {
		p.fail(off, "expected %q, found %s", punct, p.tok)
		return off
	}
	p.next()
	return off
}

func (p *typeParser) ident(what string) Ident {
	if p.tok.kind != tIdent {
		p.fail(p.tok.off, "expected %s, found %s", what, p.tok)
		return Ident{}
	}
	id := Ident{Name: p.tok.text, Offset: p.tok.off}
	p.next()
	return id
}

// Type keywords. They cannot be used as type names.
var typeKeywords = map[string]TypeKind{
	"bool": KindBool, "int": KindInt, "enum": KindEnum, "ref": KindRef,
	"record": KindRecord, "set": KindSet, "map": KindMap, "seq": KindSeq, "opt": KindOpt,
}

func (p *typeParser) typeExpr() *TypeExpr {
	if p.err != nil {
		return nil
	}
	if p.tok.kind != tIdent {
		p.fail(p.tok.off, "expected type, found %s", p.tok)
		return nil
	}
	if !p.enter() {
		return nil
	}
	defer p.leave()
	off := p.tok.off
	kind, kw := typeKeywords[p.tok.text]
	if !kw {
		t := &TypeExpr{Kind: KindNamed, Name: p.tok.text, Offset: off}
		p.next()
		return t
	}
	p.next()
	t := &TypeExpr{Kind: kind, Offset: off}
	switch kind {
	case KindBool:
	case KindInt:
		p.expect("[")
		t.Lo = p.constExpr()
		p.expect("..")
		t.Hi = p.constExpr()
		p.expect("]")
	case KindEnum:
		p.expect("{")
		for p.err == nil {
			t.Members = append(t.Members, p.ident("enum member"))
			if p.is(",") {
				p.next()
				if p.is("}") {
					break
				}
				continue
			}
			break
		}
		p.expect("}")
	case KindRef:
		p.expect("<")
		t.Actor = p.ident("actor name").Name
		p.expect(">")
	case KindRecord:
		p.expect("{")
		for p.err == nil {
			id := p.ident("field name")
			p.expect(":")
			ft := p.typeExpr()
			t.Fields = append(t.Fields, FieldExpr{Name: id.Name, Type: ft, Offset: id.Offset})
			if p.is(",") {
				p.next()
				if p.is("}") {
					break
				}
				continue
			}
			break
		}
		p.expect("}")
	case KindSet, KindOpt:
		p.expect("<")
		t.Elem = p.typeExpr()
		p.expect(">")
	case KindMap:
		p.expect("<")
		t.Key = p.typeExpr()
		p.expect(",")
		t.Elem = p.typeExpr()
		p.expect(">")
	case KindSeq:
		p.expect("<")
		t.Elem = p.typeExpr()
		p.expect(",")
		t.Size = p.constExpr()
		p.expect(">")
	}
	if p.err != nil {
		return nil
	}
	return t
}

// constExpr := term { (+|-) term }
func (p *typeParser) constExpr() *ConstExpr {
	x := p.constTerm()
	for p.err == nil && (p.is("+") || p.is("-")) && p.binop() {
		op := ConstOp(p.tok.text[0])
		off := p.tok.off
		p.next()
		y := p.constTerm()
		x = &ConstExpr{Op: op, X: x, Y: y, Offset: off}
	}
	return x
}

// term := unary { * unary }
func (p *typeParser) constTerm() *ConstExpr {
	x := p.constUnary()
	for p.err == nil && p.is("*") && p.binop() {
		off := p.tok.off
		p.next()
		y := p.constUnary()
		x = &ConstExpr{Op: ConstMul, X: x, Y: y, Offset: off}
	}
	return x
}

// unary := - unary | int | name | ( constExpr )
func (p *typeParser) constUnary() *ConstExpr {
	if p.err != nil {
		return nil
	}
	off := p.tok.off
	if !p.enter() {
		return nil
	}
	defer p.leave()
	switch {
	case p.is("-"):
		p.next()
		if p.tok.kind == tInt && p.tok.text == minInt64Digits {
			// The magnitude of math.MinInt64 is not an int64 by itself.
			p.next()
			return &ConstExpr{Op: ConstLit, Value: math.MinInt64, Offset: off}
		}
		return &ConstExpr{Op: ConstNeg, X: p.constUnary(), Offset: off}
	case p.is("("):
		p.next()
		x := p.constExpr()
		p.expect(")")
		return &ConstExpr{Op: ConstParen, X: x, Offset: off}
	case p.tok.kind == tInt:
		text := p.tok.text
		if !isDecimal(text) {
			p.fail(off, "invalid integer %q: integers are plain decimal", text)
			return nil
		}
		v, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			p.fail(off, "integer %s out of range", text)
			return nil
		}
		p.next()
		return &ConstExpr{Op: ConstLit, Value: v, Offset: off}
	case p.tok.kind == tIdent:
		name := p.tok.text
		p.next()
		return &ConstExpr{Op: ConstName, Name: name, Offset: off}
	}
	p.fail(off, "expected integer or constant, found %s", p.tok)
	return nil
}

const minInt64Digits = "9223372036854775808"

// isDecimal reports whether s matches 0|[1-9][0-9]*.
func isDecimal(s string) bool {
	if s == "" || (s[0] == '0' && len(s) > 1) {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isDigit(s[i]) {
			return false
		}
	}
	return true
}
