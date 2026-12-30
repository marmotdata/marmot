package runs

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/plugin"
)

// What a person's runs from before the zone found stays theirs, so a button to remove it here would fail at each press.
func TestNothingIsOfferedThatRunsWithoutTheZoneKeep(t *testing.T) {
	t.Parallel()
	e := newNotReadEnv(t)
	node, a, b := lab("node", "n"), lab("card", "a"), lab("card", "b")
	hidden := NotReadInput{Type: "card", Reason: "The cards could not be listed"}
	missing := func() (string, *plugin.MissingAssets) {
		t.Helper()
		last, _, err := e.service.ListRuns(t.Context(), e.pipeline, 1, 0)
		require.NoError(t, err)
		return last[0].ID, last[0].Summary.Missing
	}
	e.owner = "user:ana"
	e.harvest(t, harvest{assets: []CreateAssetInput{node, a, b}})
	e.owner = "user:ana/dev"
	// The first run of the zone says that the cards were not read, and the next only that there are none.
	for _, notRead := range [][]NotReadInput{{hidden}, nil} {
		said := e.harvest(t, harvest{assets: []CreateAssetInput{node}}, notRead...).Warnings
		require.NotEmpty(t, said)
		assert.Contains(t, said[0], "Runs of this pipeline without a zone still keep them")
		assert.NotContains(t, said[0], "remove-missing")
		_, offered := missing()
		assert.Nil(t, offered)
	}
	// One the zone has found itself is its own to remove, and the other still is not.
	e.harvest(t, harvest{assets: []CreateAssetInput{node, a}}, hidden)
	e.harvest(t, harvest{assets: []CreateAssetInput{node}}, hidden)
	id, offered := missing()
	require.NotNil(t, offered)
	assert.Equal(t, 1, offered.Count)
	assert.Equal(t, []plugin.MissingType{{Type: "card", Count: 1}}, offered.NoneOf)
	_, err := e.service.RemoveMissing(t.Context(), id, "ana")
	require.NoError(t, err)
	assert.True(t, e.has(t, *b.MRN))
}
