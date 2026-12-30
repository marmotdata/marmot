package alation

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTextsStayClosedUnlessTheAccountSeesOnlyWhatEveryoneMay(t *testing.T) {
	base := seeded().start(t)
	closed, open := discover(t, config(base, nil)), discover(t, config(base, map[string]any{"include_limited": true}))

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
