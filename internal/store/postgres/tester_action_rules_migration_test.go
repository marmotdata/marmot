package postgres_test

import (
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

const actionRulesMigration = 119

func TestTesterActionRulesGoDownAndUpAgain(t *testing.T) {
	pool := pgtest.EmptyDB(t)
	migrateTo(t, pool, actionRulesMigration-1)
	before := catalog(t, pool)
	exec(t, pool, fmt.Sprintf(insertAction, actionID(1), 2, "reversible", 1, "pending", "NULL"))
	up := migrateTo(t, pool, actionRulesMigration)[actionRulesMigration-1].UpSQL
	want := catalog(t, pool)

	var path, evidence, mrn string
	require.NoError(t, pool.QueryRow(t.Context(), `SELECT path, path_evidence::text, target_mrn FROM task_action_proposals`).Scan(&path, &evidence, &mrn))
	assert.Equal(t, []string{"", "[]", ""}, []string{path, evidence, mrn}, "a change from before")
	// The release before this one names none of the new columns
	exec(t, pool, fmt.Sprintf(insertAction, actionID(2), 1, "reversible", 1, "pending", "NULL"))

	exec(t, pool, up)
	requireSameCatalog(t, want, catalog(t, pool), "running it again changes nothing")
	migrateTo(t, pool, actionRulesMigration-1)
	requireSameCatalog(t, before, catalog(t, pool), "going back leaves nothing")
	migrateTo(t, pool, actionRulesMigration)
	requireSameCatalog(t, want, catalog(t, pool), "and it goes up again")
}

// Going back is for a release that went wrong, so a change may well have run on an approval given in advance by then.
func TestTesterActionRulesGoUpAgainOnceOneWasUsed(t *testing.T) {
	pool := pgtest.EmptyDB(t)
	migrateTo(t, pool, actionRulesMigration)
	exec(t, pool, fmt.Sprintf(insertAction, actionID(1), 2, "reversible", 1, "succeeded", "NULL"))
	exec(t, pool, `UPDATE task_action_proposals SET approval_rule = 'standing', standing_rule_id = uuid_generate_v4()`)
	migrateTo(t, pool, actionRulesMigration-1)
	migrateTo(t, pool, actionRulesMigration)
}
