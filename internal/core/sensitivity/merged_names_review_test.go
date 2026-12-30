package sensitivity

import (
	"math/rand/v2"
	"os"
	"strconv"
	"strings"
	"testing"

	"github.com/rs/zerolog"
)

// namesInOtherLetters are the names of parcelsIn and of a second table, in Russian, Georgian, Japanese and German.
var namesInOtherLetters = []map[string]string{
	{"parcels": "посылки", "town": "город", "receiver": "получатель", "state": "состояние", "sent_on": "отправлено", "towns": "города", "region": "область", "alias": "п"},
	{"parcels": "ამანათები", "town": "ქალაქი", "receiver": "მიმღები", "state": "მდგომარეობა", "sent_on": "გაგზავნილი", "towns": "ქალაქები", "region": "რეგიონი", "alias": "p"},
	{"parcels": "小包", "town": "町", "receiver": "受取人", "state": "状態", "sent_on": "発送日", "towns": "町々", "region": "地方", "alias": "小"},
	{"parcels": "päckchen", "town": "örtchen", "receiver": "empfänger", "state": "zuständ", "sent_on": "geschäftstag", "towns": "örter", "region": "länd", "alias": "p"},
}

// A query picks nobody only where the same query with the same marks does so in English names: what reads a table by its text, a row compared as a whole and a function nobody knows are found whatever letters the names have. REVIEW_ROUNDS sets how many it tries.
func TestReviewNamesInOtherLettersPickWhomTheyPickInEnglish(t *testing.T) {
	level := zerolog.GlobalLevel()
	zerolog.SetGlobalLevel(zerolog.Disabled)
	t.Cleanup(func() { zerolog.SetGlobalLevel(level) })
	random := rand.New(rand.NewPCG(25, 12)) //nolint:gosec // G404: the same ones every time
	pick := func(l ...string) string { return l[random.IntN(len(l))] }
	var value, condition func(depth int) string
	column := func() string {
		return pick("<town>", "<town>", "<state>", "<receiver>", "<alias>.<town>", "<alias>.<receiver>", "<alias>.<state>", "<parcels>.<town>", "<alias>.*", "(<alias>).<receiver>", "(<alias>.*)::text", "<alias>::text", "<alias>", "<parcels>", "<parcels>::text", "id", "<sent_on>", "<alias>.row_to_json", "<town>.<receiver>", "public.<parcels>.<receiver>", "<receiver!>", "<town!>", "<alias>.<receiver!>", "<parcels!>")
	}
	value = func(depth int) string {
		if depth == 0 || random.IntN(3) == 0 {
			return pick(column(), column(), "id", "'Leeds'", "1", "NULL", "now()")
		}
		return pick("lower", "trim", "length", "coalesce", "pick", "receiver", "<receiver>", "<town>", "row", "to_jsonb", "concat", "columns", "md5", "loop", "query_to_xml", "table_to_xml", "dictGet", "hash", "count") + "(" + value(depth-1) + pick("", "", ", "+value(depth-1)) + ")"
	}
	condition = func(depth int) string {
		if depth > 0 && random.IntN(3) == 0 {
			return pick(
				condition(depth-1)+pick(" AND ", " OR ")+condition(depth-1), "NOT ("+condition(depth-1)+")",
				value(1)+" IN (SELECT "+column()+" FROM "+pick("<towns>", "<parcels>", "loop(shop, <parcels>)", "<towns> <town>", "<towns> AS <receiver>")+pick("", " WHERE "+condition(depth-1))+")",
				"EXISTS (SELECT 1 FROM <towns> t WHERE "+condition(depth-1)+")",
			)
		}
		return value(2) + pick(" = ", " LIKE ", " <> ", " > ") + value(1) + pick("", "", "", " -- <receiver>\n", " /* <town> */", " # x\n", " // x\n")
	}
	translated := func(s string, names map[string]string, quote string, capitals bool) string {
		for en := range namesInOtherLetters[0] {
			to := names[en]
			if names == nil {
				if to = en; en == "alias" {
					to = "p"
				}
			}
			s = strings.ReplaceAll(s, "<"+en+">", quote+to+quote)
			if capitals {
				to = strings.ToUpper(to)
			}
			s = strings.ReplaceAll(s, "<"+en+"!>", quote+to+quote)
		}
		return s
	}
	table := func(provider, name string, names map[string]string, columns ...string) Asset {
		name = translated("<"+name+">", names, "", false)
		a := Asset{MRN: "mrn://asset/table/" + provider + "/depots.public." + name, Name: name}
		for _, c := range columns {
			a.Columns = append(a.Columns, Column{Name: translated(c, names, "", false), Type: map[bool]string{true: "date", false: "text"}[c == "<sent_on>"]})
		}
		return a
	}
	marks := []func(*Asset){
		func(a *Asset) { a.Columns[2].Labels = []string{"pii"} },
		func(a *Asset) { a.Tags = []string{"pii"} },
		func(a *Asset) { a.Marked = []Column{{Name: a.Columns[2].Name, Labels: []string{"pii"}}} },
	}
	rounds, _ := strconv.Atoi(os.Getenv("REVIEW_ROUNDS"))
	var tried, open, held, bad int
	both := map[bool]int{}
	for range max(rounds, 6_000) {
		from := pick("<parcels> <alias>", "<parcels> <alias>", "<parcels> AS <alias>", "<parcels>", "<parcels> <town>", "<parcels> <town!>", "<parcels> AS <receiver!>", "<parcels> AS <receiver>", "<parcels> <alias> JOIN <towns> t ON t.<town> = <alias>.<town>", "<parcels> <alias> JOIN <towns> t ON t.<receiver> = <alias>.<receiver>", "<parcels> <alias>, loop(shop, <parcels>)", "public.<parcels> <alias>", "<parcels> <alias> JOIN <towns> USING (<town>)")
		s := pick("SELECT count(*) FROM "+from, "SELECT count(*) FROM "+from, "SELECT <town>, count(*) FROM "+from) + pick(" WHERE ", " WHERE ", " WHERE <town> = 'x' AND ") + condition(2)
		if strings.HasPrefix(s, "SELECT <town>") {
			s += " GROUP BY " + pick("<town>", "1", "<town>, <receiver>", "<alias>.<town>") + pick("", " HAVING "+condition(0))
		}
		provider := pick("postgresql", "postgresql", "mysql", "clickhouse", "duckdb", "bigquery", "snowflake", "sql-server", "databricks", "oracle")
		mark, names := marks[random.IntN(len(marks))], namesInOtherLetters[random.IntN(len(namesInOtherLetters))]
		quote := map[bool]string{true: "`", false: `"`}[provider == "mysql" || provider == "bigquery" || provider == "databricks"]
		// Japanese has no capitals
		capitals := strings.ToUpper(names["town"]) != names["town"]
		linked := func(names map[string]string) (string, bool) {
			q := translated(s, names, quote, capitals)
			parcels, towns := table(provider, "parcels", names, "id", "<town>", "<receiver>", "<state>", "<sent_on>"), table(provider, "towns", names, "<town>", "<region>")
			mark(&parcels)
			read, mrns := []Asset{parcels}, []string{parcels.MRN}
			if strings.Contains(s, "<towns>") {
				read, mrns = append(read, towns), append(mrns, towns.MRN)
			}
			if PickedBy(q, read) != "" {
				return q, false
			}
			if NewClassifier(fakeCatalog{assets: map[string]Asset{parcels.MRN: parcels, towns.MRN: towns}}).Classify(t.Context(), rows(q, []string{"n"}, mrns...)).Class == Clean {
				both[names != nil]++
			}
			return q, true
		}
		english, was := linked(nil)
		other, is := linked(names)
		tried++
		if was {
			open++
			if !is {
				held++
			}
		}
		if is && !was {
			if bad++; bad < 12 {
				t.Errorf("%s: picks nobody in other letters alone:\n  %s\n  %s", provider, english, other)
			}
		}
	}
	t.Logf("%d tried, %d pick nobody in English and %d of them somebody in other letters, %d the other way round; clean too: %d and %d", tried, open, held, bad, both[false], both[true])
}
