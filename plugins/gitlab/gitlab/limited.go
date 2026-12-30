package gitlab

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// openMark is the statistic that tells Marmot that everybody may read the texts of an asset. It keeps those without it closed to search and assistants.
const openMark = "marmot.text.open"

// closedReason says what opens a text when GitLab does not say that everybody may see it.
const closedReason = "GitLab keeps it to the members of its project. Use an account that sees only what everyone may and turn on include_limited."

// open reports whether everyone on the instance may see a group or project: anyone, or anyone signed in. One that does not say counts as private.
func open(visibility string) bool { return visibility == "public" || visibility == "internal" }

// holder is the group an item's visibility is held against: the nearest one the pipeline names, or the top-level group. Naming a private group takes it, and what is in it, in.
func (c *Config) holder(path string) string {
	best, _, _ := strings.Cut(path, "/")
	lower := strings.ToLower(path)
	for _, g := range c.Groups {
		g = strings.ToLower(g)
		if len(g) > len(best) && (lower == g || strings.HasPrefix(lower, g+"/")) {
			best = g
		}
	}
	return strings.ToLower(best)
}

// named reports whether the pipeline names a project, for discovery or for changes. Such a project is read whole.
func (c *Config) named(project string) bool {
	same := func(p string) bool { return strings.EqualFold(p, project) }
	return slices.ContainsFunc(c.Projects, same) || slices.ContainsFunc(c.Tools.Projects, same)
}

// narrower reports whether an item is for its members alone while the group that holds it is open. A private group can hold only private items, whose members include its own, so they are not narrower than it. A holder that is not known counts as open.
func (b *builder) narrower(visibility, path string, visible map[string]string) bool {
	if b.config.IncludeLimited || open(visibility) {
		return false
	}
	held, known := visible[b.config.holder(path)]
	return !known || open(held)
}

// leaveOut drops the groups and projects only some may see, before anything in them is read. The group of a project the pipeline names stays with it.
func (b *builder) leaveOut(groups []group, projects []project) ([]group, []project) {
	visible := map[string]string{}
	for _, g := range groups {
		visible[strings.ToLower(g.FullPath)] = g.Visibility
	}
	byName := len(b.config.Groups) == 0 && len(b.config.Projects) > 0
	groups = slices.DeleteFunc(groups, func(g group) bool {
		out := !byName && b.narrower(g.Visibility, g.FullPath, visible)
		b.leftOut += btoi(out)
		if out {
			b.left = append(b.left, leftOut{assetType: groupType, mrn: b.mrn(groupType, g.FullPath)})
		}
		return out
	})
	projects = slices.DeleteFunc(projects, func(p project) bool {
		out := !b.config.named(p.PathWithNamespace) && b.narrower(p.Visibility, p.PathWithNamespace, visible)
		b.leftOut += btoi(out)
		if out {
			b.left = append(b.left, leftOut{assetType: projectType, mrn: b.mrn(projectType, p.PathWithNamespace)})
		}
		return out
	})
	return groups, projects
}

// leftOut is a group or project the run leaves out, or with a project the kind of thing in it that it leaves out.
type leftOut struct {
	assetType, mrn string
	in             *project
}

// letGo names what was left out when part of GitLab was not read, or nothing of its type is sent. Marmot then keeps what it does not find, unless the run names it: an attach-only asset that no other source describes is withdrawn with what it held. It carries the MRN alone. A part of a project that is for its members is listed for that, but only when nothing of its type is sent.
func (b *builder) letGo(ctx context.Context) {
	if len(b.left) == 0 || !pluginsdk.AcceptsNotRead(ctx) {
		return
	}
	all, types := len(b.result.NotRead) > 0 || len(b.result.Assets) == 0, map[string]bool{}
	for _, a := range b.result.Assets {
		types[a.Type] = true
	}
	for _, l := range b.left {
		if types[l.assetType] && (!all || l.in != nil) {
			continue
		}
		mrns := []string{l.mrn}
		if l.in != nil {
			var err error
			if mrns, err = b.membersPart(ctx, l.in, l.assetType); err != nil {
				log.Warn().Err(err).Str("project", l.in.PathWithNamespace).Msg("Could not list what is for members alone, so what Marmot has of it may stay")
			}
		}
		for _, m := range mrns {
			if !b.seen[m] {
				b.seen[m] = true
				b.result.Assets = append(b.result.Assets, pluginsdk.Asset{MRN: &m, Type: l.assetType, Providers: []string{provider}, AttachOnly: true})
			}
		}
	}
}

// membersPart lists the MRNs of a project's issues, merge requests or branches, and nothing else of them.
func (b *builder) membersPart(ctx context.Context, p *project, assetType string) ([]string, error) {
	path, mark := "/repository/branches", ""
	var query url.Values
	switch assetType {
	case issueType:
		path, mark, query = "/issues", "#", url.Values{"state": {"opened"}, "confidential": {"false"}}
	case mergeRequestType:
		path, mark, query = "/merge_requests", "!", url.Values{"state": {"opened"}}
	}
	items, err := getPaged[struct {
		IID  int    `json:"iid"`
		Name string `json:"name"`
	}](ctx, b.client, "/projects/"+strconv.Itoa(p.ID)+path, query, maxChildren)
	if refused(err) {
		return nil, nil
	}
	var mrns []string
	for _, it := range items {
		key := it.Name
		if mark != "" {
			key = mark + strconv.Itoa(it.IID)
		}
		mrns = append(mrns, b.mrn(assetType, p.PathWithNamespace, key))
	}
	return mrns, err
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// membersOnly reports whether a part of a project that others may see, such as its issues, is for its members alone. A level GitLab does not send counts as that.
func (c *Config) membersOnly(p *project, levels ...string) bool {
	return !c.IncludeLimited && open(p.Visibility) && !c.named(p.PathWithNamespace) && toMembers(levels)
}

func toMembers(levels []string) bool {
	return slices.ContainsFunc(levels, func(l string) bool { return l != "enabled" && l != "public" && l != "disabled" })
}

// everybody reports whether GitLab says that everyone on the instance may see a part of a project. Naming the project does not say so.
func (c *Config) everybody(p *project, levels ...string) bool {
	return c.IncludeLimited || open(p.Visibility) && !toMembers(levels)
}

// partLimited is membersOnly for discovery, which counts what it leaves out.
func (b *builder) partLimited(p *project, levels ...string) bool {
	out := b.config.membersOnly(p, levels...)
	b.leftOut += btoi(out)
	return out
}

// leavePart notes the kinds of things in a project that are for its members alone, as far as the pipeline takes them in.
func (b *builder) leavePart(p *project) {
	for _, part := range []struct {
		assetType string
		wanted    bool
		levels    []string
	}{
		{mergeRequestType, b.config.IncludeMergeRequests, []string{p.MergeRequestsAccessLevel, p.RepositoryAccessLevel}},
		{branchType, b.config.IncludeBranches, []string{p.RepositoryAccessLevel}},
		{issueType, b.config.IncludeIssues, []string{p.IssuesAccessLevel}},
	} {
		if part.wanted && b.config.membersOnly(p, part.levels...) {
			b.left = append(b.left, leftOut{assetType: part.assetType, in: p})
		}
	}
}

// readable refuses what a read tool may not show of a project, in the words for one that is not there.
func (e *engine) readable(ctx context.Context, p *project, tool string) error {
	missing := fmt.Errorf("project %s: %w", p.PathWithNamespace, ErrNotFound)
	switch {
	case e.config.IncludeLimited || e.config.named(p.PathWithNamespace):
		return nil
	case !open(p.Visibility):
		if p.Namespace.Kind == "user" {
			return missing
		}
		var g group
		holder := e.config.holder(p.PathWithNamespace)
		if err := e.client.get(ctx, "/groups/"+escapeID(holder), url.Values{"with_projects": {"false"}}, &g); err != nil {
			if refused(err) {
				return missing
			}
			return fmt.Errorf("reading who may see group %s: %w", holder, err)
		}
		if open(g.Visibility) || !strings.EqualFold(g.FullPath, holder) {
			return missing
		}
		return nil
	}
	levels := []string{p.RepositoryAccessLevel}
	switch tool {
	case toolGetPipeline:
		levels = append(levels, p.BuildsAccessLevel)
	case toolReadMR:
		levels = append(levels, p.MergeRequestsAccessLevel)
	}
	if e.config.membersOnly(p, levels...) {
		return missing
	}
	return nil
}
