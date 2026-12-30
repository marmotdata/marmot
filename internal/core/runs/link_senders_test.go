package runs

import (
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/plugin"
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

			// The link stays when the pipeline stops sending it, as what the one who still sends it says
			send("core", "schedule:1", nil)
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
	assert.Equal(t, []string{"FEEDS mine user:ana"}, e.senders(t))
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

// Whoever sends a pipeline's link as well and then no more, in whatever spelling, leaves the pipeline's.
func TestALinkSentInAnotherSpellingIsTheSameLink(t *testing.T) {
	t.Parallel()
	for _, tc := range [][3]string{{"FEEDS", "feeds", "FEEDS"}, {"feeds", "FEEDS", "FEEDS"}, {"FEEDS", " FEEDS", "FEEDS"}, {"DIRECT", "", "DIRECT"}, {"", "DIRECT", "DIRECT"}, {"CONTAINS", "contaıns", "CONTAINS"}} {
		for _, how := range []string{stops, destroyed} {
			t.Run(fmt.Sprintf("%q as %q %s", tc[0], tc[1], how), func(t *testing.T) {
				t.Parallel()
				e := newDocsTestEnv(t)
				e.run(t, "tables", "", docAssets, nil, nil)
				e.run(t, "core", "schedule:1", docAssets, []LineageInput{linkOf(tc[0])}, nil)
				e.run(t, "mine", "user:ana", docAssets, []LineageInput{linkOf(tc[1])}, nil)
				assert.Equal(t, []string{tc[2] + " mine schedule:1"}, e.senders(t))
				if how == stops {
					e.run(t, "mine", "user:ana", docAssets, nil, nil)
				} else {
					_, err := e.service.DestroyPipeline(t.Context(), "mine")
					require.NoError(t, err)
				}
				assert.Equal(t, []string{tc[2] + " core schedule:1"}, e.senders(t))
			})
		}
	}
}

// A run that still goes or ended badly has sent its links too.
func TestALinkStaysForARunThatDidNotComplete(t *testing.T) {
	t.Parallel()
	for _, end := range []plugin.RunStatus{plugin.StatusRunning, plugin.StatusFailed, plugin.StatusCancelled} {
		t.Run(string(end), func(t *testing.T) {
			t.Parallel()
			e := newDocsTestEnv(t)
			e.run(t, "tables", "", docAssets, nil, nil)
			run, err := e.service.StartRunAs(t.Context(), "core", "postgresql", "tester", "schedule:1", plugin.RawPluginConfig{})
			require.NoError(t, err)
			_, err = e.service.ProcessEntities(ReadInFull(t.Context()), run.RunID, docAssets, []LineageInput{linkOf("FEEDS")}, nil, nil, nil, "core", "postgresql")
			require.NoError(t, err)
			if end != plugin.StatusRunning {
				require.NoError(t, e.service.CompleteRun(t.Context(), run.RunID, end, &plugin.RunSummary{}, "x"))
			}
			e.run(t, "mine", "user:ana", docAssets, []LineageInput{linkOf("FEEDS")}, nil)
			e.run(t, "mine", "user:ana", docAssets, nil, nil)
			assert.Equal(t, []string{"FEEDS core schedule:1"}, e.senders(t))

			// Once it completes a run without it, the link goes
			e.run(t, "core", "schedule:1", docAssets, nil, nil)
			if end != plugin.StatusRunning {
				assert.Empty(t, e.senders(t))
			}
		})
	}
}

// What an account declared outside a run stays when a pipeline that sent the same stops, and no longer as read by it.
func TestALinkSomebodyDeclaredStaysWithoutThePipeline(t *testing.T) {
	t.Parallel()
	e := newDocsTestEnv(t)
	e.run(t, "core", "schedule:1", docAssets, []LineageInput{linkOf("FEEDS")}, nil)
	_, err := e.lineage.CreateDeclaredLineage(lineage.WithSender(t.Context(), "user:ana"), customersMRN, ordersMRN, "FEEDS", "", "Ana Lopez", nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"FEEDS Ana Lopez schedule:1"}, e.senders(t))
	e.run(t, "core", "schedule:1", docAssets, nil, nil)
	assert.Equal(t, []string{"FEEDS Ana Lopez nobody"}, e.senders(t))
}
