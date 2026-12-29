package discourse

import (
	"context"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// leftOut is an asset the run leaves out because only some people may see it.
type leftOut struct{ mrn, assetType string }

// letGo names what a run leaves out when it sends nothing else. Marmot keeps everything when a run sends nothing, as a login that lost its rights finds nothing either. An attach-only asset by its MRN alone is withdrawn with what was in it, and the rest stays.
func letGo(ctx context.Context, result *pluginsdk.DiscoveryResult, left []leftOut) {
	if len(result.Assets) > 0 || !pluginsdk.AcceptsNotRead(ctx) {
		return
	}
	sent := map[string]bool{}
	for _, l := range left {
		if !sent[l.mrn] {
			sent[l.mrn] = true
			result.Assets = append(result.Assets, pluginsdk.Asset{MRN: &l.mrn, Type: l.assetType, Providers: []string{provider}, AttachOnly: true})
		}
	}
}
