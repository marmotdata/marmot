package assets

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Every step of changing tags on a kept asset's page, by two people, with a tag from the CLI or an agent.
func TestTester5_TagsOnAKeptAssetsPage(t *testing.T) {
	e := newPageEnv(t)
	e.run("old", "new")
	id := e.table("old").ID
	_, err := e.svc.AddTag(t.Context(), id, "agent")
	require.NoError(t, err)
	e.leave("old")
	for _, step := range []struct {
		who        string
		sent, want []string
	}{
		{pageAna, []string{"raw", "agent", "ana"}, []string{"raw", "agent", "ana"}},
		{pageBob, []string{"raw", "agent", "bob"}, []string{"raw", "agent", "ana", "bob"}},
		{pageBob, []string{"agent", "ana", "bob"}, []string{"agent", "ana", "bob"}},
		{pageAna, []string{"agent", "bob"}, []string{"agent", "bob"}},
		{pageBob, []string{"agent"}, []string{"agent"}},
	} {
		e.as(step.who, e.h.updateAsset, id, map[string]any{"tags": step.sent})
		assert.ElementsMatch(t, step.want, e.table("old").Tags, "%v sent %v", step.who, step.sent)
	}

	// The source sends it again, stops and sends it once more: a person's tag is still on it.
	e.run("old", "new")
	e.run("new")
	e.run("old", "new")
	assert.Contains(t, e.table("old").Tags, "agent")
	_, err = e.svc.RemoveTag(t.Context(), id, "agent")
	require.NoError(t, err)
	e.run("new")
	_, err = e.svc.Get(t.Context(), id)
	assert.Error(t, err, "nobody's word is left on it")
}

func TestTester5_AMergeKeepsTheNameOfTheAssetYouKeep(t *testing.T) {
	for _, tagged := range []bool{false, true} {
		t.Run(map[bool]string{false: "not edited before", true: "edited before"}[tagged], func(t *testing.T) {
			e := newPageEnv(t)
			e.run("old", "new")
			into := e.table("old").ID
			if tagged {
				e.as(pageAna, e.h.updateAsset, into, map[string]any{"tags": []string{"raw", "month-end"}})
			}
			e.as(pageAna, e.h.upsertByMRN, "", map[string]any{"mrn": "mrn://asset/table/postgresql/wh.raw.hand", "name": "hand", "type": "Table", "providers": []string{"PostgreSQL"}, "tags": []string{"mine"}})
			merged, err := e.svc.Merge(t.Context(), e.table("hand").ID, into)
			require.NoError(t, err)
			t.Logf("the name becomes %q", *merged.Name)
			if tagged {
				assert.Equal(t, "old", *merged.Name)
				assert.Subset(t, merged.Tags, []string{"month-end", "mine"})
			}
			e.run("new")
			a := e.table("old")
			assert.Contains(t, a.Tags, "mine", "what she made by hand is hers when the source stops")
			assert.NotEmpty(t, *a.Name)
		})
	}
}
