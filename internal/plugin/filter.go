package plugin

import (
	"slices"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdocs"
	"github.com/marmotdata/marmot/internal/core/lineage"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// IsClosed reports whether a run sent an asset by its MRN alone, only to add to it: the plugin leaves it out, so what the pipeline said of it before leaves the catalog.
func IsClosed(a asset.Asset) bool {
	return a.AttachOnly && (a.Name == nil || *a.Name == "")
}

// Catalogued lists the assets of a result without those it only names as closed.
func Catalogued(result *DiscoveryResult) []asset.Asset {
	return slices.DeleteFunc(slices.Clone(result.Assets), IsClosed)
}

// FilterDiscoveryResult filters a DiscoveryResult based on the Filter in the config.
// It filters assets by name, then removes lineage, documentation, statistics, and
// run history entries that reference excluded assets. It returns how many assets it removed.
func FilterDiscoveryResult(result *DiscoveryResult, rawConfig RawPluginConfig) int {
	if result == nil {
		return 0
	}

	base, err := UnmarshalPluginConfig[BaseConfig](rawConfig)
	if err != nil || base.Filter == nil {
		return 0
	}

	filter := *base.Filter
	if len(filter.Include) == 0 && len(filter.Exclude) == 0 {
		return 0
	}

	// Filter assets by name and collect included MRNs
	includedMRNs := make(map[string]struct{})
	filteredAssets := make([]asset.Asset, 0, len(result.Assets))
	for _, a := range result.Assets {
		name := ""
		if a.Name != nil {
			name = *a.Name
		}
		// One that is closed has no name to judge it by.
		if IsClosed(a) || pluginsdk.ShouldIncludeResource(name, filter) {
			filteredAssets = append(filteredAssets, a)
			if a.MRN != nil {
				includedMRNs[*a.MRN] = struct{}{}
			}
		}
	}
	leftOut := len(result.Assets) - len(filteredAssets)
	result.Assets = filteredAssets

	// Filter lineage: keep edges where both source and target are included
	filteredLineage := make([]lineage.LineageEdge, 0, len(result.Lineage))
	for _, edge := range result.Lineage {
		_, srcOK := includedMRNs[edge.Source]
		_, tgtOK := includedMRNs[edge.Target]
		if srcOK && tgtOK {
			filteredLineage = append(filteredLineage, edge)
		}
	}
	result.Lineage = filteredLineage

	// Filter documentation
	filteredDocs := make([]assetdocs.Documentation, 0, len(result.Documentation))
	for _, doc := range result.Documentation {
		if _, ok := includedMRNs[doc.MRN]; ok {
			filteredDocs = append(filteredDocs, doc)
		}
	}
	result.Documentation = filteredDocs

	// Filter statistics
	filteredStats := make([]Statistic, 0, len(result.Statistics))
	for _, stat := range result.Statistics {
		if _, ok := includedMRNs[stat.AssetMRN]; ok {
			filteredStats = append(filteredStats, stat)
		}
	}
	result.Statistics = filteredStats

	// Filter run history
	filteredHistory := make([]AssetRunHistory, 0, len(result.RunHistory))
	for _, rh := range result.RunHistory {
		if _, ok := includedMRNs[rh.AssetMRN]; ok {
			filteredHistory = append(filteredHistory, rh)
		}
	}
	result.RunHistory = filteredHistory
	return leftOut
}
