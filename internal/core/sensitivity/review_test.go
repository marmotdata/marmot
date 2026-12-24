package sensitivity

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
)

type assetsOf map[string]Asset

func (o assetsOf) Asset(_ context.Context, mrn string) (*Asset, error) {
	a := o[mrn]
	return &a, nil
}

// leaves reports whether a page of one result may have a link, for all this package says.
func leaves(t *testing.T, statement string, result []string, assets ...Asset) bool {
	t.Helper()
	of, mrns := assetsOf{}, []string{}
	for _, a := range assets {
		of[a.MRN] = a
		mrns = append(mrns, a.MRN)
	}
	return PickedBy(statement, assets) == "" && NewClassifier(of).Classify(t.Context(), Origin{Kind: Rows, Source: "clinic", Statement: statement, MRNs: mrns, Columns: result}).Class == Clean
}

var admissions = Asset{MRN: "mrn://asset/postgresql/table/clinic.public.admissions", Name: "admissions", Database: "clinic", Schema: "public", Tags: []string{"pii"}, Columns: []Column{
	{Name: "patient", Type: "text", Labels: []string{"pii"}}, {Name: "admitted_on", Type: "date"}, {Name: "seen_at", Type: "timestamp with time zone"}, {Name: "died_on", Type: "date"}, {Name: "insulin_since", Type: "date"},
	{Name: "diagnosis", Type: "text"}, {Name: "id", Type: "integer"}, {Name: "zone", Type: "integer"}, {Name: "year", Type: "integer"}, {Name: "month", Type: "integer"}, {Name: "day", Type: "integer"},
}}

func TestReviewACountByWholeDaysKeepsItsLink(t *testing.T) {
	for _, s := range []string{
		"SELECT count(*) AS n FROM admissions WHERE admitted_on >= '2026-12-01' AND admitted_on < '2027-01-01'",
		"SELECT count(*) AS n FROM admissions WHERE admitted_on >= date_trunc('month', CURRENT_DATE)",
		"SELECT count(admitted_on) AS n FROM admissions WHERE admitted_on >= '2026-12-01'",
		"SELECT count(*) AS n FROM admissions WHERE admitted_on >= '2026-12-01' AND admitted_on IS NOT NULL",
		"SELECT count(*) AS n FROM admissions",
	} {
		assert.True(t, leaves(t, s, []string{"n"}, admissions), s)
	}
}

// On a day with one admission each of these says something of that person.
func TestReviewADayAndSomethingElseGetNoLink(t *testing.T) {
	for _, s := range []string{
		"SELECT count(*) AS n FROM admissions WHERE admitted_on = '2026-12-01' AND insulin_since IS NOT NULL",
		"SELECT count(*) AS n FROM admissions WHERE admitted_on = '2026-12-01' AND died_on IS NOT NULL",
		"SELECT count(*) AS n FROM admissions WHERE admitted_on = '2026-12-01' AND diagnosis IS NULL",
		"SELECT count(diagnosis) AS n FROM admissions WHERE admitted_on = '2026-12-01'",
		"SELECT count(CASE WHEN admitted_on = '2026-12-01' AND diagnosis IS NOT NULL THEN 1 END) AS n FROM admissions",
	} {
		assert.False(t, leaves(t, s, []string{"n"}, admissions), s)
	}
	insulin := Asset{MRN: "mrn://asset/postgresql/table/clinic.public.insulin", Name: "insulin", Database: "clinic", Schema: "public", Columns: []Column{{Name: "admission", Type: "integer"}}}
	const joined = "SELECT count(*) AS n FROM admissions a JOIN insulin i ON i.admission = a.id WHERE a.admitted_on = '2026-12-01'"
	assert.False(t, leaves(t, joined, []string{"n"}, admissions, insulin), joined)
}

// PostgreSQL reads a bare number as seconds.
func TestReviewAMomentIsNoDay(t *testing.T) {
	const s = "SELECT count(*) AS n FROM admissions WHERE seen_at = timestamp '2026-12-01' + interval '4951'"
	assert.False(t, leaves(t, s, []string{"n"}, admissions), s)
}

// These words are also names of columns.
func TestReviewAColumnNamedLikeAWordOfSQLCounts(t *testing.T) {
	for _, s := range []string{
		"SELECT count(*) AS n FROM admissions WHERE zone = 4",
		"SELECT count(*) AS n FROM admissions WHERE year = 1980 AND month = 3 AND day = 12",
		"SELECT count(*) AS n FROM admissions WHERE admitted_on = '2026-12-01' AND zone = 4",
	} {
		assert.False(t, leaves(t, s, []string{"n"}, admissions), s)
	}
}
