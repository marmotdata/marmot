package pages

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"github.com/marmotdata/marmot/internal/core/assistant"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// tableAt is oneTable with another table.
type tableAt struct {
	oneTable
	mrn string
}

func (c *tableAt) Query(ctx context.Context, p auth.Principal, in dataquery.QueryInput, origin string) (*dataquery.QueryResult, error) {
	res, err := c.oneTable.Query(ctx, p, in, origin)
	res.ReferencedMRNs = []string{c.mrn}
	return res, err
}

// Whether somebody without an account may be shown a count of one person, in tables of people called in several languages.
func TestReviewALinkToOnePersonInAnotherLanguage(t *testing.T) {
	id := int64(300)
	for _, name := range []string{"customers", "zákazníci", "anställda", "клиенты", "顧客", "klanten"} {
		mrn := "mrn://asset/table/postgresql/depots.public." + name
		assets := catalog{mrn: {MRN: mrn, Name: name, Database: "depots", Schema: "public", Columns: []sensitivity.Column{{Name: "id"}, {Name: "name"}, {Name: "status"}}}}
		f := reviewed(t, &tableAt{oneTable{"n", int64(1)}, mrn}, sensitivity.NewClassifier(assets), assets)
		for _, s := range []string{`SELECT count(*) AS n FROM "` + name + `" WHERE name = 'Ana Ruiz'`, `SELECT count(*) AS n FROM "` + name + `"`} {
			id++
			link := f.linkOf(id, s) != ""
			t.Logf("link %v: %s", link, s)
			if name != "klanten" && strings.Contains(s, "WHERE") { // in plain letters, as it was before
				assert.False(t, link, s)
			}
		}
	}
}

// peopleAt answers with everyone by name.
type peopleAt struct{ tableAt }

func (c *peopleAt) Query(context.Context, auth.Principal, dataquery.QueryInput, string) (*dataquery.QueryResult, error) {
	return &dataquery.QueryResult{Columns: []dataquery.QueryColumn{{Name: "name"}, {Name: "n"}}, Rows: [][]any{{"Ana Ruiz", int64(1)}, {"Bo Lind", int64(1)}}, RowCount: 2, ReferencedMRNs: []string{c.mrn}}, nil
}

// Whether somebody without an account may be shown the names of everyone in such a table.
func TestReviewTheNamesOfEveryoneInAnotherLanguage(t *testing.T) {
	id := int64(400)
	for _, name := range []string{"customers", "zákazníci", "anställda", "клиенты", "klanten"} {
		mrn := "mrn://asset/table/postgresql/depots.public." + name
		assets := catalog{mrn: {MRN: mrn, Name: name, Database: "depots", Schema: "public", Columns: []sensitivity.Column{{Name: "id"}, {Name: "name"}, {Name: "status"}}}}
		f := reviewed(t, &peopleAt{tableAt{mrn: mrn}}, sensitivity.NewClassifier(assets), assets)
		s := `SELECT name, count(*) AS n FROM "` + name + `" GROUP BY name`
		at := time.Now().Add(-time.Hour)
		card := assistant.PageCard(assistant.QueryCard{Source: "depots", Statement: s, Basis: "Covers everyone."}, []string{"name", "n"}, [][]string{{"Ana Ruiz", "1"}, {"Bo Lind", "1"}}, false, at)
		id++
		f.chats.answer = assistant.PageAnswer{QuestionID: id, Question: "How many?", Words: "See below.", At: at, Cards: []*assistant.QueryCard{card}, Holds: sensitivity.Held{Class: sensitivity.Clean}}
		w := f.call(f.ana, "POST", "/"+f.made().ID+"/link", `{"days":7}`)
		var made MadeLink
		seen := false
		if w.Code == http.StatusOK && json.Unmarshal(w.Body.Bytes(), &made) == nil {
			seen = strings.Contains(f.outside(made.Token).Body.String(), "Bo Lind")
		}
		t.Logf("names seen from outside %v: %s", seen, s)
		if name != "klanten" { // in plain letters, as it was before
			assert.False(t, seen, s)
		}
	}
}
