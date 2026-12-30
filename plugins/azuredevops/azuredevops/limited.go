package azuredevops

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	// gitNamespace is the security namespace that holds the permissions of Git repositories, wikis included, and gitRead its GenericRead bit.
	gitNamespace = "2e9eb7ed-3c0a-47d4-87c1-0ffdd275fd87"
	gitRead      = 2
)

// closedReason says what opens a text when Azure DevOps does not say that everybody may read it.
const closedReason = "Azure DevOps does not say that everyone may read it, as its project is private or this account may not see who can. Use an account that sees only what everyone may and turn on include_limited."

// openMark is the statistic that tells Marmot that everybody may read the texts of an asset. It keeps those without it closed to search and assistants.
const openMark = "marmot.text.open"

// accessList is one access control list. The people and groups it names are told apart only by descriptor.
type accessList struct {
	Inherits bool   `json:"inheritPermissions"`
	Token    string `json:"token"`
	Entries  map[string]struct {
		Allow int `json:"allow"`
		Deny  int `json:"deny"`
	} `json:"acesDictionary"`
}

// limits knows which repositories of a project only some of its people may read.
type limits struct {
	project *accessList
	repos   map[string]*accessList
}

// readLimits reads the access lists of a project's repositories in one request. It returns nil when Azure DevOps does not show them.
func readLimits(ctx context.Context, c *client, projectID string) (*limits, error) {
	top := strings.ToLower("repoV2/" + projectID)
	var resp struct {
		Value []accessList `json:"value"`
	}
	err := c.get(ctx, c.coreURL("", "_apis", "accesscontrollists", gitNamespace), url.Values{"token": {"repoV2/" + projectID}, "recurse": {"true"}}, &resp)
	switch statusOf(err) {
	case http.StatusUnauthorized, http.StatusForbidden, http.StatusNotFound:
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading who may read the repositories of project %s: %w", projectID, err)
	}
	l := &limits{repos: map[string]*accessList{}}
	for i := range resp.Value {
		token := strings.TrimSuffix(strings.ToLower(resp.Value[i].Token), "/")
		id, inside := strings.CutPrefix(token, top+"/")
		switch {
		case token == top:
			l.project = &resp.Value[i]
		// A longer token is a branch's, which has no read permission of its own.
		case inside && !strings.Contains(id, "/"):
			l.repos[id] = &resp.Value[i]
		}
	}
	if l.project == nil {
		return nil, nil
	}
	return l, nil
}

// limited reports whether a repository is known to be narrower than its project: it denies reading to someone, or takes nothing over from the project and leaves out someone who reads there.
func (l *limits) limited(repoID string) bool {
	if l == nil || repoID == "" {
		return false
	}
	r := l.repos[strings.ToLower(repoID)]
	if r == nil {
		return false
	}
	for _, e := range r.Entries {
		if e.Deny&gitRead != 0 {
			return true
		}
	}
	if r.Inherits {
		return false
	}
	readers := 0
	for who, e := range l.project.Entries {
		if e.Allow&gitRead == 0 {
			continue
		}
		if r.Entries[who].Allow&gitRead == 0 {
			return true
		}
		readers++
	}
	return readers == 0
}

// readable is what a read tool asks before it opens a repository. One that only some may read is answered for as if it were not there.
func (e *engine) readable(ctx context.Context, proj string, r *repository) error {
	if e.config.IncludeLimited || e.config.Tools.repoWritable(proj, r.Name) {
		return nil
	}
	l, err := readLimits(ctx, e.c, r.Project.ID)
	if err != nil {
		return err
	}
	if l.limited(r.ID) {
		return &apiError{Status: http.StatusNotFound, Message: "no such repository"}
	}
	return nil
}

// open keeps the pull requests of repositories that everyone in their project may read.
func (w *watch) open(ctx context.Context, prs []pullRequest) ([]pullRequest, error) {
	if w.limited {
		return prs, nil
	}
	known := map[string]*limits{}
	var out []pullRequest
	for _, pr := range prs {
		id := pr.Repository.Project.ID
		l, ok := known[id]
		if !ok {
			var err error
			if l, err = readLimits(ctx, w.c, id); err != nil {
				return nil, err
			}
			known[id] = l
		}
		if !l.limited(pr.Repository.ID) {
			out = append(out, pr)
		}
	}
	return out, nil
}

// readAllLimits reads the access lists of every project the run covers.
func (b *builder) readAllLimits(ctx context.Context, c *client, projects []project) error {
	if b.config.IncludeLimited {
		return nil
	}
	untold := 0
	for i := range projects {
		l, err := readLimits(ctx, c, projects[i].ID)
		if err != nil {
			return err
		}
		b.limits[projects[i].ID] = l
		untold += btoi(l == nil)
	}
	if untold > 0 {
		log.Warn().Int("projects", untold).Msg("Azure DevOps does not tell this account who may read the repositories and wikis of some projects, so search and assistants leave their texts closed. The metadata of each says what opens it")
	}
	return nil
}

// limitsOf returns the access lists that hold a repository, which a pipeline or wiki of another project may use. It is nil when they are not told.
func (b *builder) limitsOf(projectID, repoID string) *limits {
	for id, l := range b.limits {
		if id != projectID && l != nil && l.repos[strings.ToLower(repoID)] != nil {
			return l
		}
	}
	return b.limits[projectID]
}

// closed reports whether the run leaves a repository of a project out.
func (b *builder) closed(projectID, repoID string) bool {
	return !b.config.IncludeLimited && b.limitsOf(projectID, repoID).limited(repoID)
}

// everybody reports whether Azure DevOps says that everyone in the organization may read what a repository holds, as it does of a project that is not private.
func (b *builder) everybody(p *project, repoID string) bool {
	return b.config.IncludeLimited || repoID != "" && (p.Visibility == "public" || p.Visibility == "organization") && b.limitsOf(p.ID, repoID) != nil
}

// document adds a text kept in a repository, and says whether everyone may read it.
func (b *builder) document(mrn, text string, p *project, repoID string, metadata map[string]any) {
	b.result.Documentation = append(b.result.Documentation, pluginsdk.Documentation{MRN: mrn, Content: text, Source: provider})
	if !b.everybody(p, repoID) {
		metadata["text_closed_reason"] = closedReason
		return
	}
	b.result.Statistics = append(b.result.Statistics, pluginsdk.Statistic{AssetMRN: mrn, MetricName: openMark, Value: 1})
}

func btoi(b bool) int {
	if b {
		return 1
	}
	return 0
}

// letGo names the repositories and wikis left out. Marmot keeps what a run finds none of, unless the run names it: an attach-only asset that no other source describes is withdrawn with what it held. It carries the MRN alone.
func (b *builder) letGo(ctx context.Context) {
	if !pluginsdk.AcceptsNotRead(ctx) {
		return
	}
	for _, a := range b.left {
		if !b.seen[*a.MRN] {
			b.seen[*a.MRN] = true
			b.result.Assets = append(b.result.Assets, a)
		}
	}
}

func (b *builder) leaveOut(assetType string, path ...string) {
	mrn := b.mrn(assetType, path...)
	b.left = append(b.left, pluginsdk.Asset{MRN: &mrn, Type: assetType, Providers: []string{provider}, AttachOnly: true})
}
