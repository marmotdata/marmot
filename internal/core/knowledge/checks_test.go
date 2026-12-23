package knowledge

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/assistant/origin"
)

func TestAChecksStateFollowsTheCatalog(t *testing.T) {
	svc, ctx, db := seed(t)
	fact(t, svc, db, "f1", "orders holds personal data", LinkInput{TargetID: "t1"})
	exec(t, db, `UPDATE assets SET metadata = '{"rows": 5, "retention": {"days": "30"}}' WHERE id = 't1'`)
	exec(t, db, `INSERT INTO assets (id, name, mrn, type, providers, tags, created_by, is_stub) VALUES ('s1', 'ghost', 'mrn://asset/table/pg/ghost', 'Ghost', '{Ghosts}', '{ghost}', 'test', TRUE)`)
	for name, tc := range map[string]struct {
		in    NewCheck
		state string
		found string
		// change makes the check come to after.
		change, after string
	}{
		"some with a tag":      {NewCheck{Condition: "matches_some", SelectorType: "tag", SelectorValue: "pii"}, "true", "orders", `UPDATE assets SET tags = '{}' WHERE id = 't1'`, "false"},
		"none with a tag":      {NewCheck{Condition: "matches_none", SelectorType: "tag", SelectorValue: "old"}, "true", "", `UPDATE assets SET tags = '{old}' WHERE id = 't1'`, "false"},
		"none of a type":       {NewCheck{Condition: "matches_none", SelectorType: "type", SelectorValue: "Table"}, "false", "orders", `UPDATE assets SET type = 'View' WHERE id = 't1'`, "true"},
		"some of a provider":   {NewCheck{Condition: "matches_some", SelectorType: "provider", SelectorValue: "postgresql"}, "true", "", `UPDATE assets SET providers = '{MySQL}' WHERE providers = '{PostgreSQL}'`, "false"},
		"a mention is nothing": {NewCheck{Condition: "matches_some", SelectorType: "tag", SelectorValue: "ghost"}, "false", "", `UPDATE assets SET is_stub = FALSE WHERE id = 's1'`, "true"},
		"itself is nothing":    {NewCheck{Condition: "matches_some", SelectorType: "type", SelectorValue: "fact"}, "false", "", `UPDATE assets SET type = 'Fact' WHERE id = 'd1'`, "true"},
		"an asset is there":    {NewCheck{Condition: "matches_some", SelectorType: "asset", SelectorValue: "t1"}, "true", "orders", `UPDATE assets SET is_stub = TRUE WHERE id = 't1'`, "false"},
		"a number":             {NewCheck{Condition: "field_equals", SelectorType: "asset", SelectorValue: "t1", Field: "rows", Value: "5"}, "true", "5", `UPDATE assets SET metadata = '{"rows": 6}' WHERE id = 't1'`, "false"},
		"a field in a field":   {NewCheck{Condition: "field_equals", SelectorType: "asset", SelectorValue: "t1", Field: "retention.days", Value: "7"}, "false", "30", `UPDATE assets SET metadata = '{"retention": {"days": 7}}' WHERE id = 't1'`, "true"},
		"a field that goes":    {NewCheck{Condition: "field_equals", SelectorType: "asset", SelectorValue: "t1", Field: "rows", Value: "5"}, "true", "5", `UPDATE assets SET metadata = '{}' WHERE id = 't1'`, "unknown"},
	} {
		t.Run(name, func(t *testing.T) {
			tc.in.Statement = name
			c, err := svc.AddCheck(ctx, "f1", tc.in, key)
			require.NoError(t, err)
			assert.Equal(t, tc.state, c.State)
			if tc.found != "" {
				assert.Equal(t, tc.found, c.Found)
			}
			assert.Equal(t, "Alice", c.CreatedBy)
			require.NotNil(t, c.Since)

			exec(t, db, `CREATE TABLE kept AS SELECT id, type, providers, tags, metadata, is_stub FROM assets`)
			exec(t, db, tc.change)
			require.NoError(t, svc.EvaluateChecks(ctx, ""))
			e, err := svc.Get(ctx, "f1")
			require.NoError(t, err)
			require.Len(t, e.Checks, 1)
			assert.Equal(t, tc.after, e.Checks[0].State)
			assert.True(t, e.Checks[0].Since.After(*c.Since))

			exec(t, db, `UPDATE assets a SET type = k.type, providers = k.providers, tags = k.tags, metadata = k.metadata, is_stub = k.is_stub FROM kept k WHERE k.id = a.id`)
			exec(t, db, `DROP TABLE kept`)
			require.NoError(t, svc.RemoveCheck(ctx, "f1", c.ID))
			assert.ErrorIs(t, svc.RemoveCheck(ctx, "f1", c.ID), ErrNoCheck)
		})
	}
}

func TestAFailingCheckHoldsAFactBackUntilItIsTrueAgain(t *testing.T) {
	svc, ctx, db := seed(t)
	fact(t, svc, db, "f1", "orders holds personal data", LinkInput{TargetID: "t1"})
	_, err := svc.AddCheck(ctx, "f1", NewCheck{Statement: "Something is tagged pii", Condition: "matches_some", SelectorType: "tag", SelectorValue: "pii"}, key)
	require.NoError(t, err)
	readable := func() int {
		_, n, err := svc.List(ctx, ListFilter{Readable: true})
		require.NoError(t, err)
		return n
	}
	assert.Equal(t, 1, readable())
	exec(t, db, `UPDATE assets SET tags = '{}' WHERE id = 't1'`)
	require.NoError(t, svc.EvaluateChecks(ctx, "f1"))
	assert.Zero(t, readable())
	due, n, err := svc.List(ctx, ListFilter{ReviewDue: true})
	require.NoError(t, err)
	require.Equal(t, 1, n, "its owner finds it")
	assert.True(t, due[0].CheckFailing)
	exec(t, db, `UPDATE assets SET tags = '{pii}' WHERE id = 't1'`)
	require.NoError(t, svc.EvaluateChecks(ctx, ""))
	assert.Equal(t, 1, readable())
}

func TestAddingACheckRefusesWhatCannotBeChecked(t *testing.T) {
	svc, ctx, db := seed(t)
	fact(t, svc, db, "f1", "orders holds personal data", LinkInput{TargetID: "t1"})
	suggest(t, svc, db, "f2", "total is in pence")
	good := NewCheck{Statement: "x", Condition: "matches_some", SelectorType: "tag", SelectorValue: "pii"}
	for name, change := range map[string]func(*NewCheck){
		"no words":                func(c *NewCheck) { c.Statement = " " },
		"nothing to look for":     func(c *NewCheck) { c.SelectorValue = "" },
		"unknown condition":       func(c *NewCheck) { c.Condition = "sql" },
		"unknown selector":        func(c *NewCheck) { c.SelectorType = "query" },
		"no such asset":           func(c *NewCheck) { c.SelectorType, c.SelectorValue = "asset", "nope" },
		"a suggestion":            func(c *NewCheck) { c.SelectorType, c.SelectorValue = "asset", "f2" },
		"a field of many":         func(c *NewCheck) { c.Condition, c.Field = "field_equals", "rows" },
		"a field where none goes": func(c *NewCheck) { c.Field = "rows" },
		"far too long":            func(c *NewCheck) { c.Statement = strings.Repeat("x", maxText+1) },
	} {
		in := good
		change(&in)
		_, err := svc.AddCheck(ctx, "f1", in, key)
		assert.ErrorIs(t, err, ErrInvalid, name)
	}
	_, err := svc.AddCheck(ctx, "f2", good, person)
	assert.ErrorIs(t, err, ErrNotFound)
	_, err = svc.AddCheck(origin.WithAssistant(ctx), "f1", good, person)
	assert.ErrorIs(t, err, ErrNeedsPerson)
	assert.ErrorIs(t, svc.RemoveCheck(origin.WithAssistant(ctx), "f1", "x"), ErrNeedsPerson)
	assert.ErrorIs(t, svc.RemoveCheck(ctx, "f1", "x"), ErrNoCheck)
	for range maxChecks {
		_, err := svc.AddCheck(ctx, "f1", good, key)
		require.NoError(t, err)
	}
	_, err = svc.AddCheck(ctx, "f1", good, key)
	assert.ErrorIs(t, err, ErrInvalid)
}
