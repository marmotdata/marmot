package productboard

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTextsStayClosedUnlessTheAccountSeesOnlyWhatEveryoneMay(t *testing.T) {
	f := newFake(t)
	run := func(limited bool) *pluginsdk.DiscoveryResult {
		res, err := f.source().Discover(t.Context(), pluginsdk.RawConfig{"token": testToken, "include_limited": limited})
		require.NoError(t, err)
		return res
	}
	closed, open := run(false), run(true)
	for _, a := range open.Assets {
		if *a.MRN == mrnOf("feature", idOneClick) {
			assert.Equal(t, "Why Returning buyers drop off at the card form. Ask Ada or write to [email removed]. - Saved cards - See [the spec](https://example.com/spec)", *a.Description)
		}
	}

	for _, res := range []*pluginsdk.DiscoveryResult{closed, open} {
		require.NotEmpty(t, res.Documentation)
		reasons, marks := map[string]any{}, map[string]float64{}
		described := map[string]bool{}
		for _, a := range res.Assets {
			reasons[*a.MRN] = a.Metadata["text_closed_reason"]
			described[*a.MRN] = a.Description != nil
		}
		for _, s := range res.Statistics {
			if s.MetricName == "marmot.text.open" {
				marks[s.AssetMRN] = s.Value
			}
		}
		for _, d := range res.Documentation {
			if res == open {
				assert.True(t, described[d.MRN], d.MRN)
				assert.Nil(t, reasons[d.MRN], d.MRN)
				assert.Equal(t, 1.0, marks[d.MRN], d.MRN)
			} else {
				assert.False(t, described[d.MRN], "%s: the description is the start of the text", d.MRN)
				assert.Contains(t, reasons[d.MRN], "include_limited", d.MRN)
				assert.Empty(t, marks, d.MRN)
			}
		}
	}
}
