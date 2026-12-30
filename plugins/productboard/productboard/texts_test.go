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

	for _, res := range []*pluginsdk.DiscoveryResult{closed, open} {
		require.NotEmpty(t, res.Documentation)
		reasons, marks := map[string]any{}, map[string]float64{}
		for _, a := range res.Assets {
			reasons[*a.MRN] = a.Metadata["text_closed_reason"]
		}
		for _, s := range res.Statistics {
			if s.MetricName == "marmot.text.open" {
				marks[s.AssetMRN] = s.Value
			}
		}
		for _, d := range res.Documentation {
			if res == open {
				assert.Nil(t, reasons[d.MRN], d.MRN)
				assert.Equal(t, 1.0, marks[d.MRN], d.MRN)
			} else {
				assert.Contains(t, reasons[d.MRN], "include_limited", d.MRN)
				assert.Empty(t, marks, d.MRN)
			}
		}
	}
}
