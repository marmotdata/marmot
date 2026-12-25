package cockroachdb

import (
	"math/rand/v2"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

// written is what a statement comes to: its words with one blank between them, names in quotes as <name> and strings as ”.
func written(x sqlSyntax, statement string) string {
	words, err := x.read(statement)
	if err != nil {
		return err.Error()
	}
	var out []string
	for _, w := range words {
		switch w.kind {
		case kindName:
			out = append(out, "<"+w.text+">")
		case kindText:
			out = append(out, "''")
		default:
			out = append(out, w.text)
		}
	}
	return strings.Join(out, " ")
}

func TestSyntaxRead(t *testing.T) {
	plain := sqlSyntax{lineComments: []string{"--"}, names: `"`, texts: `'`, flat: true}
	with := func(change func(*sqlSyntax)) sqlSyntax {
		x := plain
		change(&x)
		return x
	}
	unsure, open, comment := errUnsure.Error(), errOpen.Error(), errComment.Error()
	for _, c := range []struct {
		x               sqlSyntax
		statement, want string
	}{
		{plain, "SELECT\va.\"B \"\"c\"\"\",'it''s'--x\nFROM/**/t;", `select a . <b "c"> , '' from t ;`},
		{plain, "1.5INTO 1e5into .5E-3into 0x1F into 1_000into 7into 1.into", "1.5 into 1e5 into . 5E-3 into 0x1F into 1_000 into 7 into 1. into"},
		{plain, "ıNſERT K straﬀe a\u00a0b\u2003c\u200bd", "insert k straffe a b c d"},
		{plain, "a$$b größe Tür", "a$$b grösse tür"},
		{plain, "1e--x", unsure}, {plain, "1$a$", unsure}, {plain, "0x1DROP", unsure}, {plain, "1e$a$", unsure}, {plain, "a \xff", unsure},
		{plain, "'a", open}, {plain, `"a`, open}, {plain, "/* a", open}, {plain, "-- a", ""},
		{plain, "a -- b\rc\n", comment}, {plain, "a -- b\r\nc", "a c"}, {plain, "a -- b\u2028c", comment},
		{plain, "/* /* */ a */", "a * /"}, {plain, "/*+ a('*/') */ b", comment}, {plain, "/*+ a(b) */ c", "c"},
		{plain, `'a\' b '`, open}, {plain, "$$a$$", "$ $ a$$"},
		{with(func(x *sqlSyntax) { x.returnEnds = true }), "a -- b\rc\n", "a c"},
		{with(func(x *sqlSyntax) { x.lineGoesOn = true }), "a -- b\\\nc", comment},
		{with(func(x *sqlSyntax) { x.flat = false }), "/* /* */ a */", comment}, {with(func(x *sqlSyntax) { x.flat = false }), "/* see /data/*.csv */ a", "a"},
		{with(func(x *sqlSyntax) { x.flat = false }), "/***/ a /**/", comment}, {with(func(x *sqlSyntax) { x.flat = false }), "/***/ a", "a"},
		{with(func(x *sqlSyntax) { x.flat = false }), "/* b /*/ a */", comment},
		{with(func(x *sqlSyntax) { x.flat = false }), "/*+ a(b, 3) */ /**/ /* it's **/ a", "a"},
		{with(func(x *sqlSyntax) { x.nests = true }), "/* /* */ a */ b", "b"}, {with(func(x *sqlSyntax) { x.nests = true }), "/* a /*/ b */ c */ d", "d"},
		{with(func(x *sqlSyntax) { x.nests = true }), "/* /* */ a", open},
		{with(func(x *sqlSyntax) { x.dashNeedsBlank = true }), "1--1 -- a", "1 - - 1"},
		{with(func(x *sqlSyntax) { x.escapes = `'` }), `'a\' b ' c`, "'' c"},
		{with(func(x *sqlSyntax) { x.unsure = `'` }), `'\d' a`, "'' a"},
		{with(func(x *sqlSyntax) { x.unsure = `'` }), `'a\' b '`, unsure},
		{with(func(x *sqlSyntax) { x.escapes = `'"` }), `"a\x62"`, unsure},
		{with(func(x *sqlSyntax) { x.escapesAfter = []string{"e"} }), `E'a\' b ' c, 'a\'`, "e '' c , ''"},
		{with(func(x *sqlSyntax) { x.escapesAfter = []string{"e"} }), "E'a'\n'b\\' c'", errTwoStrings.Error()},
		{with(func(x *sqlSyntax) { x.escapes, x.rawAfter = `'`, []string{"r"} }), `r'\d' 'a\''`, "r '' ''"},
		{with(func(x *sqlSyntax) { x.escapes, x.rawAfter = `'`, []string{"r"} }), `r'\' a`, unsure},
		{with(func(x *sqlSyntax) { x.triple = true }), `'''a ' b''' c`, "'' c"},
		{with(func(x *sqlSyntax) { x.tags = true }), "$a$ ' $$ $a$ a $$'$$ b$$c$$ $1", "'' a '' b$$c$$ $ 1"},
		{with(func(x *sqlSyntax) { x.tags = true }), "$1$ a $1$", unsure},
		{with(func(x *sqlSyntax) { x.tags = true }), "1,\u00a0$$ ' $$", unsure}, {with(func(x *sqlSyntax) { x.tags = true }), "$é$ a $é$", unsure}, {with(func(x *sqlSyntax) { x.tags = true }), "$a\u00a0$ ' $a\u00a0$", unsure},
		{with(func(x *sqlSyntax) { x.escapesAfter = []string{"e"} }), "1,\u00a0e'a\\' b '", unsure}, {with(func(x *sqlSyntax) { x.escapesAfter = []string{"e"} }), "1,\u00a0'a' b", "1 , '' b"},
		{plain, "/*+ a(b\\) */ c", comment}, {plain, "/*+ a('b-c/d' \"E\" `f`)*/ c", "c"}, {plain, "/*+ a(b=-1) */ c", "c"}, {plain, "/*+ a -- b */ c", comment}, {plain, "/*+ a /*/ c", comment}, {plain, "/*+ it's */ c", comment},
		{plain, `/*+ a("b'c", 'd"e') */ c`, comment}, {plain, `/*+ a('b\', 'c') */ d`, comment}, {plain, "/*+ a('b' '*/' ) */ c", comment}, {plain, "/*+ a /'b'* c */ d", "d"},
		{with(func(x *sqlSyntax) { x.brackets = true }), "a#q'q' b '", unsure}, {with(func(x *sqlSyntax) { x.brackets = true }), "a# q'(b)'", "a # q ''"},
		{with(func(x *sqlSyntax) { x.dollars = true }), "$$'$$ a$$ $b$", "'' a$$ $ b$"},
		{with(func(x *sqlSyntax) { x.brackets = true }), "1q'[']'", unsure}, {with(func(x *sqlSyntax) { x.escapesAfter = []string{"e"} }), "1e'a'", unsure},
		{with(func(x *sqlSyntax) { x.brackets = true }), "q'(a", open},
		{with(func(x *sqlSyntax) { x.brackets = true }), "q'[a']' b nq'!it's!' q'éaé'", "q '' b nq '' q ''"},
		{with(func(x *sqlSyntax) { x.curly = true }), "‘it's’ “A b”", "'' <a b>"},
		{with(func(x *sqlSyntax) { x.refused = []string{"/*!"} }), "a /*! b */", unsure},
		{with(func(x *sqlSyntax) { x.names = `"[` }), "[a]]b] [c]", "<a]b> <c>"},
		{with(func(x *sqlSyntax) { x.escapes, x.rawAfter = `'`, []string{"r"} }), `$a$r'\' a`, unsure}, {with(func(x *sqlSyntax) { x.escapes, x.rawAfter = `'`, []string{"r"} }), `ér'a'`, unsure},
		{with(func(x *sqlSyntax) { x.dollars = true }), "é$$--$$", unsure}, {with(func(x *sqlSyntax) { x.tags = true }), "é$a$ a$b", unsure},
		{plain, `U&"\0061"`, unsure}, {plain, `a & "b"`, "a & <b>"},
	} {
		assert.Equal(t, c.want, written(c.x, c.statement), c.statement)
	}
}

func TestWordsAreFoundWhereverTheyStand(t *testing.T) {
	read := func(statement string) sqlWords {
		words, err := sqlSyntax{lineComments: []string{"--"}, names: `"`, texts: `'`, flat: true}.read(statement)
		assert.NoError(t, err, statement)
		return words
	}
	words := read(`((Select 1.5DELETE, 1xINTO /* a */ OUTFILE, a . "B c" (1), "drop", x\Nset`)
	assert.True(t, words.first().is("select"))
	assert.True(t, words.has("into", "outfile"))
	assert.False(t, words.has("outfile", "into"))
	assert.Equal(t, "delete", words.uses(map[string]bool{"delete": true}))
	assert.Equal(t, "nset", words.uses(map[string]bool{"set": true}))
	assert.Empty(t, words.uses(map[string]bool{"drop": true}))
	assert.True(t, words.called(func(name string) bool { return name == "b c" }))
	assert.False(t, words.called(func(name string) bool { return name == "a" }))
	assert.Len(t, words.calls(), 1)
	assert.Len(t, words.calls()[0], 2)
	for statement, want := range map[string]bool{"a": true, "a;": true, "a; -- b": true, "a;b": false, "a;;": true, "a; /* b */ ;": true, "a;;b": false, "a;;b;": false} {
		end, single := read(statement).single()
		assert.Equal(t, want, single, statement)
		assert.Equal(t, 1, end, statement)
	}
	assert.False(t, read("ſum(1)")[0].exact)
	assert.False(t, read("x\u00a0lower(1)")[1].exact)
	assert.True(t, read("x \tlower(1)")[1].exact)
	long := strings.Repeat("1"+strings.Repeat("a", 1<<20)+"(", 1)
	assert.True(t, read(long).called(func(string) bool { return false }))
}

// variations is how many ways each plugin's refused statements are written in all.
const variations = 100_000

// refusesEveryVariation writes the statements, which must all be refused, in many ways that mean the same to the engine. The words of a statement are parted by one blank. One in braces is a function's name, which may stand in quotes, and # is any number.
func refusesEveryVariation(t *testing.T, x sqlSyntax, refused func(string) bool, statements ...string) {
	t.Helper()
	rng := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // G404: the same variations every time
	missed, read := 0, 0
	for i := range variations {
		s := variation(rng, x, statements[i%len(statements)])
		if _, err := x.read(s); err == nil {
			read++
		}
		if !refused(s) {
			if missed++; missed <= 5 {
				t.Errorf("not refused: %q", s)
			}
		}
	}
	assert.Zero(t, missed, "of %d", variations)
	// One that cannot be read is refused for that alone, which says nothing of the check
	assert.Greater(t, read, variations*2/3)
}

func variation(rng *rand.Rand, x sqlSyntax, statement string) string {
	pick := func(of ...string) string { return of[rng.IntN(len(of))] }
	apart := func() string {
		// What a comment holds, which must not matter
		inside := pick("", "it's", `"`, "`", "$$", "[", "//", "#", ";", "a", `\'`, "é")
		block := "/*" + inside + "*/"
		if x.nests {
			block = pick(block, "/* /* */"+inside+"*/", "/*/**/"+inside+"*/")
		}
		if x.flat {
			block = pick(block, "/* /* "+inside+"*/", "/***/")
		}
		line := pick(x.lineComments...) + " " + inside + "\n"
		return pick(" ", "\t", "\n", "\r\n", "\v", "\f", "\r", "\u00a0", "\u2000", "\u2003", "\u202f", "\u205f", "\u3000", "  ", block, line, block+line)
	}
	letters := func(word string) string {
		var b strings.Builder
		for _, r := range word {
			c := string(r)
			switch rng.IntN(12) {
			case 0, 1, 2, 3:
				c = strings.ToUpper(c)
			case 4:
				switch c {
				case "i":
					c = "ı"
				case "s":
					c = "ſ"
				case "k":
					c = "K"
				}
			}
			b.WriteString(c)
		}
		return b.String()
	}
	var b strings.Builder
	before := ""
	for i, word := range strings.Split(statement, " ") {
		wordy := func(s string) bool { return s != "" && (wordRune(rune(s[len(s)-1])) || s[len(s)-1] >= 0x80) }
		name, isFunction := strings.CutPrefix(word, "{")
		name = strings.TrimSuffix(name, "}")
		out := ""
		switch {
		case isFunction && x.names != "" && rng.IntN(3) == 0:
			quote := x.names[rng.IntN(len(x.names)):][:1]
			out = quote + name + strings.Replace(quote, "[", "]", 1)
		case word == "#":
			out = pick("1", "1.5", "2.5E3", "1e5", "7.", "0x1F", "1_000", "3e-2")
		case word[0] >= 'a' && word[0] <= 'z' || isFunction:
			out = letters(name)
		default:
			out = word
		}
		number := before != "" && before[0] >= '0' && before[0] <= '9'
		switch {
		case i == 0:
			b.WriteString(pick("", apart()))
		case number && wordy(out) && (strings.HasPrefix(before, "0x") || out[0] >= '0' && out[0] <= '9'):
			b.WriteString(apart())
		case number || !wordy(before) || !(out[0] >= 'a' && out[0] <= 'z' || out[0] >= 'A' && out[0] <= 'Z' || out[0] >= '0' && out[0] <= '9' || out[0] >= 0x80 || out[0] == '$'):
			// They can stand right next to each other
			if rng.IntN(2) == 0 {
				b.WriteString(apart())
			}
		default:
			b.WriteString(apart())
		}
		b.WriteString(out)
		before = out
	}
	return b.String()
}

// everyday are statements that people write, which no check may refuse.
var everyday = []string{
	"SELECT 1", "select * from orders;", "SELECT * FROM orders LIMIT 10 ;\n", "(SELECT id FROM orders)", "-- the latest orders\nSELECT * FROM orders", "/* it's the total */ SELECT count(*) FROM orders",
	"SELECT id, total FROM shop.orders WHERE status = 'it''s late' AND total >= 1.5e3 -- don't ask", "SELECT o.id, c.name FROM orders o JOIN customers AS c ON c.id = o.customer_id LEFT JOIN items i USING (order_id)",
	"SELECT status, COUNT(DISTINCT customer_id) AS buyers, SUM(total) FROM orders GROUP BY status HAVING COUNT(*) > 5 ORDER BY 2 DESC, 1", "WITH recent (id, total) AS (SELECT id, total FROM orders WHERE id > 5), top AS (SELECT * FROM recent) SELECT * FROM top UNION ALL SELECT * FROM recent",
	"SELECT CASE WHEN total > 100 THEN 'high (100+)' WHEN total IS NULL THEN '' ELSE 'low; or none' END AS size FROM orders", "SELECT * FROM orders WHERE created_at BETWEEN '2026-01-01' AND '2026-12-31' AND note NOT LIKE '%insert into%'",
	"SELECT * FROM (SELECT id, ROW_NUMBER() OVER (PARTITION BY customer_id ORDER BY created_at DESC) AS n FROM orders) AS t WHERE n = 1", "SELECT deleted, updated_at, created_by, call_count, setting, dropped, use_count, copy_id FROM events",
	"SELECT 10 - 2 - 1, 5*3/2, -1, 10%3, (1+2)*3 FROM orders WHERE id IN (1,2,3) AND EXISTS (SELECT 1 FROM items WHERE items.order_id = orders.id)",
	"SELECT\r\n\tid,\r\n\ttotal -- the sum\r\nFROM orders\r\nWHERE total > 0", "SELECT CAST(total AS DECIMAL(10,2)), COALESCE(note, 'n/a'), LOWER(TRIM(name)) FROM orders", "SELECT 'https://example.com/a?b=c#d', 'a -- b', 'Müller' FROM straße",
	"SELECT AVG(total) FROM orders WHERE 1=1 AND id<>3 OR id!=4", "SELECT EXTRACT(YEAR FROM created_at) AS y FROM orders GROUP BY EXTRACT(YEAR FROM created_at)",
}

func refusesNothingEveryday(t *testing.T, refused func(string) bool, more ...string) {
	t.Helper()
	for _, s := range append(everyday, more...) {
		assert.False(t, refused(s), s)
	}
}
