package pages

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// linkOf gives what someone outside reads of a page with one count of parcels, or nothing when no link is made.
func (f *fixture) linkOf(id int64, statement string) string {
	f.answers(statement, "n", "1", "Covers only the rows of Ana Ruiz.")
	f.chats.answer.QuestionID = id
	w := f.call(f.ana, "POST", "/"+f.made().ID+"/link", `{"days":7}`)
	var made MadeLink
	if w.Code != http.StatusOK || json.Unmarshal(w.Body.Bytes(), &made) != nil {
		return ""
	}
	return f.outside(made.Token).Body.String()
}

// How many parcels one named person has gets no link, whichever column of the table the query counts.
func TestReviewACountOfOneNamedPersonGetsNoLinkWithAnyLetters(t *testing.T) {
	assets := catalog{parcels: {MRN: parcels, Name: "parcels", Database: "depots", Schema: "public", Columns: []sensitivity.Column{{Name: "receiver note", Labels: []string{"pii"}}, {Name: "state"}, {Name: "état"}}}}
	f := reviewed(t, &oneTable{"n", int64(1)}, sensitivity.NewClassifier(assets), assets)
	id := int64(7)
	for _, where := range []string{`parcels::text LIKE '%Ana Ruiz%'`, `"receiver note" = 'Ana Ruiz'`} {
		for _, column := range []string{"state", "état"} {
			id++
			statement := `SELECT count("` + column + `") AS n FROM parcels WHERE ` + where
			assert.Empty(t, f.linkOf(id, statement), statement)
		}
	}
}

// Not of the change under review: it was so before.
func TestReviewAQuoteInAStringGetsNoLink(t *testing.T) {
	assets := catalog{parcels: {MRN: parcels, Name: "parcels", Database: "depots", Schema: "public", Tags: []string{"pii"}, Columns: []sensitivity.Column{{Name: "receiver", Labels: []string{"pii"}}, {Name: "town"}}}}
	f := reviewed(t, &oneTable{"n", int64(1)}, sensitivity.NewClassifier(assets), assets)
	assert.Empty(t, f.linkOf(8, `SELECT count(*) AS n FROM parcels WHERE receiver = 'Ana Ruiz'`))
	assert.Empty(t, f.linkOf(9, `SELECT count(*) AS n FROM parcels WHERE receiver = 'Ana Ruiz' AND town <> ''''`))
}
