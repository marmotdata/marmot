package mcp

import (
	"context"
	"encoding/json"
	"slices"
	"strings"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/ownership"
)

// maxSourceOwners is how many of the owners a source names are said.
const maxSourceOwners = 5

// withoutClosed are assets whose source is not heard on owners with a closed account.
func (tc *ToolContext) withoutClosed(ctx context.Context, assets ...*asset.Asset) []*asset.Asset {
	if tc.teamService == nil {
		return assets
	}
	var names []string
	for _, a := range assets {
		names = append(names, ownership.NamesIn(a.Metadata)...)
	}
	if len(names) == 0 {
		return assets
	}
	closed := tc.teamService.ClosedAmong(ctx, names)
	out := make([]*asset.Asset, len(assets))
	for i, a := range assets {
		b := *a
		b.Metadata = closed.Without(a.Metadata)
		out[i] = &b
	}
	return out
}

// sourceOwners says who an asset's source names as its owners, such as its CODEOWNERS file or its dbt project, each with the team or person of that name here. It is empty when the source names none who can be asked. They answer for the asset by the source's word only, so it is used where nobody who can be asked was made an owner in Marmot. a is as withoutClosed gives it, and gone are names it leaves out besides, by a login or a full name.
func (tc *ToolContext) sourceOwners(ctx context.Context, a *asset.Asset) (said string, gone []string) {
	raw, err := json.Marshal(a.Metadata["owners"])
	var names []string
	if err != nil || json.Unmarshal(raw, &names) != nil {
		return "", nil
	}
	names = slices.DeleteFunc(names, func(name string) bool { return oneLine(name) == "" })
	if len(names) == 0 {
		return "", nil
	}
	here := map[string]Owner{}
	if tc.teamService != nil {
		// An @name is a login where the source is GitHub, and elsewhere another site's or a chat handle. GitHub lets a repository's owners name no team but its own organisation's.
		org, _ := a.Metadata["owner"].(string)
		known := slices.DeleteFunc(slices.Clone(names[:min(len(names), 2*maxSourceOwners)]), func(name string) bool {
			handle, at := strings.CutPrefix(strings.TrimSpace(name), "@")
			of, _, team := strings.Cut(handle, "/")
			return at && (!slices.Contains(a.Providers, "GitHub") || team && !strings.EqualFold(of, org))
		})
		if found, err := tc.teamService.OwnersNamed(ctx, known); err == nil {
			here = found
		}
	}
	told := make([]string, 0, maxSourceOwners)
	for _, name := range names {
		if len(told) == maxSourceOwners {
			break
		}
		o, ok := here[name]
		if o.Closed {
			gone = append(gone, name)
			continue
		}
		s := named(truncate(oneLine(name), 80))
		if ok {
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
