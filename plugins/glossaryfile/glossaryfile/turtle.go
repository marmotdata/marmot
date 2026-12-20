package glossaryfile

import (
	"fmt"
	"net/url"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"
)

// A Turtle 1.1 reader (https://www.w3.org/TR/turtle/), which also reads N-Triples. It is written here rather than
// taken from a library because no small, maintained Go RDF library under a standard licence reads Turtle: the ones
// that do carry no licence, an unusual one, or a dependency without one.

const (
	rdfNS    = "http://www.w3.org/1999/02/22-rdf-syntax-ns#"
	rdfType  = rdfNS + "type"
	rdfFirst = rdfNS + "first"
	rdfRest  = rdfNS + "rest"
	rdfNil   = rdfNS + "nil"
	xsdNS    = "http://www.w3.org/2001/XMLSchema#"
)

type nodeKind int

const (
	nodeIRI nodeKind = iota
	nodeBlank
	nodeLiteral
)

// node is an RDF term: an IRI, a blank node label or a literal with its language or datatype.
type node struct {
	kind     nodeKind
	value    string
	lang     string
	datatype string
}

// triple is one statement, with the line its subject was written on.
type triple struct {
	s, p, o node
	line    int
}

type turtleParser struct {
	src      []rune
	pos      int
	line     int
	base     *url.URL
	prefixes map[string]string
	blanks   int
	triples  []triple
}

// turtleError is a syntax error with its line.
type turtleError struct {
	line int
	msg  string
}

func (e *turtleError) Error() string { return fmt.Sprintf("line %d: %s", e.line, e.msg) }

// parseTurtle reads a Turtle document. baseIRI resolves relative IRIs when the document sets no @base.
func parseTurtle(data []byte, baseIRI string) (triples []triple, err error) {
	if !utf8.Valid(data) {
		return nil, fmt.Errorf("the file is not UTF-8")
	}
	p := &turtleParser{src: []rune(string(data)), line: 1, prefixes: map[string]string{}}
	if baseIRI != "" {
		p.base, _ = url.Parse(baseIRI)
	}
	defer func() {
		if r := recover(); r != nil {
			te, ok := r.(*turtleError)
			if !ok {
				panic(r)
			}
			triples, err = nil, te
		}
	}()
	for {
		p.skipSpace()
		if p.eof() {
			break
		}
		p.statement()
	}
	return p.triples, nil
}

func (p *turtleParser) fail(format string, args ...any) {
	panic(&turtleError{line: p.line, msg: fmt.Sprintf(format, args...)})
}

func (p *turtleParser) eof() bool { return p.pos >= len(p.src) }

func (p *turtleParser) peek() rune {
	if p.eof() {
		return 0
	}
	return p.src[p.pos]
}

func (p *turtleParser) peekAt(n int) rune {
	if p.pos+n >= len(p.src) {
		return 0
	}
	return p.src[p.pos+n]
}

func (p *turtleParser) next() rune {
	if p.eof() {
		p.fail("unexpected end of file")
	}
	r := p.src[p.pos]
	p.pos++
	if r == '\n' {
		p.line++
	}
	return r
}

func (p *turtleParser) expect(r rune) {
	p.skipSpace()
	if p.peek() != r {
		p.fail("expected %q, found %s", r, p.found())
	}
	p.next()
}

func (p *turtleParser) found() string {
	if p.eof() {
		return "end of file"
	}
	return strconv.QuoteRune(p.peek())
}

func (p *turtleParser) skipSpace() {
	for !p.eof() {
		r := p.peek()
		switch {
		case r == '#':
			for !p.eof() && p.peek() != '\n' {
				p.next()
			}
		case r == ' ' || r == '\t' || r == '\r' || r == '\n':
			p.next()
		default:
			return
		}
	}
}

// keyword reports whether the input continues with word, case-insensitively, followed by something that cannot
// continue a name, and consumes it if so.
func (p *turtleParser) keyword(word string) bool {
	n := len([]rune(word))
	if p.pos+n > len(p.src) || !strings.EqualFold(string(p.src[p.pos:p.pos+n]), word) {
		return false
	}
	if after := p.peekAt(n); isNameChar(after) || after == ':' {
		return false
	}
	for range n {
		p.next()
	}
	return true
}

func (p *turtleParser) statement() {
	switch {
	case p.peek() == '@':
		p.next()
		switch {
		case p.keyword("prefix"):
			p.prefixDecl()
			p.expect('.')
		case p.keyword("base"):
			p.baseDecl()
			p.expect('.')
		default:
			p.fail("unknown directive")
		}
	case p.keyword("PREFIX"):
		p.prefixDecl()
	case p.keyword("BASE"):
		p.baseDecl()
	default:
		p.triplesStatement()
		p.expect('.')
	}
}

func (p *turtleParser) prefixDecl() {
	p.skipSpace()
	prefix := p.prefixName()
	if p.peek() != ':' {
		p.fail("expected ':' after prefix %q", prefix)
	}
	p.next()
	p.skipSpace()
	p.prefixes[prefix] = p.iriRef()
}

func (p *turtleParser) baseDecl() {
	p.skipSpace()
	iri := p.iriRef()
	u, err := url.Parse(iri)
	if err != nil {
		p.fail("invalid base IRI %q", iri)
	}
	p.base = u
}

func (p *turtleParser) triplesStatement() {
	p.skipSpace()
	line := p.line
	if p.peek() == '[' {
		subject, empty := p.blankNodePropertyList()
		p.skipSpace()
		if empty || p.peek() != '.' {
			p.predicateObjectList(subject, line)
		}
		return
	}
	subject := p.subject()
	p.predicateObjectList(subject, line)
}

func (p *turtleParser) subject() node {
	p.skipSpace()
	switch p.peek() {
	case '<':
		return node{kind: nodeIRI, value: p.iriRef()}
	case '_':
		return p.blankLabel()
	case '(':
		return p.collection()
	}
	return node{kind: nodeIRI, value: p.prefixedName()}
}

func (p *turtleParser) predicateObjectList(subject node, line int) {
	for {
		p.skipSpace()
		pred := p.predicate()
		for {
			obj := p.object()
			p.emit(subject, pred, obj, line)
			p.skipSpace()
			if p.peek() != ',' {
				break
			}
			p.next()
		}
		p.skipSpace()
		if p.peek() != ';' {
			return
		}
		for p.peek() == ';' {
			p.next()
			p.skipSpace()
		}
		// A predicate list may end with a semicolon.
		if r := p.peek(); r == '.' || r == ']' || r == 0 {
			return
		}
	}
}

func (p *turtleParser) emit(s, pred, o node, line int) {
	p.triples = append(p.triples, triple{s: s, p: pred, o: o, line: line})
}

func (p *turtleParser) predicate() node {
	p.skipSpace()
	if p.peek() == 'a' && !isNameChar(p.peekAt(1)) && p.peekAt(1) != ':' {
		p.next()
		return node{kind: nodeIRI, value: rdfType}
	}
	if p.peek() == '<' {
		return node{kind: nodeIRI, value: p.iriRef()}
	}
	return node{kind: nodeIRI, value: p.prefixedName()}
}

func (p *turtleParser) object() node {
	p.skipSpace()
	r := p.peek()
	switch {
	case r == '<':
		return node{kind: nodeIRI, value: p.iriRef()}
	case r == '_':
		return p.blankLabel()
	case r == '[':
		n, _ := p.blankNodePropertyList()
		return n
	case r == '(':
		return p.collection()
	case r == '"' || r == '\'':
		return p.literal()
	case r == '+' || r == '-' || r == '.' || (r >= '0' && r <= '9'):
		return p.numeric()
	case p.keyword("true"):
		return node{kind: nodeLiteral, value: "true", datatype: xsdNS + "boolean"}
	case p.keyword("false"):
		return node{kind: nodeLiteral, value: "false", datatype: xsdNS + "boolean"}
	}
	return node{kind: nodeIRI, value: p.prefixedName()}
}

func (p *turtleParser) newBlank() node {
	p.blanks++
	return node{kind: nodeBlank, value: fmt.Sprintf("_:b%d", p.blanks)}
}

// blankNodePropertyList reads [ ... ], reporting whether it was empty.
func (p *turtleParser) blankNodePropertyList() (node, bool) {
	line := p.line
	p.expect('[')
	n := p.newBlank()
	p.skipSpace()
	if p.peek() == ']' {
		p.next()
		return n, true
	}
	p.predicateObjectList(n, line)
	p.expect(']')
	return n, false
}

func (p *turtleParser) collection() node {
	line := p.line
	p.expect('(')
	head := node{kind: nodeIRI, value: rdfNil}
	var last node
	for {
		p.skipSpace()
		if p.peek() == ')' {
			p.next()
			return head
		}
		item := p.object()
		cell := p.newBlank()
		if head.value == rdfNil {
			head = cell
		} else {
			p.emit(last, node{kind: nodeIRI, value: rdfRest}, cell, line)
		}
		p.emit(cell, node{kind: nodeIRI, value: rdfFirst}, item, line)
		last = cell
		p.skipSpace()
		if p.peek() == ')' {
			p.next()
			p.emit(last, node{kind: nodeIRI, value: rdfRest}, node{kind: nodeIRI, value: rdfNil}, line)
			return head
		}
	}
}

func (p *turtleParser) blankLabel() node {
	if p.next() != '_' || p.peek() != ':' {
		p.fail("expected a blank node label")
	}
	p.next()
	start := p.pos
	for !p.eof() && (isNameChar(p.peek()) || p.peek() == '.') {
		p.next()
	}
	p.unreadTrailingDots(start)
	if p.pos == start {
		p.fail("empty blank node label")
	}
	return node{kind: nodeBlank, value: "_:l" + string(p.src[start:p.pos])}
}

// unreadTrailingDots gives back the dots a name ended with: a name cannot end with one, so it ends the statement.
func (p *turtleParser) unreadTrailingDots(start int) {
	for p.pos > start && p.src[p.pos-1] == '.' {
		p.pos--
	}
}

func (p *turtleParser) iriRef() string {
	p.skipSpace()
	if p.next() != '<' {
		p.fail("expected an IRI")
	}
	var b strings.Builder
	for {
		r := p.next()
		switch {
		case r == '>':
			return p.resolve(b.String())
		case r == '\\':
			b.WriteRune(p.unicodeEscape())
		case r <= 0x20 || strings.ContainsRune("<\"{}|^`", r):
			p.fail("character %q is not allowed in an IRI", r)
		default:
			b.WriteRune(r)
		}
	}
}

func (p *turtleParser) resolve(iri string) string {
	if p.base == nil {
		return iri
	}
	u, err := url.Parse(iri)
	if err != nil {
		p.fail("invalid IRI %q", iri)
	}
	if u.IsAbs() {
		return iri
	}
	return p.base.ResolveReference(u).String()
}

func (p *turtleParser) unicodeEscape() rune {
	var n int
	switch p.next() {
	case 'u':
		n = 4
	case 'U':
		n = 8
	default:
		p.fail("invalid escape in an IRI")
	}
	return p.hexRune(n)
}

func (p *turtleParser) hexRune(n int) rune {
	var v rune
	var digits strings.Builder
	for range n {
		r := p.next()
		digits.WriteRune(r)
		var d rune
		switch lower := unicode.ToLower(r); {
		case lower >= '0' && lower <= '9':
			d = lower - '0'
		case lower >= 'a' && lower <= 'f':
			d = lower - 'a' + 10
		default:
			p.fail("invalid unicode escape %q", digits.String())
		}
		if v > unicode.MaxRune {
			p.fail("invalid unicode escape %q", digits.String())
		}
		v = v<<4 | d
	}
	if !utf8.ValidRune(v) {
		p.fail("invalid unicode escape %q", digits.String())
	}
	return v
}

// prefixName reads the prefix of a prefixed name, which may be empty.
func (p *turtleParser) prefixName() string {
	start := p.pos
	for !p.eof() && (isNameChar(p.peek()) || p.peek() == '.') {
		p.next()
	}
	p.unreadTrailingDots(start)
	return string(p.src[start:p.pos])
}

func (p *turtleParser) prefixedName() string {
	p.skipSpace()
	prefix := p.prefixName()
	if p.peek() != ':' {
		if p.eof() {
			p.fail("unexpected end of file")
		}
		p.fail("unexpected %s", p.found())
	}
	p.next()
	ns, ok := p.prefixes[prefix]
	if !ok {
		p.fail("prefix %q is not declared", prefix)
	}
	var b strings.Builder
	end := 0
	for !p.eof() {
		r := p.peek()
		switch {
		case r == '\\':
			p.next()
			esc := p.next()
			if !strings.ContainsRune("_~.-!$&'()*+,;=/?#@%", esc) {
				p.fail("invalid escape \\%c in a name", esc)
			}
			b.WriteRune(esc)
			end = b.Len()
			continue
		case r == '%':
			p.next()
			h1, h2 := p.next(), p.next()
			if !isHex(h1) || !isHex(h2) {
				p.fail("invalid percent escape in a name")
			}
			b.WriteRune('%')
			b.WriteRune(h1)
			b.WriteRune(h2)
			end = b.Len()
			continue
		case isNameChar(r) || r == ':':
			p.next()
			b.WriteRune(r)
			end = b.Len()
			continue
		case r == '.':
			// A dot continues the name only when a name character follows it.
			if n := p.peekAt(1); isNameChar(n) || n == ':' || n == '%' || n == '\\' {
				p.next()
				b.WriteRune(r)
				continue
			}
		}
		break
	}
	return ns + b.String()[:end]
}

func isHex(r rune) bool {
	return (r >= '0' && r <= '9') || (r >= 'a' && r <= 'f') || (r >= 'A' && r <= 'F')
}

func isNameChar(r rune) bool {
	return r == '_' || r == '-' || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z') ||
		r == 0xB7 || (r >= 0x80 && (unicode.IsLetter(r) || unicode.IsDigit(r) || unicode.Is(unicode.Mn, r)))
}

func (p *turtleParser) literal() node {
	quote := p.next()
	long := false
	if p.peek() == quote && p.peekAt(1) == quote {
		p.next()
		p.next()
		long = true
	} else if p.peek() == quote {
		p.next()
		return p.literalSuffix("")
	}
	var b strings.Builder
	for {
		r := p.next()
		switch {
		case r == quote && !long:
			return p.literalSuffix(b.String())
		case r == quote && long && p.peek() == quote && p.peekAt(1) == quote:
			// Up to two more quotes may belong to the string before the closing three.
			for p.peekAt(2) == quote {
				b.WriteRune(quote)
				p.next()
			}
			p.next()
			p.next()
			return p.literalSuffix(b.String())
		case r == '\\':
			b.WriteRune(p.stringEscape())
		case !long && (r == '\n' || r == '\r'):
			p.fail("line break in a short string")
		default:
			b.WriteRune(r)
		}
	}
}

func (p *turtleParser) stringEscape() rune {
	r := p.next()
	switch r {
	case 't':
		return '\t'
	case 'b':
		return '\b'
	case 'n':
		return '\n'
	case 'r':
		return '\r'
	case 'f':
		return '\f'
	case '"', '\'', '\\':
		return r
	case 'u':
		return p.hexRune(4)
	case 'U':
		return p.hexRune(8)
	}
	p.fail("invalid escape \\%c in a string", r)
	return 0
}

func (p *turtleParser) literalSuffix(value string) node {
	n := node{kind: nodeLiteral, value: value}
	switch {
	case p.peek() == '@':
		p.next()
		start := p.pos
		for !p.eof() && (unicode.IsLetter(p.peek()) || unicode.IsDigit(p.peek()) || p.peek() == '-') {
			p.next()
		}
		if p.pos == start {
			p.fail("empty language tag")
		}
		n.lang = strings.ToLower(string(p.src[start:p.pos]))
	case p.peek() == '^' && p.peekAt(1) == '^':
		p.next()
		p.next()
		if p.peek() == '<' {
			n.datatype = p.iriRef()
		} else {
			n.datatype = p.prefixedName()
		}
	}
	return n
}

func (p *turtleParser) numeric() node {
	start := p.pos
	if r := p.peek(); r == '+' || r == '-' {
		p.next()
	}
	digits := func() int {
		n := 0
		for r := p.peek(); r >= '0' && r <= '9'; r = p.peek() {
			p.next()
			n++
		}
		return n
	}
	whole := digits()
	datatype := xsdNS + "integer"
	if p.peek() == '.' && p.peekAt(1) >= '0' && p.peekAt(1) <= '9' {
		p.next()
		digits()
		datatype = xsdNS + "decimal"
	} else if whole == 0 {
		p.fail("invalid number")
	}
	if r := p.peek(); r == 'e' || r == 'E' {
		p.next()
		if r := p.peek(); r == '+' || r == '-' {
			p.next()
		}
		if digits() == 0 {
			p.fail("invalid exponent")
		}
		datatype = xsdNS + "double"
	}
	return node{kind: nodeLiteral, value: string(p.src[start:p.pos]), datatype: datatype}
}
