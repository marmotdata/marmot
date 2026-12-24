package mcp

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/marmotdata/marmot/internal/core/asset"
)

// maxSourceOwners is how many of the owners a source names are said.
const maxSourceOwners = 5

// sourceOwners says who an asset's source names as its owners, such as its CODEOWNERS file or its dbt project, each with the team or person of that name here. It is empty when the source names none. They answer for the asset by the source's word only, so it is used where nobody was made an owner in Marmot.
func (tc *ToolContext) sourceOwners(ctx context.Context, a *asset.Asset) string {
	raw, err := json.Marshal(a.Metadata["owners"])
	var names []string
	if err != nil || json.Unmarshal(raw, &names) != nil || len(names) == 0 {
		return ""
	}
	names = slices.DeleteFunc(names, func(name string) bool { return oneLine(name) == "" })
	if len(names) == 0 {
		return ""
	}
	names = names[:min(len(names), maxSourceOwners)]
	here := map[string]Owner{}
	if tc.teamService != nil {
		// An @name is a login where the source is GitHub, and elsewhere another site's or a chat handle. GitHub lets a repository's owners name no team but its own organisation's.
		org, _ := a.Metadata["owner"].(string)
		known := slices.DeleteFunc(slices.Clone(names), func(name string) bool {
			handle, at := strings.CutPrefix(strings.TrimSpace(name), "@")
			of, _, team := strings.Cut(handle, "/")
			return at && (!slices.Contains(a.Providers, "GitHub") || team && !strings.EqualFold(of, org))
		})
		if found, err := tc.teamService.OwnersNamed(ctx, known); err == nil {
			here = found
		}
	}
	said := make([]string, 0, len(names))
	for _, name := range names {
		s := named(truncate(oneLine(name), 80))
		if o, ok := here[name]; ok {
			s += " (the " + o.Type + " " + named(o.Name) + " here)"
		}
		said = append(said, s)
	}
	from := "its source"
	if s, _ := a.Metadata["owners_from"].(string); oneLine(s) != "" {
		from = named(truncate(oneLine(s), 80))
	}
	return strings.Join(said, ", ") + ", according to " + from
}
