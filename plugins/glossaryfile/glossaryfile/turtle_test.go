package glossaryfile

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func iri(v string) node { return node{kind: nodeIRI, value: v} }

func lit(v, lang, datatype string) node {
	return node{kind: nodeLiteral, value: v, lang: lang, datatype: datatype}
}

// statements drops lines, which TestTurtleLines checks on its own.
func statements(t *testing.T, src string) [][3]node {
	t.Helper()
	triples, err := parseTurtle([]byte(src), "")
	require.NoError(t, err)
	var out [][3]node
	for _, tr := range triples {
		out = append(out, [3]node{tr.s, tr.p, tr.o})
	}
	return out
}

func TestTurtleSyntax(t *testing.T) {
	const ex = "http://ex.test/"
	cases := map[string]struct {
		src  string
		want [][3]node
	}{
		"prefixes, a and lists": {
			"@prefix ex: <http://ex.test/> .\nPREFIX x: <http://x.test/>\nex:s a ex:C ; ex:p ex:o1, x:o2 ; .",
			[][3]node{
				{iri(ex + "s"), iri(rdfType), iri(ex + "C")},
				{iri(ex + "s"), iri(ex + "p"), iri(ex + "o1")},
				{iri(ex + "s"), iri(ex + "p"), iri("http://x.test/o2")},
			},
		},
		"base resolves relative IRIs": {
			"@base <http://ex.test/dir/> .\n<s> <p> <../o> .",
			[][3]node{{iri(ex + "dir/s"), iri(ex + "dir/p"), iri(ex + "o")}},
		},
		"strings and escapes": {
			`@prefix ex: <http://ex.test/> .
ex:s ex:p "a\tb\u00e9\"" , 'single' , """long "quoted" ""text""" , '''x
y''' , ""@en-GB , "1"^^ex:int , "2"^^<http://ex.test/t> .`,
			[][3]node{
				{iri(ex + "s"), iri(ex + "p"), lit("a\tb\u00e9\"", "", "")},
				{iri(ex + "s"), iri(ex + "p"), lit("single", "", "")},
				{iri(ex + "s"), iri(ex + "p"), lit(`long "quoted" ""text`, "", "")},
				{iri(ex + "s"), iri(ex + "p"), lit("x\ny", "", "")},
				{iri(ex + "s"), iri(ex + "p"), lit("", "en-gb", "")},
				{iri(ex + "s"), iri(ex + "p"), lit("1", "", ex+"int")},
				{iri(ex + "s"), iri(ex + "p"), lit("2", "", ex+"t")},
			},
		},
		"numbers and booleans": {
			"@prefix : <http://ex.test/> .\n:s :p 5, -1.5, 1e3, .5, true, false.",
			[][3]node{
				{iri(ex + "s"), iri(ex + "p"), lit("5", "", xsdNS+"integer")},
				{iri(ex + "s"), iri(ex + "p"), lit("-1.5", "", xsdNS+"decimal")},
				{iri(ex + "s"), iri(ex + "p"), lit("1e3", "", xsdNS+"double")},
				{iri(ex + "s"), iri(ex + "p"), lit(".5", "", xsdNS+"decimal")},
				{iri(ex + "s"), iri(ex + "p"), lit("true", "", xsdNS+"boolean")},
				{iri(ex + "s"), iri(ex + "p"), lit("false", "", xsdNS+"boolean")},
			},
		},
		"local names with dots, escapes and a trailing dot": {
			"@prefix ex: <http://ex.test/> .\nex:a.b ex:p ex:c\\-d, ex:e%20f, ex:g.",
			[][3]node{
				{iri(ex + "a.b"), iri(ex + "p"), iri(ex + "c-d")},
				{iri(ex + "a.b"), iri(ex + "p"), iri(ex + "e%20f")},
				{iri(ex + "a.b"), iri(ex + "p"), iri(ex + "g")},
			},
		},
		"blank nodes and collections": {
			"@prefix ex: <http://ex.test/> .\n_:x ex:p [ ex:q 1 ] .\n[ ex:r ex:o ] .\nex:s ex:list ( ex:a ) .",
			[][3]node{
				{node{kind: nodeBlank, value: "_:b1"}, iri(ex + "q"), lit("1", "", xsdNS+"integer")},
				{node{kind: nodeBlank, value: "_:lx"}, iri(ex + "p"), node{kind: nodeBlank, value: "_:b1"}},
				{node{kind: nodeBlank, value: "_:b2"}, iri(ex + "r"), iri(ex + "o")},
				{node{kind: nodeBlank, value: "_:b3"}, iri(rdfFirst), iri(ex + "a")},
				{node{kind: nodeBlank, value: "_:b3"}, iri(rdfRest), iri(rdfNil)},
				{iri(ex + "s"), iri(ex + "list"), node{kind: nodeBlank, value: "_:b3"}},
			},
		},
		"N-Triples and comments": {
			"# a comment\n<http://ex.test/s> <http://ex.test/p> \"o\" . # another\n",
			[][3]node{{iri(ex + "s"), iri(ex + "p"), lit("o", "", "")}},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, statements(t, tc.src))
		})
	}
}

func TestTurtleLines(t *testing.T) {
	triples, err := parseTurtle([]byte("@prefix ex: <http://ex.test/> .\n\nex:a ex:p ex:b ;\n  ex:q ex:c .\nex:d ex:p ex:e ."), "")
	require.NoError(t, err)
	require.Len(t, triples, 3)
	assert.Equal(t, []int{3, 3, 5}, []int{triples[0].line, triples[1].line, triples[2].line})
}

func TestTurtleErrors(t *testing.T) {
	cases := map[string]string{
		"undeclared prefix":       "ex:a ex:b ex:c .",
		"missing dot":             "<http://a> <http://b> <http://c>",
		"unterminated string":     "<http://a> <http://b> \"abc",
		"line break in a string":  "<http://a> <http://b> \"a\nb\" .",
		"bad escape":              "<http://a> <http://b> \"\\q\" .",
		"space in an IRI":         "<http://a b> <http://b> <http://c> .",
		"unknown directive":       "@import <http://a> .",
		"not UTF-8":               "<http://a> <http://b> \"\xff\" .",
		"literal as a predicate":  "<http://a> \"b\" <http://c> .",
		"bad number":              "<http://a> <http://b> 1e .",
		"invalid unicode escape":  "<http://a> <http://b> \"\\uZZZZ\" .",
		"empty language tag":      "<http://a> <http://b> \"x\"@ .",
		"unclosed property list":  "<http://a> <http://b> [ <http://c> <http://d> .",
		"empty blank node label":  "_: <http://b> <http://c> .",
		"invalid local escape":    "@prefix ex: <http://ex.test/> .\nex:a\\q ex:b ex:c .",
		"truncated percent":       "@prefix ex: <http://ex.test/> .\nex:a%2 ex:b ex:c .",
		"unexpected end of input": "<http://a> <http://b>",
	}
	for name, src := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := parseTurtle([]byte(src), "")
			assert.Error(t, err)
		})
	}

	_, err := parseTurtle([]byte("@prefix ex: <http://ex.test/> .\n\nex:a ex:b \"x\" ;\n  ex:c ex:d\n  ex:e ex:f ."), "")
	assert.EqualError(t, err, "line 5: expected '.', found 'e'")
}
