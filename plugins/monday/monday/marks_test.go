package monday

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
	run := func(f *fake) []string { return marked(t, discover(t, f, pluginsdk.RawConfig{"token": testToken})) }
	limited := "mrn://asset/board/monday/2001"
	f := newFake(t)
	assert.Contains(t, run(f), limited)
	for name, limit := range map[string]any{"private": "private", "not sent": nil} {
		f = newFake(t)
		f.board("2001")["board_kind"] = limit
		assert.NotContains(t, run(f), limited, name)
	}
}
