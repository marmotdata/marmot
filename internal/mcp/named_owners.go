package mcp

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"

	"github.com/marmotdata/marmot/internal/core/asset"
)

// maxSourceOwners is how many of the owners a source names are said.
const maxSourceOwners = 5

// sourceOwners says who an asset's source names as its owners, such as its CODEOWNERS file or its dbt project, each with the team or person of that name here. It is empty when the source names none who can be asked. They answer for the asset by the source's word only, so it is used where nobody who can be asked was made an owner in Marmot. gone are the names it leaves out, of people whose account is closed.
func (tc *ToolContext) sourceOwners(ctx context.Context, a *asset.Asset) (said string, gone []string) {
	raw, err := json.Marshal(a.Metadata["owners"])
	var names []string
	if err != nil || json.Unmarshal(raw, &names) != nil || len(names) == 0 {
		return "", nil
	}
	names = slices.DeleteFunc(names, func(name string) bool { return oneLine(name) == "" })
	if len(names) == 0 {
		return "", nil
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
	told := make([]string, 0, len(names))
	for _, name := range names {
		if here[name].Closed {
			gone = append(gone, name)
			continue
		}
		s := named(truncate(oneLine(name), 80))
		if o, ok := here[name]; ok {
			s += " (the " + o.Type + " " + named(o.Name) + " here)"
		}
		told = append(told, s)
	}
	if len(told) == 0 {
		return "", gone
	}
	from := "its source"
	if s, _ := a.Metadata["owners_from"].(string); oneLine(s) != "" {
		from = named(truncate(oneLine(s), 80))
	}
	return strings.Join(told, ", ") + ", according to " + from, gone
}

// withoutOwners is what a source says of an asset without the owners it names who are gone.
func withoutOwners(metadata map[string]any, gone []string) map[string]any {
	var names []string
	raw, err := json.Marshal(metadata["owners"])
	if len(gone) == 0 || err != nil || json.Unmarshal(raw, &names) != nil {
		return metadata
	}
	out := maps.Clone(metadata)
	delete(out, "owners")
	if names = slices.DeleteFunc(names, func(name string) bool { return slices.Contains(gone, name) }); len(names) > 0 {
		out["owners"] = names
	}
	return out
}
