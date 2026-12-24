package dataquery

import (
	"context"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func checking(t *testing.T) (*fixture, Checks) {
	t.Helper()
	f := newFixture(t)
	f.sources.sources["warehouse"].CheckTables = true
	checkDialects[testPluginID] = checkDialects["postgresql"]
	t.Cleanup(func() { delete(checkDialects, testPluginID) })
	return f, f.svc.(Checks) //nolint:forcetypeassert // the test is of this
}

var checkedOrders = CheckTable{AssetID: "asset-1", MRN: ordersMRN, From: "orders"}

func TestACheckIsLoggedAsMarmots(t *testing.T) {
	f, checks := checking(t)
	res, err := checks.RunCheck(context.Background(), "warehouse", "SELECT count(*) FROM orders", checkedOrders, 5, new(int64))
	require.NoError(t, err)
	assert.Len(t, res.Rows, 3)
	q := f.repo.only(t)
	assert.Equal(t, PrincipalMarmot, q.PrincipalType)
	assert.Equal(t, OriginTableCheck, *q.Origin)
	assert.Equal(t, StatusCompleted, q.Status)
	assert.Zero(t, f.trigger.count(), "a check starts no pipeline run, which would start a check")
}

func TestWhatACheckMayNotRun(t *testing.T) {
	plan := func(p pluginsdk.QueryPlan) func(*fixture) { return func(f *fixture) { f.runner.plan = &p } }
	const people = "mrn://table/postgresql/people"
	for name, c := range map[string]struct {
		change func(f *fixture)
		run    string
		want   error
	}{
		"switched off":             {change: func(f *fixture) { f.sources.sources["warehouse"].CheckTables = false }, want: ErrCheckOff},
		"served from elsewhere":    {change: func(f *fixture) { f.sources.sources["warehouse"].Served = true }, want: ErrCheckOff},
		"another plugin":           {change: func(f *fixture) { f.sources.sources["warehouse"].PluginID = "query-test-noquery" }, want: ErrCheckOff},
		"a source that is gone":    {change: func(f *fixture) { delete(f.sources.sources, "warehouse") }, want: ErrCheckOff},
		"a write":                  {run: "DELETE FROM orders", want: ErrCheckRefused},
		"two tables":               {change: plan(pluginsdk.QueryPlan{ReferencedMRNs: []string{ordersMRN, people}}), want: ErrCheckRefused},
		"another table":            {change: plan(pluginsdk.QueryPlan{ReferencedMRNs: []string{people}}), want: ErrCheckRefused},
		"a plan that is not whole": {change: plan(pluginsdk.QueryPlan{ReferencedMRNs: []string{ordersMRN}, Incomplete: true}), want: ErrCheckRefused},
	} {
		t.Run(name, func(t *testing.T) {
			f, checks := checking(t)
			if c.change != nil {
				c.change(f)
			}
			if c.run == "" {
				c.run = "SELECT count(*) FROM orders"
			}
			_, err := checks.RunCheck(context.Background(), "warehouse", c.run, checkedOrders, 5, new(int64))
			require.ErrorIs(t, err, c.want)
			assert.Empty(t, f.repo.queries, "nothing ran")
		})
	}
}

func TestACheckKeepsToItsBudget(t *testing.T) {
	f, checks := checking(t)
	checkDialects[testPluginID] = checkDialects["bigquery"]
	f.runner.plan = &pluginsdk.QueryPlan{ReferencedMRNs: []string{ordersMRN}, EstimatedBytes: 700 << 20}
	budget := int64(CheckBudget)
	run := func() error {
		_, err := checks.RunCheck(context.Background(), "warehouse", "SELECT count(*) FROM orders", checkedOrders, 5, &budget)
		return err
	}
	require.NoError(t, run())
	require.ErrorIs(t, run(), ErrCheckBudget)
	assert.Equal(t, int64(CheckBudget-700<<20), budget)
	f.runner.plan.EstimatedBytes = CheckBudget + 1
	require.ErrorIs(t, run(), ErrCheckTooLarge)
	f.runner.plan.EstimatedBytes = 0
	require.NoError(t, run())
	assert.Equal(t, int64(CheckBudget-710<<20), budget, "the least that is billed for a table")
}
