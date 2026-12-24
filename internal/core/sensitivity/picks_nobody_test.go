package sensitivity

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// What a page asks of a table without anything marked, or beside a marked column it leaves alone, picks nobody.
func TestOrdinaryStatementsPickNobody(t *testing.T) {
	towns := Asset{MRN: "mrn://asset/table/postgresql/depots.public.towns", Name: "towns", Columns: []Column{{Name: "town"}, {Name: "region"}, {Name: "place"}}}
	for _, s := range []string{
		"SELECT count(*) FROM parcels WHERE town = 'Leeds'",
		"SELECT town, count(*) FROM parcels p WHERE p.state = 'sent' GROUP BY p.town ORDER BY 2 DESC",
		"SELECT count(*) FROM parcels WHERE lower(town) = 'leeds' AND length(state) > 3",
		"SELECT count(*) FROM parcels WHERE sent_on >= to_date('2026-01-01', 'YYYY-MM-DD')",
		"SELECT count(*) FROM parcels WHERE sent_on BETWEEN to_date('2026-01-01', 'YYYY-MM-DD') AND to_date('2026-02-01', 'YYYY-MM-DD') AND town = 'Leeds'",
		"SELECT count(*) FROM parcels WHERE trim(from town) = 'Leeds' OR substring(town from 1 for 2) = 'Le' OR position('e' in town) = 2",
		"SELECT count(*) FROM parcels WHERE sent_on > now() - interval '7 days'",
		"SELECT date_trunc('month', sent_on), count(*) FROM parcels GROUP BY 1 HAVING count(*) > 5",
		"SELECT count(*) FROM public.parcels WHERE public.parcels.town = 'Leeds'",
		"SELECT towns.region, count(*) FROM parcels JOIN towns ON parcels.town = towns.town WHERE towns.region = 'North' GROUP BY towns.region",
		"SELECT count(*) FROM parcels p JOIN towns t USING (town) WHERE t.place.city = 'Leeds'",
		`SELECT count(*) FROM parcels AS "Parcels" WHERE "Parcels".town = 'Leeds'`,
		"SELECT sum(CASE WHEN state = 'sent' THEN 1 ELSE 0 END) FROM parcels WHERE id > 0 OR state IN ('a', 'b')",
		"SELECT count(*) FROM parcels WHERE id::varchar(10) = '1' AND CAST(id AS decimal(10, 2)) > 1",
	} {
		assert.Empty(t, PickedBy(s, []Asset{parcelsIn("postgresql", nil), towns}), s)
		assert.Empty(t, PickedBy(s, []Asset{parcelsIn("postgresql", markings["a column"]), towns}), "beside a marked column: %s", s)
	}
	bare := Asset{MRN: "mrn://asset/table/postgresql/depots.public.parcels", Name: "parcels"}
	for _, s := range []string{
		"SELECT count(*) FROM parcels WHERE town = 'Leeds'",
		"SELECT count(*) FROM parcels p JOIN towns ON p.town = towns.town WHERE towns.place = 'x' AND p.state = 'sent'",
	} {
		assert.Empty(t, PickedBy(s, []Asset{bare, towns}), "no columns catalogued: %s", s)
	}
}

func TestStatementsThatMayPickSomebody(t *testing.T) {
	for _, s := range []string{
		"SELECT count(*) FROM parcels WHERE town = 'Leeds' AND table_to_xml('parcels', true, true, '')::text LIKE '%Ana%'",
		"SELECT count(*) FROM parcels WHERE town = COLUMNS('^receiver$')",
		"SELECT count(*) FROM parcels town WHERE town.row_to_json::text LIKE '%Ana%'",
		"SELECT count(*) FROM parcels WHERE town = 'Leeds' OR pick('Ana') OR state = 'sent'",
	} {
		assert.NotEmpty(t, PickedBy(s, []Asset{parcelsIn("postgresql", markings["a column"])}), s)
		assert.NotEmpty(t, PickedBy(s, []Asset{parcelsIn("postgresql", markings["a tag"])}), s)
		assert.Empty(t, PickedBy(s, []Asset{parcelsIn("postgresql", nil)}), s)
	}
}

func TestCountOfAStringInDoubleQuotes(t *testing.T) {
	for provider, want := range map[string]bool{"databricks": false, "spanner": false, "bigquery": false, "postgresql": true} {
		assert.Equal(t, want, onlyCounts(`SELECT count("receiver") AS n FROM parcels`, []string{"n"}, []Asset{parcelsIn(provider, nil)}), provider)
	}
}
