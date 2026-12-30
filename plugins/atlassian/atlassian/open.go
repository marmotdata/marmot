package atlassian

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/rs/zerolog/log"
)

// spacePermission is one right that a space gives to somebody.
type spacePermission struct {
	Principal struct {
		Type string `json:"type"`
		ID   string `json:"id"`
	} `json:"principal"`
	Operation struct {
		Key        string `json:"key"`
		TargetType string `json:"targetType"`
	} `json:"operation"`
}

// spaceOpen reports whether Confluence says that everybody may view a space: anyone without signing in, or the group of all its users. What it doesn't tell, or this login may not ask, leaves the space closed.
func (b *builder) spaceOpen(ctx context.Context, s confluenceSpace) (bool, error) {
	if b.config.IncludeLimited {
		return true, nil
	}
	rights, err := listCursor[spacePermission](ctx, b.client, "/wiki/api/v2/spaces/"+url.PathEscape(s.ID)+"/permissions", url.Values{"limit": {strconv.Itoa(spacePageSize)}}, 0)
	if err != nil {
		log.Warn().Err(err).Str("space", s.Key).Msg("Cannot read who may view a Confluence space, so the texts of its pages stay closed")
		return false, ctx.Err()
	}
	var groups []string
	for _, r := range rights {
		if r.Operation.Key != "read" || r.Operation.TargetType != "space" {
			continue
		}
		switch {
		case r.Principal.Type == "role" && r.Principal.ID == "ANONYMOUS":
			return true, nil
		case r.Principal.Type == "group" && r.Principal.ID != "" && !slices.Contains(groups, r.Principal.ID):
			groups = append(groups, r.Principal.ID)
		}
	}
	for _, id := range groups {
		if b.groupOfAll(ctx, id) {
			return true, nil
		}
	}
	return false, ctx.Err()
}

// groupOfAll reports whether a group is the one Atlassian puts every user of Confluence in, confluence-users-<site>, or confluence-users on an old site. An administrator may choose another for it, which Confluence doesn't tell.
func (b *builder) groupOfAll(ctx context.Context, id string) bool {
	if all, ok := b.groups[id]; ok || b.groupsRefused {
		return all
	}
	var g struct {
		Name      string `json:"name"`
		UsageType string `json:"usageType"`
	}
	if err := b.client.get(ctx, b.client.confluence, "/wiki/rest/api/group/by-id", url.Values{"id": {id}}, &g); err != nil {
		// Without the right to read groups every other one is refused too.
		if s := statusOf(err); s == http.StatusUnauthorized || s == http.StatusForbidden {
			b.groupsRefused = true
		}
		log.Warn().Err(err).Msg("Cannot read a Confluence group, so a space it may view counts as closed")
		return false
	}
	site, _, _ := strings.Cut(b.host, ".")
	// A team is a group too, and anybody may start one and name it.
	all := g.UsageType != "TEAM_COLLABORATION" && (g.Name == "confluence-users" || g.Name == "confluence-users-"+site)
	b.groups[id] = all
	return all
}

// projectOpen reports whether Jira says that everybody who is signed in may browse a project, which is never so for a private one. It tells only those who administer the project, so for another login the project is closed.
func (b *builder) projectOpen(ctx context.Context, p *jiraProject) (bool, error) {
	if b.config.IncludeLimited || p.IsPrivate {
		return b.config.IncludeLimited, nil
	}
	var scheme struct {
		Permissions []struct {
			Permission string `json:"permission"`
			Holder     struct {
				Type      string `json:"type"`
				Parameter string `json:"parameter"`
				Value     string `json:"value"`
			} `json:"holder"`
		} `json:"permissions"`
	}
	if err := b.client.get(ctx, b.client.jira, "/rest/api/3/project/"+url.PathEscape(p.Key)+"/permissionscheme", url.Values{"expand": {"permissions"}}, &scheme); err != nil {
		log.Warn().Err(err).Str("project", p.Key).Msg("Cannot read who may browse a Jira project, so the texts of its issues stay closed")
		return false, ctx.Err()
	}
	for _, g := range scheme.Permissions {
		if g.Permission != "BROWSE_PROJECTS" {
			continue
		}
		// An application role that names no application holds everybody who is signed in, and one that names one holds only its users.
		if g.Holder.Type == "anyone" || g.Holder.Type == "applicationRole" && g.Holder.Parameter == "" && g.Holder.Value == "" {
			return true, nil
		}
	}
	return false, nil
}
