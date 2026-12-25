package outline

import (
	"context"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// nameCutShort names the collections that max_documents cut short and that the run sends empty, so that Marmot keeps their documents instead of taking them for removed. A Marmot that cannot keep them is not told.
func nameCutShort(ctx context.Context, result *pluginsdk.DiscoveryResult, cut []string) {
	if !pluginsdk.AcceptsNotRead(ctx) {
		return
	}
	holds := map[string]bool{}
	for _, e := range result.Lineage {
		holds[e.Source] = holds[e.Source] || e.Type == "CONTAINS"
	}
	for _, mrn := range cut {
		if !holds[mrn] {
			result.NotRead = append(result.NotRead, pluginsdk.NotRead{Under: mrn, Type: documentType, Reason: "The pipeline's max_documents was reached before every document was read. Raise it to read the rest."})
		}
	}
}
