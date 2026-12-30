package atlassian

import (
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// openTexts returns the assets whose texts the run says everybody around them may read, and checks that every other text it sends says why it isn't one.
func openTexts(t *testing.T, result *pluginsdk.DiscoveryResult) []string {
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
	run := func(f *fakeAtlassian) []string {
		marks := openTexts(t, f.discoverUnread(t, map[string]any{"include_jira": false, "spaces": []string{"ENG"}}))
		// Each fake has an address of its own, which is in the MRNs
		for i, m := range marks {
			marks[i] = m[strings.LastIndex(m, ".")+1:]
		}
		return marks
	}
	limited := "p-run"
	f := newFake(t)
	assert.Contains(t, run(f), limited)
	for name, limit := range map[string]any{"limited": "VIEW_RESTRICTED", "unknown": "SOMETHING_NEW"} {
		f = newFake(t)
		f.states = map[string]string{"pages/p-run": limit.(string)}
		assert.NotContains(t, run(f), limited, name)
	}
}

// Confluence and Jira don't tell who may open a whole space or company-managed project, so a login that sees one of its own must not open it to all.
func TestATextIsMarkedOnlyInASpaceOrProjectThatThePipelineNames(t *testing.T) {
	f := newFake(t)
	result := f.discoverUnread(t, nil)
	assert.NotEmpty(t, result.Documentation)
	assert.Empty(t, openTexts(t, result), "nothing is named")
	for _, m := range openTexts(t, f.discoverUnread(t, map[string]any{"spaces": []string{"ENG"}})) {
		assert.Contains(t, m, "/page/confluence/")
	}
	assert.NotEmpty(t, openTexts(t, f.discoverUnread(t, map[string]any{"spaces": []string{"ENG"}})))
	issues := openTexts(t, f.discoverUnread(t, map[string]any{"projects": []string{"ENG"}}))
	assert.NotEmpty(t, issues)
	for _, m := range issues {
		assert.Contains(t, m, "/issue/jira/")
	}
}
