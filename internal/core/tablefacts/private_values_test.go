package tablefacts

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

func TestWhatNobodyShouldBeToldOfAnotherIsNoValue(t *testing.T) {
	t.Parallel()
	told := func(name, column string, values ...string) (left []string) {
		var in []Value
		for _, v := range values {
			in = append(in, Value{Value: v, Rows: 100})
		}
		for _, v := range tellable(&table{Asset: &sensitivity.Asset{Name: name}}, column, in) {
			left = append(left, v.Value)
		}
		return left
	}
	assert.Equal(t, []string{"open"}, told("matters", "type", "open", "Sexual offence", "self_harm", "selfHarm", "domestic violence", "burglary", "suicidal", "HIV", "Hepatitis B", "pregnant", "schwanger", "muslim", "katholisch", "asylum seeker", "Republican", "adicción", "suchtkrank süchtig"))
	// What a shop, a factory, a game and a developer have
	for _, v := range []string{"theft", "assault rifle", "black", "labour", "aborted", "hearing aids", "bipolar", "positive", "negative", "drugstore", "knives", "crime", "fraud", "christmas", "gaming", "hindsight", "party", "conservative", "robust", "cancelled"} {
		assert.Equal(t, []string{v}, told("items", "type", v), v)
	}
	assert.Empty(t, told("test_results", "status", "positive", "Negative", "positiv"))
	assert.Empty(t, told("visits", "swab_status", "positive"))
	assert.Equal(t, []string{"positive"}, told("reviews", "status", "positive"))
	assert.Equal(t, []string{"positive balance"}, told("test_results", "status", "positive balance"))
}

// A whistleblower's report and a bed in a hostel are about someone, whatever the tables are called.
func TestATableWithARoleOrAnAgeTellsCommonWordsAlone(t *testing.T) {
	t.Parallel()
	for column, others := range map[string]string{"accused": "", "occupant": "", "offender_ref": "", "caller_age": "", "gestation_weeks": "", "partner_a": "", "iban": "name"} {
		b := newBench(t)
		a := b.named("records", append(strings.Fields(others), "status", column)...)
		b.exec(`INSERT INTO shop.records (first, status) SELECT 'x', CASE WHEN n % 2 = 0 THEN 'closed' ELSE 'relapsed' END FROM generate_series(1, 300) n`)
		for range 3 {
			b.check()
		}
		var told []string
		for _, v := range b.keptValues(a)["status"] {
			told = append(told, v.Value)
		}
		assert.Equal(t, []string{"closed"}, told, column)
	}
}
