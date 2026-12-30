package dropbox

import (
	"context"
	"slices"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const cutShort = "The pipeline's max_items was reached before everything was read. Raise it to read the rest."

// nameCutShort names the containers of a type that a run whose listing a limit cut short sends empty, so that Marmot keeps what they held instead of taking it for removed. A Marmot that cannot keep it is not told.
func nameCutShort(ctx context.Context, result *pluginsdk.DiscoveryResult, reason string, containers []string, held ...string) {
	if !pluginsdk.AcceptsNotRead(ctx) {
		return
	}
	holds := map[string]bool{}
	for _, e := range result.Lineage {
		holds[e.Source] = holds[e.Source] || e.Type == "CONTAINS"
	}
	for _, a := range result.Assets {
		if holds[*a.MRN] || !slices.Contains(containers, a.Type) {
			continue
		}
		for _, t := range held {
			result.NotRead = append(result.NotRead, pluginsdk.NotRead{Under: *a.MRN, Type: t, Reason: reason})
		}
	}
}
