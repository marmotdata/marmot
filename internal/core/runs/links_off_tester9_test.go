package runs

import (
	"testing"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// These tests are by someone who did not build the change.

// Links taken off stay off through a run that brings nothing new, one that brings news, a rename and a pipeline deleted and made anew.
func TestLinksTakenOffStayOffThroughRuns(t *testing.T) {
	t.Parallel()
	e, db := newScheduledEnv(t)
	in := func(text string, links ...string) CreateAssetInput {
		out := says(text, nil)
		for _, l := range links {
			out.ExternalLinks = append(out.ExternalLinks, map[string]string{"name": l, "url": "https://docs.example.com/" + l})
		}
		return out
	}
	names := func() (out []string) {
		for _, l := range e.find(t, warehouseOrders).ExternalLinks {
			out = append(out, l.Name)
		}
		return out
	}
	e.sends(t, "schedule:"+keptPipeline, "kept", in("A", "a", "b"))
	e.sends(t, "schedule:"+gonePipeline, "gone", in("B"))
	require.Equal(t, []string{"a", "b"}, names())
	id := e.find(t, warehouseOrders).ID
	require.NoError(t, e.assets.TakeLinksOff(t.Context(), id))
	_, err := e.assets.Contribute(t.Context(), id, "api:user:x", asset.RoleManual, asset.ContributionFields{ExternalLinks: []asset.ExternalLink{}}, true)
	require.NoError(t, err)
	_, err = e.assets.Update(t.Context(), id, asset.UpdateInput{ExternalLinks: []asset.ExternalLink{}})
	require.NoError(t, err)
	for range 3 {
		assert.Equal(t, "B", e.sends(t, "schedule:"+keptPipeline, "kept", in("A", "a", "b")), "the text does not change sides")
	}
	assert.Equal(t, "B", e.sends(t, "schedule:"+gonePipeline, "gone", in("B")))
	assert.Empty(t, names(), "nothing new")
	e.sends(t, "schedule:"+keptPipeline, "kept", in("news", "a", "b"))
	assert.Empty(t, names(), "a new text")
	e.sends(t, "schedule:"+keptPipeline, "renamed", in("news", "a", "b"))
	assert.Empty(t, names(), "renamed")
	_, err = db.Exec(t.Context(), `DELETE FROM ingestion_schedules WHERE id = $1`, keptPipeline)
	require.NoError(t, err)
	_, err = db.Exec(t.Context(), `INSERT INTO ingestion_schedules (id, name, plugin_id, cron_expression) VALUES ('00000000-0000-0000-0000-0000000000dd', 'renamed', 'postgresql', '')`)
	require.NoError(t, err)
	e.sends(t, "schedule:00000000-0000-0000-0000-0000000000dd", "renamed", in("news", "a", "b"))
	assert.Empty(t, names(), "deleted and made anew under the same name")
	e.sends(t, "schedule:00000000-0000-0000-0000-0000000000dd", "renamed", in("news", "a", "b", "c"))
	assert.Equal(t, []string{"c"}, names())
}

// Taking links off is not news from the pipeline, so its next run, in which only a number differs, must not put its text before that of the other.
func TestTakingLinksOffDoesNotChangeWhoseTextCounts(t *testing.T) {
	t.Parallel()
	e, _ := newScheduledEnv(t)
	in := func(rows int) CreateAssetInput {
		out := says("A", map[string]any{"row_count": rows})
		out.ExternalLinks = []map[string]string{{"name": "a", "url": "https://docs.example.com/a"}}
		return out
	}
	e.sends(t, "schedule:"+keptPipeline, "kept", in(1))
	e.sends(t, "schedule:"+gonePipeline, "gone", says("B", nil))
	require.Equal(t, "B", e.sends(t, "schedule:"+keptPipeline, "kept", in(2)), "a number is no news")
	require.NoError(t, e.assets.TakeLinksOff(t.Context(), e.find(t, warehouseOrders).ID))
	assert.Equal(t, "B", e.sends(t, "schedule:"+keptPipeline, "kept", in(3)))
	assert.Equal(t, "B", e.sends(t, "schedule:"+keptPipeline, "kept", in(4)))
}

// Two sources of one rank do not take turns over their links, and the one whose text shows brings its own new links.
func TestOnlyTheLinksOfOneOfTwoSourcesChange(t *testing.T) {
	t.Parallel()
	e, _ := newScheduledEnv(t)
	send := func(id, name, text string, links ...string) string {
		in := says(text, nil)
		for _, l := range links {
			in.ExternalLinks = append(in.ExternalLinks, map[string]string{"name": l, "url": "https://docs.example.com/" + l})
		}
		shown := e.sends(t, "schedule:"+id, name, in)
		for _, l := range e.find(t, warehouseOrders).ExternalLinks {
			shown += " " + l.Name
		}
		return shown
	}
	send(keptPipeline, "kept", "A", "a")
	require.Equal(t, "B b", send(gonePipeline, "gone", "B", "b"))
	for _, l := range []string{"a", "a2", "a3"} {
		assert.Equal(t, "B b", send(keptPipeline, "kept", "A", l), "the text and links of the other stay together")
	}
	assert.Equal(t, "B b2", send(gonePipeline, "gone", "B", "b2"))
	assert.Equal(t, "A, new a4", send(keptPipeline, "kept", "A, new", "a4"))
}
