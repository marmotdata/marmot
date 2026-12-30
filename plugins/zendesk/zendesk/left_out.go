package zendesk

import (
	"context"
	"slices"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// leftOut is an asset the run leaves out because only some of the people who see what holds it may see it.
type leftOut struct{ mrn, assetType string }

// takeBack makes Marmot let go of what earlier runs sent of the assets left out. It keeps what a container held when a run sends that container empty, and every asset of a type that a run sends none of, unless the run names the asset, and an attach-only asset that no other source describes is withdrawn. It carries the MRN alone. A Marmot that knows neither rule removes what is no longer sent.
func takeBack(ctx context.Context, result *pluginsdk.DiscoveryResult, left []leftOut, containers ...string) {
	if !pluginsdk.AcceptsNotRead(ctx) {
		return
	}
	holds, sent, types := map[string]bool{}, map[string]bool{}, map[string]bool{}
	for _, e := range result.Lineage {
		holds[e.Source] = holds[e.Source] || e.Type == "CONTAINS"
	}
	// What is left out may have been in any of the containers that are empty now.
	empty := false
	for _, a := range result.Assets {
		sent[*a.MRN], types[a.Type] = true, true
		empty = empty || slices.Contains(containers, a.Type) && !holds[*a.MRN]
	}
	for _, l := range left {
		if (empty || !types[l.assetType]) && !sent[l.mrn] {
			sent[l.mrn] = true
			result.Assets = append(result.Assets, pluginsdk.Asset{MRN: &l.mrn, Type: l.assetType, Providers: []string{provider}, AttachOnly: true})
		}
	}
}
