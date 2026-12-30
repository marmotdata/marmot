package discourse

import (
	"context"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// leftOut is an asset the run leaves out because only some people may see it.
type leftOut struct{ mrn, assetType string }

// letGo names what a run leaves out when it sends nothing else of that type. Marmot keeps every asset of a type that a run sends none of, as a login that lost its rights finds none either. An attach-only asset by its MRN alone is withdrawn with what was in it, and the rest stays.
func letGo(ctx context.Context, result *pluginsdk.DiscoveryResult, left []leftOut) {
	if !pluginsdk.AcceptsNotRead(ctx) {
		return
	}
	sent, types := map[string]bool{}, map[string]bool{}
	for _, a := range result.Assets {
		sent[*a.MRN], types[a.Type] = true, true
	}
	for _, l := range left {
		if !sent[l.mrn] && !types[l.assetType] {
			sent[l.mrn] = true
			result.Assets = append(result.Assets, pluginsdk.Asset{MRN: &l.mrn, Type: l.assetType, Providers: []string{provider}, AttachOnly: true})
		}
	}
}
