package zendesk

import (
	"encoding/json"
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
	all, some := json.RawMessage("null"), json.RawMessage("7")
	b := newBuilder(&Config{IncludeContent: true}, account{subdomain: "acme"})
	b.addHelpCenter(helpCenter{
		brand:    brand{ID: 1, Name: "Acme"},
		sections: []section{{ID: 21, Name: "Mixed"}},
		articles: []article{
			{ID: 31, SectionID: 21, Title: "For all", Body: "Open", UserSegmentID: all},
			{ID: 32, SectionID: 21, Title: "For some", Body: "Limited", UserSegmentID: some},
			{ID: 33, SectionID: 21, Title: "Not known", Body: "Unknown"},
		},
	}, nil)
	assert.Equal(t, []string{mrnOf("article", "31")}, marked(t, b.result))
}
