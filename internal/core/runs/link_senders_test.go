package runs

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/lineage"
)

// senders are who sent each link, beside the pipeline's name.
func (e *docsTestEnv) senders(t *testing.T) []string {
	t.Helper()
	return stringsOf(t, e.pool, `SELECT concat_ws(' ', type, declared_by, COALESCE(sent_by, 'nobody')) FROM lineage_edges ORDER BY 1`)
}

func TestALinkKeepsWhoseRunSentIt(t *testing.T) {
	t.Parallel()
	for name, wrap := range map[string]func(lineage.Service) lineage.Service{
		"together":   func(s lineage.Service) lineage.Service { return s },
		"one by one": func(s lineage.Service) lineage.Service { return oneByOne{s} },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newDocsTestEnv(t)
			e.service, _, _ = linkService(e.pool, wrap)
			feeds, both := []LineageInput{linkOf("FEEDS")}, []LineageInput{linkOf("FEEDS"), linkOf("DEPLOYS")}
			send := func(pipeline, owner string, links []LineageInput) *ProcessAssetsResponse {
				out, _ := e.run(t, pipeline, owner, docAssets, links, nil)
				return out
			}

			send("core", "user:ana", feeds)
			assert.Equal(t, []string{"FEEDS core user:ana"}, e.senders(t))
			send("core", "schedule:1", feeds)
			assert.Equal(t, []string{"FEEDS core schedule:1"}, e.senders(t))

			// Whoever pushes it as well, under the same name or their own, doesn't take that away, and what only they say is theirs
			send("core", "user:ana", both)
			send("mine", "user:ana", feeds)
			assert.Equal(t, []string{"DEPLOYS core user:ana", "FEEDS mine schedule:1"}, e.senders(t))

			before := stringsOf(t, e.pool, `SELECT xmin::text FROM lineage_edges ORDER BY type`)
			send("mine", "user:ana", feeds)
			assert.Equal(t, before, stringsOf(t, e.pool, `SELECT xmin::text FROM lineage_edges ORDER BY type`), "a link sent again as it is isn't written")

			// The link stays when the pipeline stops sending it, but no longer as something it read
			send("core", "schedule:1", nil)
			assert.Equal(t, []string{"DEPLOYS core user:ana", "FEEDS mine nobody"}, e.senders(t))
			send("mine", "user:ana", feeds)
			assert.Equal(t, []string{"DEPLOYS core user:ana", "FEEDS mine user:ana"}, e.senders(t))
		})
	}
}

func TestALinkFromBeforeGetsItsSenderWithTheNextRun(t *testing.T) {
	t.Parallel()
	e := newDocsTestEnv(t)
	e.run(t, "core", "schedule:1", docAssets, []LineageInput{linkOf("FEEDS")}, nil)
	_, err := e.pool.Exec(t.Context(), `UPDATE lineage_edges SET sent_by = NULL`)
	require.NoError(t, err)
	out, _ := e.run(t, "core", "schedule:1", docAssets, []LineageInput{linkOf("FEEDS")}, nil)
	assert.Equal(t, StatusUnchanged, out.Lineage[0].Status)
	assert.Equal(t, []string{"FEEDS core schedule:1"}, e.senders(t))
}

func TestDestroyPipeline_TakesItselfOffALinkThatStays(t *testing.T) {
	t.Parallel()
	e := newDocsTestEnv(t)
	e.run(t, "tables", "", docAssets, nil, nil)
	e.run(t, "core", "schedule:1", docAssets, []LineageInput{linkOf("FEEDS")}, nil)
	e.run(t, "mine", "user:ana", docAssets, []LineageInput{linkOf("FEEDS")}, nil)
	assert.Equal(t, []string{"FEEDS mine schedule:1"}, e.senders(t))
	_, err := e.service.DestroyPipeline(t.Context(), "core")
	require.NoError(t, err)
	assert.Equal(t, []string{"FEEDS mine nobody"}, e.senders(t))
}

// The previous release writes and reads the table without the column.
func TestAnEarlierReleaseWritesLinksBesideTheSender(t *testing.T) {
	t.Parallel()
	e := newDocsTestEnv(t)
	e.run(t, "core", "schedule:1", docAssets, []LineageInput{linkOf("DEPLOYS")}, nil)
	require.NoError(t, pgx.BeginFunc(t.Context(), e.pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `WITH ev AS (INSERT INTO lineage_events (event_id, event_time, event_type, event_data) VALUES (gen_random_uuid(), now(), 'DIRECT', '{}') RETURNING event_id)
			INSERT INTO lineage_edges (id, source_mrn, target_mrn, event_id, type, origin, job_mrn, declared_by, column_lineage) SELECT gen_random_uuid(), $1, $2, event_id, 'FEEDS', 'declared', NULL, 'core', NULL FROM ev`, customersMRN, ordersMRN)
		return err
	}))
	e.run(t, "core", "schedule:1", docAssets, []LineageInput{linkOf("DEPLOYS"), linkOf("FEEDS")}, nil)
	assert.Equal(t, []string{"DEPLOYS core schedule:1", "FEEDS core schedule:1"}, e.senders(t))
}
