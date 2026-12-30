package github

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// marked returns the assets whose texts the run says everybody around them may read, and checks that they are the ones it sends a text of.
func marked(t *testing.T, result *pluginsdk.DiscoveryResult) []string {
	t.Helper()
	marks, texts := []string{}, []string{}
	for _, s := range result.Statistics {
		if s.MetricName == "marmot.text.open" {
			assert.InDelta(t, 1, s.Value, 0)
			marks = append(marks, s.AssetMRN)
		}
	}
	for _, d := range result.Documentation {
		texts = append(texts, d.MRN)
	}
	require.ElementsMatch(t, texts, marks)
	return marks
}

func TestOnlyATextThatEverybodyAroundItMayReadIsMarked(t *testing.T) {
	f := orgFixture(t)
	assert.Equal(t, []string{"mrn://asset/repository/github/acme.pipelines"}, marked(t, discover(t, f, nil)), "a private repository that the pipeline includes")
	assert.Empty(t, marked(t, discover(t, f, map[string]any{"include_private": false})), "one it leaves out")
}
