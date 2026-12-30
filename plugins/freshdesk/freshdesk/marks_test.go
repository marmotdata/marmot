package freshdesk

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
	run := func(f *fakeFreshdesk) []string {
		result, err := (f.source()).Discover(pluginsdk.AcceptNotRead(t.Context()), f.config(nil))
		require.NoError(t, err)
		return marked(t, result)
	}
	limited := mrnOf("solution-article", "31")
	f := newFake(t)
	assert.Contains(t, run(f), limited)
	for name, limit := range map[string]any{"some companies": 4, "not sent": nil} {
		f = newFake(t)
		f.override(get("/api/v2/solutions/categories/11/folders", []obj{{"id": 21, "name": "Accounts", "visibility": limit, "sub_folders_count": 1}}))
		assert.NotContains(t, run(f), limited, name)
	}
}
