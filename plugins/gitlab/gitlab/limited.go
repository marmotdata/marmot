package gitlab

import (
	"context"
	"fmt"
	"net/url"
	"slices"
	"strings"
)

// openMark is the statistic that tells Marmot that everybody may read the texts of an asset. It keeps those without it closed to search and assistants.
const openMark = "marmot.text.open"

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
		return out
	})
	projects = slices.DeleteFunc(projects, func(p project) bool {
		out := !b.config.named(p.PathWithNamespace) && b.narrower(p.Visibility, p.PathWithNamespace, visible)
		b.leftOut += btoi(out)
		return out
	})
	return groups, projects
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// membersOnly reports whether a part of a project that others may see, such as its issues, is for its members alone. A level GitLab does not send counts as that.
func (c *Config) membersOnly(p *project, levels ...string) bool {
	if c.IncludeLimited || !open(p.Visibility) || c.named(p.PathWithNamespace) {
		return false
	}
	return slices.ContainsFunc(levels, func(l string) bool { return l != "enabled" && l != "public" && l != "disabled" })
}

// partLimited is membersOnly for discovery, which counts what it leaves out.
func (b *builder) partLimited(p *project, levels ...string) bool {
	out := b.config.membersOnly(p, levels...)
	b.leftOut += btoi(out)
	return out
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
