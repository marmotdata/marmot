package box

import (
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// openMark is the statistic that tells Marmot that everybody may read the texts of an asset. It keeps those without it closed to search and assistants.
const openMark = "marmot.text.open"

// closedReason says what opens a text whose readers the plugin does not know.
const closedReason = "Marmot signs in to Box as a person, who may see more than everyone, and Box does not say who else may see the document. Use an app with client credentials, whose service account sees only the folders shared with it, or turn on include_limited if everyone may see what this person sees."

// sayWhoMaySee marks the texts that everybody may see, and says on the asset of any other what opens it. For an open one, why is empty.
func sayWhoMaySee(result *pluginsdk.DiscoveryResult, includeLimited bool, why func(mrn string) string) {
	closed := map[string]string{}
	for _, d := range result.Documentation {
		if reason := why(d.MRN); reason != "" && !includeLimited {
			closed[d.MRN] = reason
			continue
		}
		result.Statistics = append(result.Statistics, pluginsdk.Statistic{AssetMRN: d.MRN, MetricName: openMark, Value: 1})
	}
	if len(closed) == 0 {
		return
	}
	for i := range result.Assets {
		if reason := closed[*result.Assets[i].MRN]; reason != "" {
			result.Assets[i].Metadata["text_closed_reason"] = reason
		}
	}
	log.Warn().Int("texts", len(closed)).Msg("Search and assistants leave some texts closed, as Box does not say who may see them. The metadata of each asset says what opens it")
}
