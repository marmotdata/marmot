package github

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	branchType      = "Branch"
	pullRequestType = "Pull Request"
	issueType       = "Issue"

	// maxChildren bounds the branches, pull requests or issues read from
	// one repository, so one busy repository cannot dominate a run.
	maxChildren = 1000
	// maxBodyBytes caps the pull request or issue body kept as
	// documentation.
	maxBodyBytes = 64 << 10
	// maxBranchDateLookups bounds the requests spent finding the dates of
	// one repository's branches when GraphQL could not give them.
	maxBranchDateLookups = 100
)

type branch struct {
	Name   string `json:"name"`
	Commit struct {
		SHA string `json:"sha"`
	} `json:"commit"`
	// committed is when the head commit was made. GraphQL gives it; the
	// REST branch list does not, so it is nil there until looked up.
	committed *time.Time
}

type label struct {
	Name string `json:"name"`
}

// issue is an issue or, when PullRequest is set, a pull request as the
// issues API returns it.
type issue struct {
	Number      int       `json:"number"`
	Title       string    `json:"title"`
	Body        string    `json:"body"`
	HTMLURL     string    `json:"html_url"`
	User        account   `json:"user"`
	Labels      []label   `json:"labels"`
	Assignees   []account `json:"assignees"`
	Comments    int       `json:"comments"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
	PullRequest *struct{} `json:"pull_request"`
	// State and Locked are read by the issue tools.
	State  string `json:"state"`
	Locked bool   `json:"locked"`
}

type openPullRequest struct {
	pullRequest
	Body               string    `json:"body"`
	Labels             []label   `json:"labels"`
	Assignees          []account `json:"assignees"`
	RequestedReviewers []account `json:"requested_reviewers"`
}

// children collects the assets found inside one repository, each linked
// to it by a CONTAINS edge.
type children struct {
	config *Config
	repo   *repository
	parent string
	seen   map[string]bool
	result *pluginsdk.DiscoveryResult
}

// describeChildren adds a repository's branches (only the active ones
// unless branches is all), open pull requests, the closed and merged ones
// Marmot opened, and open issues. Each list comes from d when a GraphQL
// query read all of it, and otherwise from REST.
func describeChildren(ctx context.Context, c *client, config *Config, r *repository, d *repoDetails, parentMRN string, result *pluginsdk.DiscoveryResult) {
	ch := &children{config: config, repo: r, parent: parentMRN, seen: map[string]bool{}, result: result}
	path := repoPath(config.Owner, r.Name)
	open := url.Values{"state": {"open"}, "sort": {"updated"}, "direction": {"desc"}}

	// Open pull requests are read for active branches as well, whose
	// heads stay in the catalogue however old their last commit.
	var pulls []openPullRequest
	if config.IncludePullRequests || config.activeBranches() {
		pulls = func() []openPullRequest {
			if d != nil && d.pullsDone {
				return d.pulls
			}
			p, err := getPaged[openPullRequest](ctx, c, path+"/pulls", open, maxChildren)
			ch.warn(err, pullRequestType, "pull requests")
			return p
		}()
	}
	if config.IncludeBranches {
		branches := func() []branch {
			if d != nil && d.branchesDone {
				return d.branches
			}
			if d != nil && d.refsCursor != "" {
				b, err := moreBranches(ctx, c, r, d)
				if err == nil {
					return b
				}
				log.Warn().Err(err).Str("repository", r.Name).Msg("GraphQL query for branches failed, reading them through REST")
			}
			b, err := getPaged[branch](ctx, c, path+"/branches", nil, maxChildren)
			ch.warn(err, branchType, "branches")
			return b
		}()
		if config.activeBranches() {
			branches = ch.active(ctx, c, branches, pulls)
		}
		for _, b := range branches {
			ch.addBranch(b)
		}
	}
	if config.IncludePullRequests {
		for i := range pulls {
			ch.addPullRequest(&pulls[i])
		}
		decided := func() []openPullRequest {
			if d != nil && d.decidedRead {
				return d.decided
			}
			closed := url.Values{"state": {"closed"}, "sort": {"updated"}, "direction": {"desc"}}
			p, err := getPaged[openPullRequest](ctx, c, path+"/pulls", closed, decidedFirst)
			ch.warn(err, pullRequestType, "pull requests")
			return p
		}()
		for i := range decided {
			// Only Marmot's own: people's closed pull requests stay out of
			// the catalogue, as before.
			if opensFromOurBranch(config, r, &decided[i].pullRequest) {
				ch.addPullRequest(&decided[i])
			}
		}
	}
	if config.IncludeIssues {
		issues := func() []issue {
			if d != nil && d.issuesDone {
				return d.issues
			}
			is, err := getPaged[issue](ctx, c, path+"/issues", open, maxChildren)
			ch.warn(err, issueType, "issues")
			return is
		}()
		for i := range issues {
			// The REST issues API returns pull requests too.
			if issues[i].PullRequest == nil {
				ch.addIssue(&issues[i])
			}
		}
	}
}

// active keeps the branches worth cataloguing: the default branch, the
// head of each open pull request from this repository and any branch whose
// last commit is within branch_max_age_days. A branch left out this run is
// simply not reported, and Marmot withdraws an asset a run no longer
// reports, so a branch that goes stale leaves the catalogue by itself.
func (ch *children) active(ctx context.Context, c *client, branches []branch, pulls []openPullRequest) []branch {
	heads := map[string]bool{}
	for i := range pulls {
		// A fork's branch of the same name is not this repository's.
		if h := pulls[i].Head; h.Repo != nil && strings.EqualFold(h.Repo.FullName, ch.fullName()) {
			heads[h.Ref] = true
		}
	}
	cutoff := time.Now().Add(-ch.config.branchMaxAge())
	// Nothing was pushed to the repository since the cutoff, so no branch
	// can have a commit after it: skip looking any up.
	quiet := ch.repo.PushedAt != nil && ch.repo.PushedAt.Before(cutoff)

	var out []branch
	lookups, unknown := 0, 0
	for _, b := range branches {
		if b.Name == ch.repo.DefaultBranch || heads[b.Name] {
			out = append(out, b)
			continue
		}
		if b.committed == nil && !quiet {
			if lookups == maxBranchDateLookups {
				unknown++
				continue
			}
			lookups++
			b.committed = ch.commitDate(ctx, c, b.Commit.SHA)
		}
		if b.committed != nil && b.committed.After(cutoff) {
			out = append(out, b)
		}
	}
	if unknown > 0 {
		log.Warn().Str("repository", ch.repo.Name).Int("branches", unknown).
			Msg("Left out branches whose last commit date was not looked up; set branches to all to catalogue every branch")
	}
	return out
}

// commitDate is when a commit was made, or nil if GitHub would not say.
// The git commits API answers with the commit alone, where the commits API
// would add its whole diff.
func (ch *children) commitDate(ctx context.Context, c *client, sha string) *time.Time {
	var commit struct {
		Committer struct {
			Date *time.Time `json:"date"`
		} `json:"committer"`
	}
	if err := c.do(ctx, "GET", repoPath(ch.config.Owner, ch.repo.Name)+"/git/commits/"+url.PathEscape(sha), nil, nil, &commit); err != nil {
		log.Warn().Err(err).Str("repository", ch.repo.Name).Msg("Failed to read a branch's last commit date")
		return nil
	}
	return commit.Committer.Date
}

// warn logs a failed listing and carries on, as the repository itself is still worth having. What earlier runs found is kept, except in a repository with issues turned off, which answers 410.
func (ch *children) warn(err error, assetType, what string) {
	if err == nil {
		return
	}
	log.Warn().Err(err).Str("repository", ch.repo.Name).Msgf("Failed to list %s", what)
	if statusOf(err) != http.StatusGone {
		ch.result.NotRead = append(ch.result.NotRead, notListed(ch.parent, assetType, what+" of some repositories"))
	}
}

func (ch *children) fullName() string { return ch.config.Owner + "/" + ch.repo.Name }

func (ch *children) addBranch(b branch) {
	metadata := map[string]any{
		"repository": ch.fullName(),
		"branch":     b.Name,
		"default":    b.Name == ch.repo.DefaultBranch,
		"commit_sha": b.Commit.SHA,
	}
	link := ""
	if ch.repo.HTMLURL != "" {
		link = ch.repo.HTMLURL + "/tree/" + escapePath(b.Name)
		metadata["url"] = link
	}
	ch.add(branchType, ch.fullName()+":"+b.Name, b.Name, "", link, metadata, nil)
}

func (ch *children) addPullRequest(pr *openPullRequest) {
	metadata := map[string]any{
		"repository":  ch.fullName(),
		"number":      pr.Number,
		"title":       stripControl(pr.Title),
		"author":      pr.User.Login,
		"draft":       pr.Draft,
		"head_branch": pr.Head.Ref,
		"base_branch": pr.Base.Ref,
		"url":         pr.HTMLURL,
		"state":       pullRequestState(&pr.pullRequest),
		// Whether the plugin opened it: its head is a tools.branch_prefix
		// branch in this repository, never a fork's.
		"opened_by_marmot": opensFromOurBranch(ch.config, ch.repo, &pr.pullRequest),
		"created_at":       pr.CreatedAt.UTC().Format(time.RFC3339),
		"updated_at":       pr.UpdatedAt.UTC().Format(time.RFC3339),
	}
	if pr.Head.Repo != nil && pr.Head.Repo.FullName != "" {
		metadata["head_repository"] = pr.Head.Repo.FullName
	}
	if pr.ClosedAt != nil {
		metadata["closed_at"] = pr.ClosedAt.UTC().Format(time.RFC3339)
	}
	if pr.MergedAt != nil {
		metadata["merged_at"] = pr.MergedAt.UTC().Format(time.RFC3339)
	}
	setLogins(metadata, "assignees", pr.Assignees)
	setLogins(metadata, "reviewers", pr.RequestedReviewers)
	labels := labelNames(pr.Labels)
	if len(labels) > 0 {
		metadata["labels"] = labels
	}
	if mrn, ok := ch.add(pullRequestType, ch.fullName()+"#"+strconv.Itoa(pr.Number), strconv.Itoa(pr.Number), pr.Title, pr.HTMLURL, metadata, labels); ok {
		ch.document(mrn, pr.Body)
	}
}

// pullRequestState is open, closed or merged: GitHub's REST state says
// closed for a merged pull request too.
func pullRequestState(pr *pullRequest) string {
	switch {
	case pr.MergedAt != nil:
		return "merged"
	case pr.State == "closed":
		return "closed"
	}
	return "open"
}

func (ch *children) addIssue(is *issue) {
	metadata := map[string]any{
		"repository": ch.fullName(),
		"number":     is.Number,
		"title":      stripControl(is.Title),
		"author":     is.User.Login,
		"comments":   is.Comments,
		"url":        is.HTMLURL,
		"created_at": is.CreatedAt.UTC().Format(time.RFC3339),
		"updated_at": is.UpdatedAt.UTC().Format(time.RFC3339),
	}
	setLogins(metadata, "assignees", is.Assignees)
	labels := labelNames(is.Labels)
	if len(labels) > 0 {
		metadata["labels"] = labels
	}
	if mrn, ok := ch.add(issueType, ch.fullName()+"#"+strconv.Itoa(is.Number), strconv.Itoa(is.Number), is.Title, is.HTMLURL, metadata, labels); ok {
		ch.document(mrn, is.Body)
	}
}

// add appends a child asset under name, with key as the last MRN level,
// and returns its MRN.
// Two branches whose names differ only in case or in a slash against a
// dash share an MRN, so only the first is kept.
func (ch *children) add(assetType, name, key, description, link string, metadata map[string]any, labels []string) (string, bool) {
	mrn := ch.config.AssetMRN(assetType, provider, ch.config.Owner, ch.repo.Name, key)
	if ch.seen[mrn] {
		log.Debug().Str("asset", name).Msg("Skipping asset whose MRN is already taken")
		return "", false
	}
	ch.seen[mrn] = true

	tags := pluginsdk.InterpolateTags(ch.config.Tags, metadata)
	for _, l := range labels {
		if !slices.Contains(tags, l) {
			tags = append(tags, l)
		}
	}
	asset := pluginsdk.Asset{
		Name:      &name,
		MRN:       &mrn,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Tags:      tags,
		Sources: []pluginsdk.AssetSource{{
			Name:       provider,
			LastSyncAt: time.Now(),
			Properties: metadata,
			Priority:   1,
		}},
	}
	if d := stripControl(description); d != "" {
		asset.Description = &d
	}
	if link != "" {
		asset.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "GitHub", Icon: "github", URL: link}}
	}
	ch.result.Assets = append(ch.result.Assets, asset)
	ch.result.Lineage = append(ch.result.Lineage, pluginsdk.LineageEdge{Source: ch.parent, Target: mrn, Type: "CONTAINS"})
	return mrn, true
}

// document attaches a pull request or issue body to its asset.
func (ch *children) document(mrn, body string) {
	if body == "" {
		return
	}
	ch.result.Documentation = append(ch.result.Documentation, pluginsdk.Documentation{
		MRN: mrn, Content: capText(body, maxBodyBytes), Source: provider,
	})
	ch.result.Statistics = append(ch.result.Statistics, pluginsdk.Statistic{AssetMRN: mrn, MetricName: openStatistic, Value: 1})
}

func setLogins(metadata map[string]any, key string, accounts []account) {
	var logins []string
	for _, a := range accounts {
		if a.Login != "" {
			logins = append(logins, a.Login)
		}
	}
	if len(logins) > 0 {
		metadata[key] = logins
	}
}

func labelNames(labels []label) []string {
	var names []string
	for _, l := range labels {
		if l.Name != "" && !slices.Contains(names, l.Name) {
			names = append(names, l.Name)
		}
	}
	return names
}
