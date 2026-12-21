package install

import (
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// Summary is what the plugin gallery shows of a plugin before it is installed: taken from the plugin's own metadata when it is pinned, so the gallery works offline. It never carries a settings form; that always comes from the installed binary.
type Summary struct {
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Icon        string   `json:"icon,omitempty"`
	Category    string   `json:"category,omitempty"`
	Status      string   `json:"status,omitempty"`
	Features    []string `json:"features,omitempty"`
	// Catalogs names the kinds of asset the plugin documents, in the order it lists them.
	Catalogs []string `json:"catalogs,omitempty"`
	// ProducesLineage reports whether the plugin says it discovers lineage between assets.
	ProducesLineage bool `json:"produces_lineage,omitempty"`
	SupportsQuery   bool `json:"supports_query,omitempty"`
}

// Summarise builds a plugin's summary from its metadata. Asset schemas name what it catalogs, and its feature list says whether it finds lineage.
func Summarise(meta pluginsdk.Meta) Summary {
	s := Summary{
		Name:          meta.Name,
		Description:   meta.Description,
		Icon:          meta.Icon,
		Category:      meta.Category,
		Status:        meta.Status,
		Features:      meta.Features,
		Catalogs:      []string{},
		SupportsQuery: meta.SupportsQuery,
	}
	seen := map[string]bool{}
	for _, schema := range meta.AssetSchemas {
		name := strings.TrimSpace(schema.DisplayName)
		if name == "" || seen[strings.ToLower(name)] {
			continue
		}
		seen[strings.ToLower(name)] = true
		s.Catalogs = append(s.Catalogs, name)
	}
	for _, feature := range meta.Features {
		if strings.EqualFold(strings.TrimSpace(feature), "lineage") {
			s.ProducesLineage = true
		}
	}
	return s
}
