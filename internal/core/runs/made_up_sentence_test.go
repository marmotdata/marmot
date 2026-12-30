package runs

import (
	"testing"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Plugins used to make up a sentence for what has no description. It goes at the first run of a version that sends none, and what people wrote stays.
func TestAMadeUpSentenceGoesWhenThePluginStopsSendingIt(t *testing.T) {
	env, _ := newWrittenEnv(t)
	_, table := movedView("table")
	table.PreviousMRNs = nil
	sentence := "PostgreSQL view raw.v in database wh"
	table.Description = &sentence
	env.run(t, "warehouse", []CreateAssetInput{table}, nil)
	before := env.find(t, *table.MRN)
	require.NotNil(t, before.Description)
	require.Equal(t, sentence, *before.Description)
	words := "Ask Ana before you use it"
	_, err := env.assets.Update(t.Context(), before.ID, asset.UpdateInput{UserDescription: &words})
	require.NoError(t, err)

	table.Description = nil
	env.run(t, "warehouse", []CreateAssetInput{table}, nil)
	after := env.find(t, *table.MRN)
	assert.Empty(t, after.Description)
	require.NotNil(t, after.UserDescription)
	assert.Equal(t, words, *after.UserDescription)

	comment := "Customers with an order this year"
	table.Description = &comment
	env.run(t, "warehouse", []CreateAssetInput{table}, nil)
	assert.Equal(t, comment, *env.find(t, *table.MRN).Description)
}
