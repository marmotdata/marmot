package knowledge

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestACheckOnAnAssetFollowsItIntoAnother(t *testing.T) {
	svc, ctx, db := seed(t)
	exec(t, db, `INSERT INTO assets (id, name, mrn, type, providers, created_by, metadata) VALUES
		('old', 'refunds', 'mrn://asset/table/postgresql/refunds', 'Table', '{PostgreSQL}', 'test', '{"timezone": "UTC"}'),
		('new', 'refunds', 'mrn://asset/table/postgresql/shop.refunds', 'Table', '{PostgreSQL}', 'test', '{"timezone": "UTC"}')`)
	fact(t, svc, db, "utc", "refunds are in UTC", LinkInput{TargetID: "old"})
	for _, c := range []NewCheck{
		{Statement: "The table is there", Condition: "matches_some", SelectorType: "asset", SelectorValue: "old"},
		{Statement: "It is in UTC", Condition: "field_equals", SelectorType: "asset", SelectorValue: "old", Field: "timezone", Value: "UTC"},
	} {
		_, err := svc.AddCheck(ctx, "utc", c, person)
		require.NoError(t, err)
	}
	const states = `SELECT string_agg(statement || ': ' || state, ', ' ORDER BY statement) FROM knowledge_checks WHERE entry_id = 'utc'`
	const hold = "It is in UTC: true, The table is there: true"
	require.Equal(t, hold, text(t, db, states))

	exec(t, db, `SELECT marmot_merge_assets('old', 'new')`)
	require.NoError(t, svc.EvaluateChecks(ctx, ""))
	assert.Equal(t, hold, text(t, db, states))
}
