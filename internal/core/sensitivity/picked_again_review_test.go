package sensitivity

import (
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/rs/zerolog"
	"github.com/stretchr/testify/assert"
)

const parcelsOf = "mrn://asset/table/%/depots.public.parcels"

func parcelsIn(provider string, change func(*Asset)) Asset {
	a := Asset{MRN: strings.Replace(parcelsOf, "%", provider, 1), Name: "parcels", Columns: []Column{
		{Name: "id", Type: "integer"}, {Name: "town", Type: "text"}, {Name: "state", Type: "text"}, {Name: "receiver", Type: "text"}, {Name: "receiver note", Type: "text"}, {Name: "sent_on", Type: "date"}, {Name: "vip", Type: "boolean"},
	}}
	if change != nil {
		change(&a)
	}
	return a
}

func mark(column, label string) func(*Asset) {
	return func(a *Asset) {
		a.Columns = slices.Clone(a.Columns)
		a.Columns[slices.IndexFunc(a.Columns, func(c Column) bool { return c.Name == column })].Labels = []string{label}
	}
}

// markings are the ways a table can hold something sensitive.
var markings = map[string]func(*Asset){
	"a tag":                 func(a *Asset) { a.Tags = []string{"pii"} },
	"a term":                func(a *Asset) { a.Terms = []string{"Confidential"} },
	"a description":         func(a *Asset) { a.Description = "Holds personal data" },
	"a column":              mark("receiver", "pii"),
	"a column with a blank": mark("receiver note", "pii"),
	"a mark by a person":    func(a *Asset) { a.Marked = []Column{{Name: "receiver", Labels: []string{"pii"}}} },
	"a column said to be so": func(a *Asset) {
		a.Columns = append(slices.Clone(a.Columns), Column{Name: "extra", Description: "The email of the receiver"})
	},
	"a column by its name": func(a *Asset) { a.Columns = append(slices.Clone(a.Columns), Column{Name: "phone"}) },
}

var unreadable = []string{
	`town <> ''''`, `town = '''s-Hertogenbosch'`, `town = 'Levi'''`, `town IN ('a', '''', 'b')`, `'''' = '''' AND receiver = 'Ana Ruiz'`,
	`parcels::text LIKE '%Ana Ruiz%' AND town <> ''''`, `town = 'O\'Fallon'`, `town LIKE 'a\_b'`, `town = """x"""`, `town = "x""y"`, "town = `x``y`", `town = 'open`, `town = "open`,
	`town = $q$x$q$`, `town = $1`, `town = @p`, `town = :p`, `town = ?`, `town = {{ x }}`, `town[1] = 'x'`, `[town] = 'x'`, `town = E'x'`, `town = N'x'`, `town = U&'x'`, `town = q'[x]'`, `town = _utf8'x'`, `town = r'x'`, `town = x'41'`, `id = 1e5`, `id = 0x41`, `id = 1_000`,
	`town ~ 'x'`, `town ~* 'x'`, `id & 1 = 1`, `id | 1 = 1`, `id ^ 1 = 1`, `town = 'x' # y`, `town = 'x' /* y */`, `town = 'x' /*! OR receiver = 'Ana' */`, `town = 'x' --y`, "town = 'x' -- a\x0bb", "town = 'x' -- a\rAND receiver = 'Ana'", "town\u00a0= 'x'", "town = 'x' \u2028", "town = \u2018x\u2019", "tow\u200bn = 'x'", "\ufefftown = 'x'", "town = 'x' \x00",
	`größe = 1`, `"größe"."x" = 1`, `"e` + "\u0301" + `tat" = 1`, `データ = 1`, `data->>'x' = 'y' AND data #>> '{a}' = 'b'`,
}

func TestReviewWhateverCannotBeReadIsHeldWhereSomethingIsMarked(t *testing.T) {
	towns := Asset{MRN: "mrn://asset/table/postgresql/depots.public.towns", Name: "towns", Columns: []Column{{Name: "town"}, {Name: "x"}}}
	for _, provider := range []string{"postgresql", "mysql", "clickhouse", "bigquery", "snowflake", "sql-server", "trino", "duckdb", "oracle"} {
		for _, where := range unreadable {
			for _, s := range []string{"SELECT count(*) FROM parcels WHERE " + where, "SELECT town, count(*) FROM parcels WHERE " + where + " GROUP BY town", "SELECT count(*) FROM parcels JOIN towns USING (town) WHERE " + where} {
				assert.Empty(t, PickedBy(s, []Asset{parcelsIn(provider, nil), towns}), "%s: %q", provider, s)
				for how, m := range markings {
					assert.NotEmpty(t, PickedBy(s, []Asset{towns, parcelsIn(provider, m)}), "%s, %s: %q", provider, how, s)
				}
			}
		}
	}
}

// pickedBefore is PickedBy as it was at a400611c2 for a statement it cannot read.
func pickedBefore(statement string, assets []Asset) string {
	plain, _ := withoutComments(statement)
	if _, _, ok := strictTokens(plain); ok {
		if plain != "" {
			return PickedBy(statement, assets)
		}
		return ""
	}
	for _, a := range assets {
		if on := pickedOf(a, identifier.FindAllString(strings.ToLower(statement), -1), true); on != "" {
			return on
		}
	}
	return ""
}

// Whatever was held before is held now, and of the clean statements only those with three quotes in a row are held anew. REVIEW_ROUNDS sets how many statements it tries, 100,000 in a review.
func TestReviewWhatIsHeldAnew(t *testing.T) {
	bits := strings.Fields(`'' ''' '''' 'x' 'x''y' '''x' 'x''' = <> AND OR ( ) :: text town receiver id parcels p . * , count(*) lower( ) IN LIKE NOT NULL IS 1 HAVING ORDER BY GROUP LIMIT -- \ " ` + "`" + ` # $ [ ] /* */ "town" "receiver note" sent_on '2026-12-01' //`)
	level := zerolog.GlobalLevel()
	zerolog.SetGlobalLevel(zerolog.Disabled)
	t.Cleanup(func() { zerolog.SetGlobalLevel(level) })
	random := rand.New(rand.NewPCG(24, 12)) //nolint:gosec // G404: the same ones every time
	clean, anew, bad := 0, 0, 0
	rounds, _ := strconv.Atoi(os.Getenv("REVIEW_ROUNDS"))
	for range max(rounds, 12_000) {
		toks := []string{}
		for range 1 + random.IntN(7) {
			toks = append(toks, bits[random.IntN(len(bits))])
		}
		s := "SELECT count(*) FROM parcels p WHERE town = 'x' AND " + strings.Join(toks, " ")
		for how, m := range markings {
			a := parcelsIn("postgresql", m)
			before, now := pickedBefore(s, []Asset{a}), PickedBy(s, []Asset{a})
			if before != "" && now == "" {
				bad++
				t.Errorf("held no longer (%s): %s", how, s)
			}
			if NewClassifier(fakeCatalog{assets: map[string]Asset{a.MRN: a}}).Classify(t.Context(), rows(s, []string{"count"}, a.MRN)).Class != Clean {
				continue
			}
			clean++
			if before == "" && now != "" {
				anew++
				if !strings.Contains(s, "'''") {
					bad++
					t.Errorf("held anew (%s): %s", how, s)
				}
			}
		}
		if bad > 10 {
			break
		}
	}
	t.Logf("%d clean, %d of them held anew", clean, anew)
}

// TestReviewReadableStatements says of each way to pick rows by a person whether a link is held for it, in a table with a marked column and in one marked as a whole.
func TestReviewReadableStatements(t *testing.T) {
	for _, c := range []struct{ name, statement string }{
		{"by the column", `SELECT count(*) FROM parcels WHERE receiver = 'Ana Ruiz'`},
		{"a cast", `SELECT count(*) FROM parcels WHERE CAST(receiver AS varchar(20)) = 'Ana Ruiz'`},
		{"a cast by colons", `SELECT count(*) FROM parcels WHERE receiver::varchar = 'Ana Ruiz'`},
		{"functions", `SELECT count(*) FROM parcels WHERE left(trim(upper(receiver)), 3) = 'ANA'`},
		{"a function named like the column", `SELECT count(*) FROM parcels p WHERE receiver(p) = 'Ana Ruiz'`},
		{"in brackets", `SELECT count(*) FROM parcels WHERE ((receiver)) = ('Ana Ruiz')`},
		{"a field of the row", `SELECT count(*) FROM parcels WHERE (parcels).receiver = 'Ana Ruiz'`},
		{"in capitals", `SELECT count(*) FROM PARCELS WHERE RECEIVER = 'Ana Ruiz'`},
		{"with its schema", `SELECT count(*) FROM public.parcels WHERE public.parcels.receiver = 'Ana Ruiz'`},
		{"coalesce", `SELECT count(*) FROM parcels WHERE coalesce(receiver, '') = 'Ana Ruiz'`},
		{"position", `SELECT count(*) FROM parcels WHERE position('Ana' IN receiver) > 0`},
		{"is null compared", `SELECT count(*) FROM parcels WHERE (receiver IS NOT NULL) = (receiver = 'Ana Ruiz')`},
		{"having", `SELECT count(*) FROM parcels HAVING max(receiver) = 'Ana Ruiz'`},
		{"having a list", `SELECT town, count(*) FROM parcels GROUP BY town HAVING string_agg(receiver, ',') LIKE '%Ana Ruiz%'`},
		{"having a count", `SELECT town, count(*) FROM parcels GROUP BY town HAVING count(CASE WHEN receiver = 'Ana Ruiz' THEN 1 END) > 0`},
		{"order by a count and limit", `SELECT town, count(*) FROM parcels GROUP BY town ORDER BY count(CASE WHEN receiver = 'Ana Ruiz' THEN 1 END) DESC LIMIT 1`},
		{"a join on the value", `SELECT count(*) FROM parcels p JOIN parcels q ON q.id = p.id AND q.receiver = 'Ana Ruiz'`},
		{"a join on a cast", `SELECT count(*) FROM parcels p JOIN parcels q ON p.receiver::text = q.receiver::text WHERE q.id = 1618`},
		{"a join and one row", `SELECT count(*) FROM parcels p JOIN parcels q ON p.receiver = q.receiver WHERE q.id = 1618`},
		{"a join and one row by HAVING", `SELECT count(*) FROM parcels p JOIN parcels q ON p.receiver = q.receiver HAVING max(q.id) = 1618`},
		{"a join and a group", `SELECT q.id, count(*) FROM parcels p JOIN parcels q ON p.receiver = q.receiver GROUP BY q.id`},
		{"a join and a group and limit", `SELECT q.id, count(*) AS n FROM parcels p JOIN parcels q ON p.receiver = q.receiver GROUP BY q.id ORDER BY n DESC LIMIT 1`},
		{"a join by USING and a group", `SELECT q.id, count(*) FROM parcels p JOIN parcels q USING (receiver) GROUP BY q.id`},
		{"a subquery", `SELECT count(*) FROM parcels WHERE receiver IN (SELECT receiver FROM parcels WHERE id = 1618)`},
		{"a subquery of the whole row", `SELECT count(*) FROM parcels p WHERE EXISTS (SELECT 1 FROM parcels q WHERE q.id = 1 AND p::text = q::text)`},
		{"the row", `SELECT count(*) FROM parcels WHERE parcels::text LIKE '%Ana Ruiz%'`},
		{"the row by an alias", `SELECT count(*) FROM parcels p WHERE p::text LIKE '%Ana Ruiz%'`},
		{"the row in a function", `SELECT count(*) FROM parcels p WHERE row_to_json(p)::text LIKE '%Ana Ruiz%'`},
		{"the row after a dot", `SELECT count(*) FROM parcels p WHERE p.row_to_json::text LIKE '%Ana Ruiz%'`},
		{"the row by an alias of a column in capitals", `SELECT count(*) FROM parcels "Town" WHERE "Town"::text LIKE '%Ana Ruiz%'`},
		{"the row by an alias of a day", `SELECT count(*) FROM parcels today WHERE today::text LIKE '%Ana Ruiz%'`},
		{"the row by an alias of a word", `SELECT count(*) FROM parcels escape WHERE escape::text LIKE '%Ana Ruiz%'`},
		{"the row in HAVING", `SELECT count(*) FROM parcels p HAVING string_agg(p::text, ',') LIKE '%Ana Ruiz%'`},
		{"the row in a count", `SELECT count(CASE WHEN p::text LIKE '%Ana Ruiz%' THEN 1 END) FROM parcels p`},
		{"the row in ORDER BY", `SELECT town, count(*) FROM parcels p GROUP BY town ORDER BY count(CASE WHEN p::text LIKE '%Ana Ruiz%' THEN 1 END) DESC LIMIT 1`},
		{"a column that is not catalogued", `SELECT count(*) FROM parcels WHERE receiver_name = 'Ana Ruiz'`},
		{"one that is not, after a dot", `SELECT count(*) FROM parcels p WHERE p.receiver_name = 'Ana Ruiz'`},
	} {
		for _, how := range []string{"a column", "a mark by a person", "a tag"} {
			a := parcelsIn("postgresql", markings[how])
			class := NewClassifier(fakeCatalog{assets: map[string]Asset{a.MRN: a}}).Classify(t.Context(), rows(c.statement, make([]string, 1+strings.Count(strings.Split(c.statement, " FROM ")[0], ", count(")), a.MRN)).Class
			by := PickedBy(c.statement, []Asset{a})
			verdict := "held"
			if class == Clean && by == "" {
				verdict = "LINK"
			}
			t.Logf("%s | %-45s | %-18s | class %s, picked by %q", verdict, c.name, how, class, by)
		}
	}
}

// What is not marked at all is as free as before, read or not.
func TestReviewNothingMarkedIsNothingHeld(t *testing.T) {
	a := parcelsIn("postgresql", nil)
	for _, s := range slices.Concat(unreadable, []string{`town = 'Leeds'`, `sent_on >= '2026-12-01'`, `lower(town) LIKE 'l%'`, `parcels::text LIKE '%x%'`, `receiver = 'Ana Ruiz'`}) {
		assert.Empty(t, PickedBy("SELECT town, count(*) FROM parcels WHERE "+s+" GROUP BY town ORDER BY 2 DESC LIMIT 10", []Asset{a}), s)
	}
}
