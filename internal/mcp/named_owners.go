package mcp

import (
	"context"
	"encoding/json"
	"net/mail"
	"slices"
	"strings"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/rs/zerolog/log"
)

// maxSourceOwners is how many of the owners a source names are said.
const maxSourceOwners = 5

// namesToAsk are the owners the source of each asset names, less those given by exactly the address of a closed account, alone or at the end as <address>. Any other text may be a live team's or person's name, so it stays.
func (tc *ToolContext) namesToAsk(ctx context.Context, assets ...*asset.Asset) [][]string {
	named, addresses := make([][]string, len(assets)), []string{}
	for i, a := range assets {
		raw, err := json.Marshal(a.Metadata["owners"])
		var names []string
		if err != nil || json.Unmarshal(raw, &names) != nil {
			continue
		}
		for _, name := range names {
			if oneLine(name) != "" {
				named[i] = append(named[i], name)
				if at := address(name); at != "" {
					addresses = append(addresses, at)
				}
			}
		}
	}
	if tc.teamService == nil || len(addresses) == 0 {
		return named
	}
	closed, err := tc.teamService.ClosedAddresses(ctx, addresses)
	if err != nil {
		log.Warn().Err(err).Msg("MCP could not read which accounts are closed, so no address a source names is offered to ask")
	}
	for i := range named {
		named[i] = slices.DeleteFunc(named[i], func(name string) bool {
			at := address(name)
			return at != "" && (err != nil || closed[at])
		})
	}
	return named
}

// address is the address in lower case that an owner is given by, alone or at the end as <address> whatever stands before it, and empty for any other text.
func address(name string) string {
	name = strings.TrimSpace(name)
	if i := strings.LastIndex(name, "<"); i >= 0 && strings.HasSuffix(name, ">") {
		name = name[i:]
	}
	a, err := mail.ParseAddress(name)
	if err != nil {
		return ""
	}
	return strings.ToLower(a.Address)
}

// sourceOwners says who an asset's source names as its owners, such as its CODEOWNERS file or its dbt project, each with the team or person of that name here. It is empty when the source names none who can be asked. They answer for the asset by the source's word only, so it is used where nobody who can be asked was made an owner in Marmot.
func (tc *ToolContext) sourceOwners(ctx context.Context, a *asset.Asset) string {
	names := tc.namesToAsk(ctx, a)[0]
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
