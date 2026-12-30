package sensitivity

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// Statements that are read, count as clean and pick the rows of one person by something the reader does not see. Each is older than the counts of names in any letters.
func TestReviewOlderGapsAreHeld(t *testing.T) {
	for _, c := range []struct{ provider, how, statement string }{
		{"postgresql", "a tag", `SELECT count(*) AS n FROM parcels escape WHERE escape::text LIKE '%Ana Ruiz%'`},
		{"postgresql", "a column", `SELECT count(*) AS n FROM parcels today WHERE today::text LIKE '%Ana Ruiz%'`},
		{"postgresql", "a column", `SELECT count(*) AS n FROM parcels "Town" WHERE "Town"::text LIKE '%Ana Ruiz%'`},
		{"postgresql", "a column", `SELECT count(*) AS n FROM parcels p WHERE p.row_to_json::text LIKE '%Ana Ruiz%'`},
		{"postgresql", "a column", `SELECT count(*) AS n FROM parcels p WHERE p.receiver_name = 'Ana Ruiz'`},
		{"postgresql", "a tag", `SELECT count(*) AS n FROM parcels WHERE table_to_xml('parcels', true, true, '')::text LIKE '%Ana Ruiz%'`},
		{"clickhouse", "a tag", `SELECT count(*) AS n FROM parcels WHERE COLUMNS('^receiver$') = 'Ana Ruiz'`},
	} {
		a := parcelsIn(c.provider, markings[c.how])
		if NewClassifier(fakeCatalog{assets: map[string]Asset{a.MRN: a}}).Classify(t.Context(), rows(c.statement, []string{"n"}, a.MRN)).Class == Clean {
			assert.NotEmpty(t, PickedBy(c.statement, []Asset{a}), "%s, %s: %s", c.provider, c.how, c.statement)
		}
	}
	bare := Asset{MRN: "mrn://asset/table/postgresql/depots.public.parcels", Name: "parcels"}
	assert.NotEmpty(t, PickedBy(`SELECT count(*) AS n FROM parcels WHERE email = 'ana@acme.example'`, []Asset{bare}), "no columns catalogued")
}
