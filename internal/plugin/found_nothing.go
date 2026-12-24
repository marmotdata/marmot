package plugin

import (
	"fmt"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/core/asset"
)

// outerTypes are the asset types that hold a database's tables, so finding them alone usually means that the login may connect but not look inside. innerTypes are what they may hold besides, or have next to them.
var (
	outerTypes = []string{"Bucket", "Catalog", "Cluster", "Database", "Dataset", "Instance", "Keyspace"}
	innerTypes = []string{"Namespace", "Schema", "Warehouse", "Workgroup", "Work Group"}
)

func isOneOf(types []string, assetType string) bool {
	return slices.ContainsFunc(types, func(t string) bool { return strings.EqualFold(t, assetType) })
}

// FoundNothing says in one sentence that a plugin found nothing to catalog, or only what would hold it, with the likeliest cause. It returns "" when there is something, and when the plugin has already named what it could not read. leftOut is how many assets the pipeline's filter took away.
func FoundNothing(meta pluginsdk.Meta, config RawPluginConfig, result *DiscoveryResult, leftOut int) string {
	if result == nil || len(result.NotRead) > 0 {
		return ""
	}
	if len(result.Assets) == 0 {
		switch {
		case leftOut > 0:
			return fmt.Sprintf("The pipeline's filter leaves out every asset Marmot found (%d): check its patterns.", leftOut)
		case len(result.Lineage)+len(result.Documentation)+len(result.Statistics)+len(result.RunHistory)+len(result.GlossaryTerms) > 0:
			return ""
		}
		if hasFilter(config) {
			// Some plugins filter while they read, so what they left out is not in leftOut.
			return "Marmot found nothing to catalog: check that the pipeline points at the right place, that its filter leaves something in and that its login may list what is there, unless the source is empty."
		}
		return "Marmot found nothing to catalog: check that the pipeline points at the right place and that its login may list what is there, unless the source is empty."
	}
	outer := slices.IndexFunc(result.Assets, func(a asset.Asset) bool { return isOneOf(outerTypes, a.Type) })
	other := slices.ContainsFunc(result.Assets, func(a asset.Asset) bool { return !isOneOf(outerTypes, a.Type) && !isOneOf(innerTypes, a.Type) })
	if outer < 0 || other || !findsTables(meta) || switchedOff(meta, config) {
		return ""
	}
	first := result.Assets[outer]
	what, them := "a "+strings.ToLower(first.Type), "it is"
	if first.Name != nil {
		if name := shortName(*first.Name); name != "" {
			what = "the " + strings.ToLower(first.Type) + " " + name
		}
	}
	if more := len(result.Assets) - 1; more > 0 {
		what, them = fmt.Sprintf("%s and %d more like it", what, more), "they are"
	}
	if leftOut > 0 {
		return fmt.Sprintf("Marmot found %s, and the pipeline's filter leaves out all the rest (%d): check its patterns.", what, leftOut)
	}
	return fmt.Sprintf("Marmot found %s, but nothing inside: check that the login may list what is there, unless %s empty.", what, them)
}

// shortName keeps a name to one line and to a length that leaves the sentence readable.
func shortName(name string) string {
	const most = 80
	name = strings.Join(strings.Fields(name), " ")
	if r := []rune(name); len(r) > most {
		return string(r[:most]) + "…"
	}
	return name
}

func hasFilter(config RawPluginConfig) bool {
	filter, _ := config["filter"].(map[string]any)
	for _, patterns := range filter {
		if list, ok := patterns.([]any); ok && len(list) > 0 {
			return true
		}
	}
	return false
}

// tableCategories are the kinds of plugin whose databases hold tables. A plugin that leaves its category out may be one. A BI tool or a wiki also has things it calls databases, and those may well be empty.
var tableCategories = []string{"", "database", "data-warehouse", "data-lake"}

// findsTables reports whether the plugin documents tables or columns inside the databases it catalogs. Redis, for one, has none, and Firebase never looks into its Realtime Databases.
func findsTables(meta pluginsdk.Meta) bool {
	return meta.ID != "firebase" && slices.Contains(tableCategories, meta.Category) &&
		slices.ContainsFunc(meta.AssetSchemas, func(s pluginsdk.AssetSchema) bool {
			name := strings.ToLower(s.DisplayName)
			return strings.HasPrefix(name, "table") || strings.HasSuffix(name, "column")
		})
}

// switchedOff reports whether the pipeline turns off a kind of thing the plugin reads by default, as it may be what would be found inside.
func switchedOff(meta pluginsdk.Meta, config RawPluginConfig) bool {
	return slices.ContainsFunc(meta.ConfigSpec, func(f pluginsdk.ConfigField) bool {
		on, _ := f.Default.(bool)
		keys := SettingKeys(config, f.Name)
		reads := strings.HasPrefix(f.Name, "include_") || strings.HasPrefix(f.Name, "discover_")
		return on && reads && len(keys) > 0 && config[keys[0]] == false
	})
}
