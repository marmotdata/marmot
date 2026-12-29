package atlassian

import (
	"context"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// leftOut is an asset the run leaves out because only some of the people who see what holds it may see it.
type leftOut struct{ mrn, assetType, provider string }

// letGo names the assets left out when part of the source was not read or nothing else is sent. Marmot then keeps what it does not find, since it may be in that part, unless the run names it: an attach-only asset that no other source describes is withdrawn, and what it held was read. It carries the MRN alone.
func letGo(ctx context.Context, result *pluginsdk.DiscoveryResult, left []leftOut) {
	// Marmot also keeps everything when a run sends nothing, as a login that lost its rights finds nothing either.
	if len(result.NotRead) == 0 && len(result.Assets) > 0 || !pluginsdk.AcceptsNotRead(ctx) {
		return
	}
	sent := map[string]bool{}
	for _, a := range result.Assets {
		sent[*a.MRN] = true
	}
	for _, l := range left {
		if !sent[l.mrn] {
			sent[l.mrn] = true
			result.Assets = append(result.Assets, pluginsdk.Asset{MRN: &l.mrn, Type: l.assetType, Providers: []string{l.provider}, AttachOnly: true})
		}
	}
}
