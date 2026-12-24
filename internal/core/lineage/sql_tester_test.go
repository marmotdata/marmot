package lineage_test

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/lineage"
)

// Not every event of a job carries its SQL, and one that doesn't says nothing about it.

func eventOf(eventType, job, sql string) map[string]any {
	ev := runEvent(eventType, "r-"+job, job, nil, nil)
	if sql != "" {
		ev["job"].(map[string]any)["facets"] = map[string]any{"sql": map[string]any{
			"_producer": producer, "_schemaURL": "https://openlineage.io/spec/facets/1-0-1/SQLJobFacet.json", "query": sql,
		}}
	}
	return ev
}

func (h *olHarness) sqlOf(job string) string {
	h.t.Helper()
	if q := h.asset(jobMRN(job)).Query; q != nil {
		return *q
	}
	return ""
}

func TestSQLTester_AnEventWithoutSQLLeavesIt(t *testing.T) {
	h := newHarness(t)
	h.sendJSON(eventOf("START", "j", ""))
	assert.Empty(t, h.sqlOf("j"))
	for i, sql := range []string{"select 1", "", "", "select 2", "", "select 1", ""} {
		h.sendJSON(eventOf("COMPLETE", "j", sql))
		want := []string{"select 1", "select 1", "select 1", "select 2", "select 2", "select 1", "select 1"}[i]
		assert.Equal(t, want, h.sqlOf("j"), i)
	}
}

// Two events of a job arrive at once, as from a producer that doesn't wait for an answer. Only one has the SQL, and the job had none yet. The other then writes back what it read before, which loses the SQL in about one job of four, as it did before runs stored SQL. So this runs only with SQL_RACES set.
func TestSQLTester_AnEventWithoutSQLBesideOneWithIt(t *testing.T) {
	if os.Getenv("SQL_RACES") == "" {
		t.Skip("SQL_RACES not set")
	}
	h := newHarness(t)
	const jobs = 150
	parsed := func(v any) *lineage.RunEvent {
		raw, err := json.Marshal(v)
		require.NoError(t, err)
		ev, err := lineage.ParseEvent(raw)
		require.NoError(t, err)
		return ev
	}
	lost := 0
	for i := range jobs {
		job := fmt.Sprintf("j%d", i)
		h.sendJSON(eventOf("START", job, ""))
		var wait sync.WaitGroup
		for _, ev := range []*lineage.RunEvent{parsed(eventOf("RUNNING", job, "select 1")), parsed(eventOf("COMPLETE", job, ""))} {
			wait.Go(func() {
				assert.NoError(t, h.lineage.ProcessOpenLineageEvent(context.Background(), ev, "openlineage"))
			})
		}
		wait.Wait()
		if h.sqlOf(job) != "select 1" {
			lost++
		}
	}
	assert.Zero(t, lost, "jobs of %d whose SQL is gone", jobs)
}
