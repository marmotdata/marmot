package discourse

import (
	"strings"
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
	run := func(f *fake) []string {
		result, err := (&Source{noSleep: true}).Discover(pluginsdk.AcceptNotRead(t.Context()), f.config(nil))
		require.NoError(t, err)
		marks := marked(t, result)
		// Each fake has an address of its own, which is in the MRNs
		for i, m := range marks {
			marks[i] = m[strings.LastIndex(m, ".")+1:]
		}
		return marks
	}
	limited := "10"
	f := newFake(t)
	assert.Contains(t, run(f), limited)
	for name, limit := range map[string]any{"for some groups": true, "not sent": nil} {
		f = newFake(t)
		f.categories[0]["read_restricted"] = limit
		assert.NotContains(t, run(f), limited, name)
	}
}
