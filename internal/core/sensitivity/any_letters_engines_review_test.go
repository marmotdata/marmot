package sensitivity

import (
	"math/rand/v2"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

// The two tests below write what the grammar takes to REVIEW_OUT, for real engines to run. Without it they only check themselves.

// TestReviewEveryLetterAName lists every character that is a name of its own, which an engine must read as that name and nothing else.
func TestReviewEveryLetterAName(t *testing.T) {
	var out strings.Builder
	n := 0
	for r := rune(0x80); r <= utf8.MaxRune; r++ {
		if r >= 0xD800 && r <= 0xDFFF {
			continue
		}
		for _, s := range []string{string(r), "a" + string(r)} {
			if name, length := anyLetters(`"` + s + `"`); name != "" {
				require.Equal(t, s, name)
				require.Equal(t, len(s)+2, length)
				n++
				out.WriteString(s + "\n")
				break
			}
		}
	}
	t.Logf("%d characters may stand in a name", n)
	write(t, "names.txt", out.String())
}

func write(t *testing.T, name, text string) {
	t.Helper()
	if dir := os.Getenv("REVIEW_OUT"); dir != "" {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600)) //nolint:gosec // G703: the folder is given by who runs the test
	}
}

// TestReviewMutatedCounts changes statements at random and lists those with a name of other letters that are taken for counts alone.
func TestReviewMutatedCounts(t *testing.T) {
	assets := []Asset{{MRN: jobs, Name: "jobs", Columns: []Column{{Name: "id"}, {Name: "status"}, {Name: "état"}, {Name: "имя"}, {Name: "名前"}}}}
	seeds := []string{
		`SELECT count ( "état" ) FROM jobs`,
		`SELECT count ( * ) , count ( DISTINCT "имя" ) AS n FROM jobs WHERE status = 'a' ORDER BY 1 LIMIT 1 ;`,
		`SELECT count ( "名前" ) , count ( status ) FROM jobs j WHERE j . status IN ( 'a' , 'b' ) HAVING count ( * ) > 0 ORDER BY count ( * ) DESC`,
		`SELECT status , count ( "état" ) FROM jobs GROUP BY status ORDER BY status`,
		`SELECT count ( "état" ) , count ( CASE WHEN status = 'é' THEN 1 END ) FROM jobs JOIN jobs k USING ( id )`,
	}
	bits := strings.Fields("\"état\" `état` \"имя\" `имя` \"名前\" \"ÉTAT\" \"e\u0301tat\" état имя 'é' 'a' '' 1 2 ( ) , . ; * = + - || :: / < > <> count sum avg min max string_agg lower DISTINCT ALL AS n \"n\" n2 FROM WHERE GROUP BY HAVING ORDER LIMIT OFFSET jobs j status id \"status\" \"id\" AND OR NOT IN IS NULL LIKE text CASE WHEN THEN ELSE END cast OVER FILTER WITHIN USING ON JOIN LEFT CROSS SELECT UNION \"é\"\"t\" U&\"état\" E'a' N'a' -- /* */ $$ \\ [état] # \u200b \u00a0 \u2028 “état” \u2019 {état} @x ? % asc desc nulls first")
	random := rand.New(rand.NewPCG(20261224, 7)) //nolint:gosec // G404: the same ones every time
	otherName := regexp.MustCompile("[\"`][^\"`]*[^\\x00-\\x7f][^\"`]*[\"`]")
	seen := map[string]bool{}
	tried, tries := 0, 20_000
	if os.Getenv("REVIEW_OUT") != "" {
		tries = 1_500_000
	}
	var out strings.Builder
	for range tries {
		toks := strings.Fields(seeds[random.IntN(len(seeds))])
		for range 1 + random.IntN(4) {
			at, bit := random.IntN(len(toks)), bits[random.IntN(len(bits))]
			switch random.IntN(4) {
			case 0:
				toks[at] = bit
			case 1:
				toks = append(toks[:at:at], append([]string{bit}, toks[at:]...)...)
			case 2:
				if len(toks) > 4 {
					toks = append(toks[:at:at], toks[at+1:]...)
				}
			default:
				other := random.IntN(len(toks))
				toks[at], toks[other] = toks[other], toks[at]
			}
		}
		var b strings.Builder
		for _, tok := range toks {
			b.WriteString(tok)
			if random.IntN(6) > 0 {
				b.WriteByte(' ')
			}
		}
		s := strings.TrimSpace(b.String())
		tried++
		if seen[s] || !otherName.MatchString(s) {
			continue
		}
		seen[s] = true
		for n := 1; n <= 5; n++ {
			if onlyCounts(s, make([]string, n), assets) {
				grouped := "0"
				tagged := assets[0]
				tagged.Tags = []string{"confidential"}
				if onlyCounts(s, make([]string, n), []Asset{tagged}) {
					grouped = "1"
				}
				out.WriteString(grouped + "\t" + string(rune('0'+n)) + "\t" + s + "\n")
			}
		}
	}
	t.Logf("%d tried, %d taken", tried, strings.Count(out.String(), "\n"))
	write(t, "statements.txt", out.String())
}
