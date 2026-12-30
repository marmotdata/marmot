package sensitivity

import (
	"regexp"
	"strings"
	"testing"
	"unicode"

	"github.com/stretchr/testify/assert"
)

const jobs = "mrn://asset/table/postgresql/shop.public.jobs"

func lettersCatalog(columns ...string) fakeCatalog {
	c := testCatalog()
	a := Asset{MRN: jobs, Name: "jobs", Columns: []Column{{Name: "status"}, {Name: "closed_at"}}}
	for _, n := range columns {
		a.Columns = append(a.Columns, Column{Name: n})
	}
	c.assets[jobs] = a
	return c
}

// anyLanguage are columns in languages, some for the state of something and some for what a person is called or reached by, which the lists of sensitive words do not all know.
var anyLanguage = []string{
	"état", "état client", "größe", "über status", "año", "país", "część", "durum_ı", "статус", "κατάσταση", "状态", "ステータス", "상태", "סטטוס", "الحالة", "स्थिति", "สถานะ",
	"имя", "фамилия", "телефон", "електронна пошта", "名前", "電話", "住所", "이름", "전화번호", "όνομα", "שם", "اسم", "नाम", "ชื่อ", "imię", "nazwisko_ł", "jméno", "příjmení", "soyadı", "förnamn", "fødselsnummer", "kötőnév",
}

func TestAColumnOfAnyLettersMayBeCounted(t *testing.T) {
	c := NewClassifier(lettersCatalog(anyLanguage...))
	for _, n := range anyLanguage {
		for q, results := range map[string]int{
			`SELECT count(*), count("` + n + `") FROM jobs`:                                       2,
			"SELECT count(`" + n + "`) FROM jobs":                                                 1,
			`SELECT count(DISTINCT "` + n + `") AS n FROM jobs WHERE status = 'open' LIMIT 1;`:    1,
			`SELECT count("status"), count("` + n + `"), count("closed_at") FROM "public"."jobs"`: 3,
		} {
			assert.Equal(t, Held{Class: Clean}, c.Classify(t.Context(), rows(q, result(results), jobs)), q)
		}
	}
}

// Nothing but a number of rows comes out of such a column.
func TestAColumnOfAnyLettersIsOnlyCounted(t *testing.T) {
	assets := lettersCatalog(anyLanguage...).assets
	for _, n := range anyLanguage {
		q := `"` + n + `"`
		for statement, results := range map[string]int{
			"SELECT " + q + " FROM jobs":                                                1,
			"SELECT " + q + ", count(*) FROM jobs GROUP BY " + q:                        2,
			"SELECT " + q + ", count(" + q + ") FROM jobs GROUP BY " + q:                2,
			"SELECT count(*) FROM jobs GROUP BY " + q:                                   1,
			"SELECT count(*) FROM jobs WHERE " + q + " = 'Anna'":                        1,
			"SELECT count(*) FROM jobs WHERE status = 'a' OR " + q + " IS NULL":         1,
			"SELECT count(*) FROM jobs HAVING max(" + q + ") > 'a'":                     1,
			"SELECT count(*) FROM jobs HAVING count(" + q + ") > 1":                     1,
			"SELECT count(*) FROM jobs ORDER BY " + q:                                   1,
			"SELECT count(*) FROM jobs ORDER BY count(" + q + ")":                       1,
			"SELECT count(*) AS " + q + " FROM jobs":                                    1,
			"SELECT count(*) FROM jobs " + q:                                            1,
			"SELECT count(*) FROM jobs JOIN jobs b USING (" + q + ")":                   1,
			"SELECT count(*) FROM jobs JOIN jobs b ON jobs." + q + " = b." + q:          1,
			"SELECT min(" + q + ") FROM jobs":                                           1,
			"SELECT max(" + q + ") FROM jobs":                                           1,
			"SELECT sum(" + q + ") FROM jobs":                                           1,
			"SELECT avg(" + q + ") FROM jobs":                                           1,
			"SELECT string_agg(" + q + ", ',') FROM jobs":                               1,
			"SELECT count(*) || " + q + " FROM jobs":                                    1,
			"SELECT count(" + q + ") || " + q + " FROM jobs":                            1,
			"SELECT count(lower(" + q + ")) FROM jobs":                                  1,
			"SELECT count(CASE WHEN " + q + " = 'Anna' THEN 1 END) FROM jobs":           1,
			"SELECT count(" + q + " = 'Anna') FROM jobs":                                1,
			"SELECT count(" + q + ", status) FROM jobs":                                 1,
			"SELECT count(jobs." + q + ") FROM jobs":                                    1,
			"SELECT count(" + q + "." + q + ") FROM jobs":                               1,
			"SELECT " + q + "(status) FROM jobs":                                        1,
			"SELECT count(*) FILTER (WHERE " + q + " = 'Anna') FROM jobs":               1,
			"SELECT count(*) FROM jobs WHERE status IN (SELECT " + q + " FROM jobs)":    1,
			"SELECT count(" + n + ") FROM jobs":                                         1,
			"SELECT count('a'" + q + ") FROM jobs":                                      1,
			"SELECT count(" + q + "é) FROM jobs":                                        1,
			"SELECT count(" + q + "a) FROM jobs":                                        1,
			"SELECT count(" + q + q + ") FROM jobs":                                     1,
			"SELECT count(é" + q + ") FROM jobs":                                        1,
			"SELECT count(" + q + ") FROM " + q:                                         1,
			"SELECT count(" + q + ") FROM jobs /* " + q + " */":                         1,
			"SELECT count(" + q + ") FROM jobs UNION ALL SELECT " + q + " FROM jobs":    1,
			"SELECT count(" + q + ") FROM jobs; SELECT " + q + " FROM jobs":             1,
			"SELECT count(" + q + ") FROM jobs WHERE status = 'a\\' AND " + q + " = ''": 1,
		} {
			assert.False(t, onlyCounts(statement, result(results), []Asset{assets[jobs]}), statement)
		}
	}
	// A group beside such a count gives values, so the statement has to be read in full
	c := NewClassifier(lettersCatalog(anyLanguage...))
	assert.NotEqual(t, Clean, c.Classify(t.Context(), rows(`SELECT status, count("имя") FROM jobs GROUP BY status`, result(2), jobs)).Class)
}

// A name that could be taken for another is not counted.
func TestANameThatLooksLikeAnotherIsNotCounted(t *testing.T) {
	for name, c := range map[string]struct {
		columns []string
		counted string
		want    bool
	}{
		"alone":                                {[]string{"état"}, "état", true},
		"not catalogued":                       {nil, "état", false},
		"catalogued in capitals":               {[]string{"ÉTAT"}, "état", false},
		"one more in capitals":                 {[]string{"état", "ÉTAT"}, "état", false},
		"listed twice":                         {[]string{"état", "état"}, "état", false},
		"with an accent of its own":            {[]string{"e\u0301tat"}, "e\u0301tat", false},
		"the same letters in two forms":        {[]string{"état", "e\u0301tat"}, "e\u0301tat", false},
		"a Kelvin sign":                        {[]string{"\u212a"}, "\u212a", false},
		"a long s beside an s":                 {[]string{"\u017ftatu"}, "\u017ftatu", true},
		"a long s for the s of another":        {[]string{"\u017ftatus"}, "\u017ftatus", false},
		"a Cyrillic letter in a Latin word":    {[]string{"st\u0430tus"}, "st\u0430tus", true},
		"a blank nobody sees":                  {[]string{"é\u200btat"}, "é\u200btat", false},
		"a joiner":                             {[]string{"é\u200dtat"}, "é\u200dtat", false},
		"turned round":                         {[]string{"\u202eétat"}, "\u202eétat", false},
		"turned round inside":                  {[]string{"é\u2066tat"}, "é\u2066tat", false},
		"a letter nobody sees":                 {[]string{"\u3164"}, "\u3164", false},
		"half a letter nobody sees":            {[]string{"é\uffa0"}, "é\uffa0", false},
		"another form of a letter":             {[]string{"状\ufe00态"}, "状\ufe00态", false},
		"a joiner of graphemes":                {[]string{"é\u034ftat"}, "é\u034ftat", false},
		"a mark that sits on the quote":        {[]string{"\u0301tat"}, "\u0301tat", false},
		"a blank that is none":                 {[]string{"état\u00a0client"}, "état\u00a0client", false},
		"broken letters":                       {[]string{"\xc3tat"}, "\xc3tat", false},
		"a quote inside":                       {[]string{`é"t`}, `é""t`, false},
		"a dot, which may lead into something": {[]string{"é.tat"}, "é.tat", false},
	} {
		assets := []Asset{lettersCatalog(c.columns...).assets[jobs]}
		assert.Equal(t, c.want, onlyCounts(`SELECT count("`+c.counted+`") FROM jobs`, result(1), assets), name)
	}
}

// Everything else that reads a statement refuses such a name as it did.
func TestOnlyCountsReadNamesOfAnyLetters(t *testing.T) {
	const statement = `SELECT count("état") FROM jobs`
	_, _, ok := strictTokens(statement)
	assert.False(t, ok)
	assert.NotNil(t, doubtOf(statement, []Asset{lettersCatalog("état").assets[jobs]}, nil))
}

var (
	quotedText = regexp.MustCompile(`'(?:[^']|'')*'`)
	countOfOne = regexp.MustCompile("(?i)\\bcount\\s*\\(\\s*(?:distinct\\s*)?(?:\"[^\"]*\"|`[^`]*`)\\s*\\)")
)

// Whatever is certain to be counts has no letters outside ASCII but in strings and in count(name).
func FuzzOnlyCountsHaveOtherLetters(f *testing.F) {
	f.Add(`SELECT count(*), count("état") FROM jobs`, 2)
	f.Add("SELECT count(DISTINCT `имя`), count(\"état\") AS n FROM jobs WHERE status = 'é' ORDER BY 1 LIMIT 1;", 2)
	f.Add(`SELECT status, count("имя") FROM jobs GROUP BY status HAVING count(*) > 2`, 2)
	assets := []Asset{lettersCatalog(anyLanguage...).assets[jobs]}
	f.Fuzz(func(t *testing.T, statement string, n int) {
		if n < 0 || n > 5 || !onlyCounts(statement, result(n), assets) {
			return
		}
		rest := countOfOne.ReplaceAllString(quotedText.ReplaceAllString(statement, ""), "")
		if strings.ContainsFunc(rest, func(r rune) bool { return r > unicode.MaxASCII }) {
			t.Errorf("certain of %q", statement)
		}
	})
}

// Where double quotes make a string, a count of one is the number of rows and not of the column's values.
func TestACountOfAStringIsNoCountOfAColumn(t *testing.T) {
	a := lettersCatalog("état").assets[jobs]
	for provider, inDouble := range map[string]bool{"postgresql": false, "clickhouse": false, "mysql": true, "mariadb": true, "bigquery": true} {
		a.MRN = "mrn://asset/table/" + provider + "/shop.jobs"
		for _, n := range []string{"état", "status"} {
			for _, s := range []string{`SELECT count("` + n + `") FROM jobs`, `SELECT count(*), count( DISTINCT "` + n + `" ) AS n FROM jobs`} {
				assert.Equal(t, !inDouble, onlyCounts(s, result(strings.Count(s, "count(")), []Asset{a}), "%s: %s", provider, s)
			}
			assert.True(t, onlyCounts("SELECT count(`"+n+"`) FROM jobs", result(1), []Asset{a}), provider)
		}
		assert.True(t, onlyCounts(`SELECT count(CASE WHEN status = "open" THEN 1 END) FROM jobs WHERE status = "open"`, result(1), []Asset{a}), provider)
	}
}

// Two quotes inside a name are one of its characters, so what stands before them is no name of its own.
func TestANameWithAQuoteInsideIsNotTwoNames(t *testing.T) {
	a := Asset{MRN: jobs, Name: "jobs", Columns: []Column{{Name: "état"}, {Name: "note"}, {Name: `état"note`, Labels: []string{"pii"}}}}
	for _, s := range []string{`SELECT count(*) FROM jobs WHERE "état""note" = 'Ana Ruiz'`, "SELECT count(*) FROM jobs WHERE `état``note` = 'Ana Ruiz'"} {
		_, _, ok := tokensOf(s, true)
		assert.False(t, ok, s)
		assert.Equal(t, `jobs.état"note`, PickedBy(s, []Asset{a}), s)
	}
}
