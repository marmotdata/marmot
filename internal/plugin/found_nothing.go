package plugin

import (
	"fmt"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/core/asset"
)

// holderTypes are the asset types that exist to hold others, so finding them alone usually means that the login may connect but not look inside.
var holderTypes = []string{"Catalog", "Cluster", "Database", "Keyspace", "Namespace", "Organization", "Project", "Schema", "Workspace"}

func isHolder(assetType string) bool {
	return slices.ContainsFunc(holderTypes, func(t string) bool { return strings.EqualFold(t, assetType) })
}

// FoundNothing says in one sentence that a plugin found nothing to catalog, or only what would hold it, with the likeliest cause. It returns "" when there is something, and when the plugin has already named what it could not read. leftOut is how many assets the pipeline's filter took away.
func FoundNothing(meta pluginsdk.Meta, config RawPluginConfig, result *DiscoveryResult, leftOut int) string {
	if result == nil || len(result.NotRead) > 0 {
		return ""
	}
	if len(result.Assets) == 0 {
		switch {
		case leftOut > 0:
			return fmt.Sprintf("The pipeline's filter leaves out everything Marmot found (%d): check its patterns.", leftOut)
		case len(result.Lineage)+len(result.Documentation)+len(result.Statistics)+len(result.RunHistory)+len(result.GlossaryTerms) > 0:
			return ""
		}
		return "Marmot found nothing to catalog: check that the pipeline points at the right place and that its login may list what is there, unless the source is empty."
	}
	if slices.ContainsFunc(result.Assets, func(a asset.Asset) bool { return !isHolder(a.Type) }) || !findsMoreThanHolders(meta) || switchedOff(meta, config) {
		return ""
	}
	first := result.Assets[0]
	what, them := "a "+strings.ToLower(first.Type), "it is"
	if first.Name != nil {
		what = "the " + strings.ToLower(first.Type) + " " + *first.Name
	}
	if more := len(result.Assets) - 1; more > 0 {
		what, them = fmt.Sprintf("%s and %d more like it", what, more), "they are"
	}
	if leftOut > 0 {
		return fmt.Sprintf("Marmot found %s, and the pipeline's filter leaves out all the rest (%d): check its patterns.", what, leftOut)
	}
	return fmt.Sprintf("Marmot found %s, but nothing inside: check that the login may list what is there, unless %s empty.", what, them)
}

// findsMoreThanHolders reports whether the plugin documents any asset type that isn't a holder. Redis, for one, catalogs its databases and nothing in them.
func findsMoreThanHolders(meta pluginsdk.Meta) bool {
	return slices.ContainsFunc(meta.AssetSchemas, func(s pluginsdk.AssetSchema) bool { return !isHolder(s.DisplayName) })
}

// switchedOff reports whether the pipeline turns off something the plugin does by default, as it may be what would be found inside.
func switchedOff(meta pluginsdk.Meta, config RawPluginConfig) bool {
	return slices.ContainsFunc(meta.ConfigSpec, func(f pluginsdk.ConfigField) bool {
		on, _ := f.Default.(bool)
		keys := SettingKeys(config, f.Name)
		return on && len(keys) > 0 && config[keys[0]] == false
	})
}
