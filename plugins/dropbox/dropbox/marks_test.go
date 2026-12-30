package dropbox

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
	run := func(f *fake) []string {
		result, err := runDiscover(t, f, tokenConfig(map[string]any{"folders": []any{"/Policies"}}))
		require.NoError(t, err)
		return marked(t, result)
	}
	limited := mTerms
	f := newFake(t)
	f.account()
	f.restrictLegal(`"access_inheritance":{".tag":"inherit"}`)
	assert.Contains(t, run(f), limited)
	for name, limit := range map[string]any{"its own members": `"access_inheritance":{".tag":"no_inherit"}`, "not known here": `"access_inheritance":{".tag":"other"}`} {
		f = newFake(t)
		f.account()
		f.restrictLegal(limit.(string))
		assert.NotContains(t, run(f), limited, name)
	}
}

// An account adds every folder that somebody shares with it, also one shared with three people.
func TestATextInASharedFolderIsMarkedOnlyWhenThePipelineNamesTheFolder(t *testing.T) {
	f := newFake(t)
	f.account()
	result, err := runDiscover(t, f, tokenConfig(map[string]any{"folders": []any{"/Policies"}}))
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{mGuide, mNotes, mTerms}, marked(t, result), "/Handbook is shared with the account and not named")
	result, err = runDiscover(t, f, tokenConfig(map[string]any{"folders": []any{"/Policies", "/handbook/"}}))
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{mGuide, mNotes, mTerms, mWelcome}, marked(t, result))
	assert.Empty(t, (&discovery{config: &Config{Folders: []string{"/"}}}).namedAbove("/handbook/welcome.md", ""), "/ is all that the account sees")
}
