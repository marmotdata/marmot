package sensitivity

import (
	"math/rand/v2"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/rs/zerolog"
)

// spoken is how a dialect reads comments, strings and names, written from its own source or documentation and apart from Marmot's readers.
type spoken struct {
	provider                                                                                     string
	dashSpace, slashes, hash, nests, crEnds, goesOn, hints, brackets, triples, dollar, dollarTag bool
	q, eStrings, curly                                                                           bool
	backslash                                                                                    string
	runs                                                                                         []string
}

var dialectsSpoken = []spoken{
	{provider: "postgresql", nests: true, crEnds: true, dollar: true, dollarTag: true, eStrings: true},
	{provider: "duckdb", nests: true, crEnds: true, dollar: true, dollarTag: true, eStrings: true},
	{provider: "redshift", nests: true, crEnds: true, dollar: true, dollarTag: true, backslash: "'"},
	{provider: "sql-server", nests: true, brackets: true},
	{provider: "databricks", nests: true, crEnds: true, goesOn: true, hints: true, backslash: `'"`},
	{provider: "mysql", dashSpace: true, hash: true, hints: true, backslash: `'"`, runs: []string{"!"}},
	{provider: "mariadb", dashSpace: true, hash: true, backslash: `'"`, runs: []string{"!", "M!"}},
	{provider: "clickhouse", nests: true, slashes: true, hash: true, dollar: true, dollarTag: true, curly: true, backslash: "'\"`"},
	{provider: "sqlite", brackets: true},
	{provider: "bigquery", triples: true, hash: true, backslash: "'\"`"},
	{provider: "snowflake", slashes: true, dollar: true, backslash: "'"},
	{provider: "dremio", slashes: true, crEnds: true, hints: true},
	{provider: "oracle", q: true},
	{provider: "trino", crEnds: true},
}

// numberAt is a number at its longest. Several dialects begin a word straight after one.
var numberAt = regexp.MustCompile(`^(?:0[xX][0-9a-fA-F]+|[0-9][0-9_]*(?:\.[0-9]*)?(?:[eE][+-]?[0-9]+)?[fFdDlL]?)`)

// words are those the dialect runs, in capitals, or false when something is left open, so that it runs none of it.
func (d spoken) words(s string) ([]string, bool) {
	var out []string
	hint := false
	for i := 0; i < len(s); {
		rest := s[i:]
		c := s[i]
		isWord := func(c byte) bool {
			return c == '_' || c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
		}
		// blank is one outside ASCII, which PostgreSQL and MySQL take for a letter
		blank := 0
		for _, b := range []string{"\u00a0", "\u2028", "\u3000"} {
			if strings.HasPrefix(rest, b) && (d.provider == "clickhouse" || (d.provider == "duckdb" || d.provider == "sql-server") && b != "\u2028") {
				blank = len(b)
			}
		}
		switch {
		case blank > 0:
			i += blank
		case strings.HasPrefix(rest, "--") && (!d.dashSpace || len(rest) == 2 || rest[2] <= ' '), d.slashes && strings.HasPrefix(rest, "//"), d.hash && c == '#':
			for i < len(s) && s[i] != '\n' && !(d.crEnds && s[i] == '\r') {
				if d.goesOn && strings.HasPrefix(s[i:], "\\\n") {
					i++
				}
				i++
			}
		case d.hints && strings.HasPrefix(rest, "/*+"):
			hint, i = true, i+3
		case hint && strings.HasPrefix(rest, "*/"):
			hint, i = false, i+2
		case strings.HasPrefix(rest, "/*") && slices.ContainsFunc(d.runs, func(r string) bool { return strings.HasPrefix(rest[2:], r) }):
			// What it holds is run, and its end is skipped
			i += 3
		case strings.HasPrefix(rest, "/*"):
			depth := 1
			for i += 2; depth > 0; {
				switch {
				case i >= len(s):
					return nil, false
				case strings.HasPrefix(s[i:], "*/"):
					depth, i = depth-1, i+2
				case d.nests && strings.HasPrefix(s[i:], "/*"):
					depth, i = depth+1, i+2
				default:
					i++
				}
			}
		case d.triples && (strings.HasPrefix(rest, "'''") || strings.HasPrefix(rest, `"""`)):
			j := i + 3
			for ; j < len(s) && !strings.HasPrefix(s[j:], rest[:3]); j++ {
				if s[j] == '\\' {
					j++
				}
			}
			if j >= len(s) {
				return nil, false
			}
			i = j + 3
		case d.q && (c == 'q' || c == 'Q') && len(rest) > 2 && rest[1] == '\'' && rest[2] > ' ' && (i == 0 || !isWord(s[i-1]) || (s[i-1]|0x20) == 'n' && (i == 1 || !isWord(s[i-2]))):
			end := rest[2:3]
			if at := strings.Index("[({<", end); at >= 0 {
				end = "])}>"[at : at+1]
			}
			j := strings.Index(rest[3:], end+"'")
			if j < 0 {
				return nil, false
			}
			i += 3 + j + 2
		case d.dollar && c == '$':
			j := 1
			for d.dollarTag && j < len(rest) && isWord(rest[j]) {
				j++
			}
			if j >= len(rest) || rest[j] != '$' || d.provider != "clickhouse" && j > 1 && rest[1] <= '9' {
				i++
				continue
			}
			tag := rest[:j+1]
			end := strings.Index(rest[len(tag):], tag)
			if end < 0 {
				return nil, false
			}
			i += len(tag) + end + len(tag)
		case d.curly && strings.HasPrefix(rest, "‘"):
			end := strings.Index(rest, "’")
			if end < 0 {
				return nil, false
			}
			i += end + len("’")
		case c == '\'' || c == '"' || c == '`' || d.brackets && c == '[':
			end := c
			if c == '[' {
				end = ']'
			}
			escapes := strings.IndexByte(d.backslash, c) >= 0 || d.eStrings && c == '\'' && i > 0 && (s[i-1]|0x20) == 'e' && (i == 1 || !isWord(s[i-2]))
			j := i + 1
			for ; j < len(s); j++ {
				if escapes && s[j] == '\\' {
					j++
				} else if s[j] == end {
					if j+1 < len(s) && s[j+1] == end && !(d.provider == "sqlite" && end == ']') {
						j++
						continue
					}
					break
				}
			}
			if j >= len(s) {
				return nil, false
			}
			// SQLite has no other use for a bracket
			if d.provider == "sqlite" && end == ']' && strings.HasPrefix(s[j+1:], "]") {
				return nil, false
			}
			i = j + 1
		case c >= '0' && c <= '9' && numberAt.MatchString(rest):
			i += len(numberAt.FindString(rest))
			// ClickHouse refuses a word there, and a string or a dollar after a number is SQL in none of them
			if i < len(s) && (d.provider == "clickhouse" && isWord(s[i]) || s[i] == '$') {
				return nil, false
			}
		case strings.HasPrefix(rest, `\N`) && (d.provider == "mysql" || d.provider == "mariadb"):
			// A number after it is no SQL
			if len(rest) > 2 && rest[2] >= '0' && rest[2] <= '9' {
				return nil, false
			}
			i += 2
		case isWord(c) || c >= 0x80 && !d.curly || c == '$' && (d.provider == "mysql" || d.provider == "mariadb"):
			j := i
			for j < len(s) && (isWord(s[j]) || s[j] == '$' && (c > '9' || c == '$') || s[j] >= 0x80 && !d.curly && !(d.provider == "duckdb" && strings.HasPrefix(s[j:], "\u00a0")) && !(d.provider == "sql-server" && (strings.HasPrefix(s[j:], "\u00a0") || strings.HasPrefix(s[j:], "\u3000")))) {
				j++
			}
			if !hint {
				out = append(out, strings.ToUpper(s[i:j]))
			}
			i = j
		default:
			i++
		}
	}
	return out, !hint
}

var piecesOfSQL = []string{"'", "'", "'", `"`, "`", "[", "]", "/*", "*/", "*/", "/*/", "/*+ a(", "/*!", "/*M!", "-- ", "-- ", "--", "//", "\n", "\n", "\r", `\`, "\\\n", "#", "'''", `"""`, "$$", "$1$", "$a$", "q'[", "]'", "nq'!", "q'", "!'", "E'", ", ", " 1 ", " x ", ") ", "‘", "’", "\u2028", "\u00a0", "\u3000", "\v", "a", "1", "2.5E3", "1.5", ".", "0x1f", "1_0", "e5", `\N`}

// somePieces puts together a statement of a few of the pieces, each of which may come several times.
func somePieces(r *rand.Rand, more string) string {
	var b strings.Builder
	few := make([]string, 2+r.IntN(4))
	for i := range few {
		few[i] = piecesOfSQL[r.IntN(len(piecesOfSQL))]
	}
	for range 4 + r.IntN(9) {
		if r.IntN(6) == 0 {
			b.WriteString(more)
		} else {
			b.WriteString(few[r.IntN(len(few))])
		}
	}
	return b.String()
}

// shortest keeps the shortest statement for each name.
type shortest map[string]string

func (m shortest) add(name, s string) {
	if old, ok := m[name]; !ok || len(s) < len(old) {
		m[name] = s
	}
}

// A clean result reads no marked column in the dialect of its table, and a table used as a value counts as read whole.
func TestReviewCleanInTheDialectOfTheTable(t *testing.T) {
	rounds, _ := strconv.Atoi(os.Getenv("REVIEW_ROUNDS"))
	level := zerolog.GlobalLevel()
	zerolog.SetGlobalLevel(zerolog.Disabled)
	defer zerolog.SetGlobalLevel(level)
	r := rand.New(rand.NewPCG(12, 24)) //nolint:gosec // G404: random statements for a test
	assets := map[string]Asset{}
	for _, d := range dialectsSpoken {
		mrn := "mrn://asset/table/" + d.provider + "/shop.main.orders"
		assets[mrn] = Asset{MRN: mrn, Name: "orders", Columns: []Column{{Name: "total"}, {Name: "town"}, {Name: "card", Labels: []string{"pii"}}}}
	}
	c := NewClassifier(fakeCatalog{assets: assets})
	clean, picked, found, whole := 0, 0, shortest{}, shortest{}
	for n := range max(rounds, 200_000) {
		d := dialectsSpoken[n%len(dialectsSpoken)]
		a := assets["mrn://asset/table/"+d.provider+"/shop.main.orders"]
		s, columns := "SELECT total FROM orders WHERE town = '"+somePieces(r, " card "), []string{"total"}
		if r.IntN(2) == 0 {
			s, columns = "SELECT count(*) AS n FROM orders WHERE town = '"+somePieces(r, " card "), []string{"n"}
		}
		words, ok := d.words(s)
		if ok && slices.Contains(words, "CARD") && c.Classify(t.Context(), rows(s, columns, a.MRN)).Class == Clean && PickedBy(s, []Asset{a}) == "" {
			found.add(d.provider, s)
		}
		if ok && n%40 == 0 && c.Classify(t.Context(), rows(s, columns, a.MRN)).Class == Clean {
			clean++
			if PickedBy(s, []Asset{a}) == "" {
				picked++
			}
		}
		s = "SELECT total " + somePieces(r, ", o") + " FROM orders o"
		if words, ok = d.words(s); ok && count(words, "O") > 1 && !strings.Contains(s, ".") && !readsWhole(s, a) {
			whole.add(d.provider, s)
		}
	}
	t.Logf("of one in forty %d clean, %d of them open to a link", clean, picked)
	for provider, s := range found {
		t.Errorf("%-11s reads the marked column: %q", provider, s)
	}
	for provider, s := range whole {
		t.Logf("%-11s reads the whole row, which readsWhole misses: %q", provider, s)
	}
}

func count(words []string, word string) int {
	n := 0
	for _, w := range words {
		if w == word {
			n++
		}
	}
	return n
}

// The forms that the check of reads misses, where a whole row or a marked column hides in what looks like a comment or a string.
func TestReviewHiddenFormsAreNeverClean(t *testing.T) {
	for name, form := range map[string][3]string{
		"databricks nested":    {"databricks", "/* a /*/ ', ' */ */", " -- '\n"},
		"postgresql nested":    {"postgresql", "/* a /*/ || ' */ */", " -- '\n"},
		"databricks backslash": {"databricks", "-- \\\n || '\n", " -- '\n"},
		"databricks hint":      {"databricks", "/*+ foo(' */ || ') */", " -- '\n"},
		"clickhouse dollars":   {"clickhouse", "||\u00a0$a$ ' $a$", " -- '\n"},
	} {
		a := Asset{MRN: "mrn://asset/table/" + form[0] + "/shop.main.orders", Name: "orders", Columns: []Column{{Name: "total"}, {Name: "town"}, {Name: "card", Labels: []string{"pii"}}}}
		c := NewClassifier(fakeCatalog{assets: map[string]Asset{a.MRN: a}})
		for _, more := range []string{", card", ", o", " || card"} {
			s := "SELECT town " + form[1] + more + form[2] + " FROM orders o"
			class, picked := c.Classify(t.Context(), rows(s, []string{"town", "x"}, a.MRN)).Class, PickedBy(s, []Asset{a})
			if class == Clean {
				t.Errorf("%s is clean: %q", name, s)
			}
			t.Logf("%-22s %-9v picked by %q, reads whole %v, columns read %d of 3: %q", name, class, picked, readsWhole(s, a), len(ColumnsRead(a, s, nil)), s)
		}
	}
}
