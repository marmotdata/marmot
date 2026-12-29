package outline

import (
	"context"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// nameCutShort names the collections whose documents are all past max_documents, so that Marmot keeps their documents instead of taking them for removed. A Marmot that cannot keep them is not told.
func nameCutShort(ctx context.Context, result *pluginsdk.DiscoveryResult, cut []string) {
	if !pluginsdk.AcceptsNotRead(ctx) {
		return
	}
	for _, mrn := range cut {
		result.NotRead = append(result.NotRead, pluginsdk.NotRead{Under: mrn, Type: documentType, Reason: "The pipeline's max_documents was reached before every document was read. Raise it to read the rest."})
	}
}

// letGo names the collections or documents left out when some documents were not read or nothing else is sent. Marmot then keeps what it does not find, since it may be one of those, unless the run names it: an attach-only asset that no other source describes is withdrawn. It carries the MRN alone.
func letGo(ctx context.Context, result *pluginsdk.DiscoveryResult, assetType string, left []string) {
	// Marmot also keeps everything when a run sends nothing, as a login that lost its rights finds nothing either.
	if len(result.NotRead) == 0 && len(result.Assets) > 0 || !pluginsdk.AcceptsNotRead(ctx) {
		return
	}
	for _, mrn := range left {
		result.Assets = append(result.Assets, pluginsdk.Asset{MRN: &mrn, Type: assetType, Providers: []string{provider}, AttachOnly: true})
	}
}
