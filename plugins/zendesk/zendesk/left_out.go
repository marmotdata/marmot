package zendesk

import (
	"context"
	"slices"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// leftOut is an asset the run leaves out because only some of the people who see what holds it may see it.
type leftOut struct{ parent, mrn, assetType string }

// takeBack makes Marmot let go of what earlier runs sent of the assets left out. It keeps what a container held when a run sends that container empty, unless the run names the asset, and an attach-only asset that no other source describes is withdrawn. It carries the MRN alone. A Marmot that knows neither rule removes what is no longer sent.
func takeBack(ctx context.Context, result *pluginsdk.DiscoveryResult, left []leftOut) {
	if !pluginsdk.AcceptsNotRead(ctx) {
		return
	}
	holds := map[string]bool{}
	for _, e := range result.Lineage {
		holds[e.Source] = holds[e.Source] || e.Type == "CONTAINS"
	}
	for _, l := range left {
		sent := slices.ContainsFunc(result.Assets, func(a pluginsdk.Asset) bool { return a.MRN != nil && *a.MRN == l.mrn })
		if l.parent != "" && !holds[l.parent] && !sent {
			result.Assets = append(result.Assets, pluginsdk.Asset{MRN: &l.mrn, Type: l.assetType, Providers: []string{provider}, AttachOnly: true})
		}
	}
}
