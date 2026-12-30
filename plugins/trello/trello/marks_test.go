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

// described returns the assets that carry a description, which search and models read.
func described(result *pluginsdk.DiscoveryResult) []string {
	out := []string{}
	for _, a := range result.Assets {
		if a.Description != nil {
			out = append(out, *a.MRN)
		}
	}
	return out
}

// Whoever names a workspace only narrows what is read, and only its members see what the whole of it may.
func TestNamingAWorkspaceOpensNoText(t *testing.T) {
	f := newFake(t)
	r := discover(t, f, map[string]any{"workspaces": []any{wsData}})
	assert.Empty(t, marked(t, r))
	assert.Empty(t, described(r), "no part of a closed text stands in a description")
	assert.Len(t, r.Documentation, 2)
}

func TestATextThatMoreThanTheWorkspaceMaySeeIsMarked(t *testing.T) {
	for level, open := range map[string]bool{"public": true, "enterprise": true, "org": false, "something new": false} {
		f := newFake(t)
		f.boards[0]["prefs"] = map[string]any{"permissionLevel": level}
		r := discover(t, f, nil)
		if open {
			assert.Equal(t, []string{mrnInc}, marked(t, r), level)
			assert.Contains(t, described(r), mrnInc, level)
		} else {
			assert.Empty(t, marked(t, r), level)
			assert.NotContains(t, described(r), mrnInc, level)
		}
	}
	for level, open := range map[string]bool{"public": true, "private": false} {
		f := newFake(t)
		f.workspaces[0]["desc"] = "Pipelines.\nDatasets."
		f.workspaces[0]["prefs"] = map[string]any{"permissionLevel": level}
		r := discover(t, f, nil)
		assert.Contains(t, f.requests[0].Query.Get("fields"), "prefs")
		if open {
			assert.Equal(t, []string{mrnDataWS}, marked(t, r), "its boards have levels of their own")
			assert.Contains(t, described(r), mrnDataWS)
		} else {
			assert.Empty(t, marked(t, r))
			assert.NotContains(t, described(r), mrnDataWS)
		}
	}
}

func TestIncludeLimitedOpensEveryTextAndCataloguesNothingMore(t *testing.T) {
	f := newFake(t)
	f.workspaces[0]["desc"] = "Pipelines.\nDatasets."
	config := map[string]any{"include_limited": true}
	r := discover(t, f, config)
	assert.ElementsMatch(t, []string{mrnDataWS, mrnInc}, marked(t, r))
	assert.ElementsMatch(t, []string{mrnDataWS, mrnInc, mrnCal}, described(r))
	for name, limit := range map[string]any{"private": map[string]any{"permissionLevel": "private"}, "not sent": nil} {
		f.boards[0]["prefs"] = limit
		assert.False(t, hasAsset(discover(t, f, config), mrnInc), name)
	}
}
