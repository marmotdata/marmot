package trello

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// marked returns the assets whose texts the run says everybody around them may read, and checks that every other text it sends says why it isn't one.
func marked(t *testing.T, result *pluginsdk.DiscoveryResult) []string {
	t.Helper()
	marks, texts := []string{}, []string{}
	for _, s := range result.Statistics {
		if s.MetricName == "marmot.text.open" {
			assert.InDelta(t, 1, s.Value, 0)
			marks = append(marks, s.AssetMRN)
		}
	}
	closed := map[string]bool{}
	for _, a := range result.Assets {
		closed[*a.MRN] = a.Metadata["text_closed_reason"] != nil
	}
	for _, d := range result.Documentation {
		if !closed[d.MRN] {
			texts = append(texts, d.MRN)
		}
	}
	require.ElementsMatch(t, texts, marks, "a text is marked, or its asset says why not")
	return marks
}

func TestOnlyATextThatEverybodyAroundItMayReadIsMarked(t *testing.T) {
	run := func(f *fake) []string { return marked(t, discover(t, f, map[string]any{"workspaces": []any{wsData}})) }
	limited := "mrn://asset/board/trello/" + bInc
	f := newFake(t)
	assert.Contains(t, run(f), limited)
	for name, limit := range map[string]any{"private": map[string]any{"permissionLevel": "private"}, "not sent": nil} {
		f = newFake(t)
		f.boards[0]["prefs"] = limit
		assert.NotContains(t, run(f), limited, name)
	}
}

// A login belongs to workspaces of a few people too, and only the members of a workspace see what the whole of it may.
func TestATextIsMarkedOnlyInAWorkspaceThatThePipelineNames(t *testing.T) {
	f := newFake(t)
	f.workspaces[0]["desc"] = "Pipelines.\nDatasets."
	assert.Empty(t, marked(t, discover(t, f, nil)))
	assert.ElementsMatch(t, []string{mrnDataWS, mrnInc}, marked(t, discover(t, f, map[string]any{"workspaces": []any{wsData}})))
	f.boards[0]["prefs"] = map[string]any{"permissionLevel": "public"}
	assert.Equal(t, []string{mrnInc}, marked(t, discover(t, f, nil)), "everybody may see a public board")
}
