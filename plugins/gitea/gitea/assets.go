package gitea

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// openStatistic marks an asset whose texts everybody around it may read, which lets models and searches read them in Marmot. Whoever may open a repository reads all its texts, and the pipeline chose the repositories, so every text gets it.
const openStatistic = "marmot.text.open"

// discovery holds one run's state.
type discovery struct {
	config *Config
	c      *client
	now    time.Time
	result *pluginsdk.DiscoveryResult
	seen   map[string]bool
	// repoMRNs maps a catalogued repository's full name, lower case, to its MRN, so packages can hang under it.
	repoMRNs map[string]string
	// ownerURL is the owner's page on the server.
	ownerURL string
}

func (d *discovery) run(ctx context.Context) error {
	org, ownerURL, err := lookupOwner(ctx, d.c, d.config.Owner)
	if err != nil {
		return err
	}
	d.ownerURL = ownerURL
	ownerMRN := ""
	if org != nil {
		ownerMRN = d.addOrganization(org)
	}
	repos, err := listRepositories(ctx, d.c, d.config, org)
	if err != nil {
		return err
	}
	d.repoMRNs = map[string]string{}
	for i := range repos {
		r := &repos[i]
		if !d.config.inScope(r) {
			continue
		}
		if err := d.addRepository(ctx, r, org != nil, ownerMRN); err != nil {
			return fmt.Errorf("repository %s/%s: %w", d.config.Owner, r.Name, err)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
	}
	if d.config.IncludePackages {
		if err := d.addPackages(ctx, ownerMRN); err != nil {
			return err
		}
	}
	return nil
}

// add appends an asset and, when parent is set, a CONTAINS edge from it, returning the asset's MRN. Two objects whose names differ only in case, or in a slash against a dash, share an MRN, so only the first is kept.
func (d *discovery) add(assetType, name, description, link, parent string, path []string, metadata map[string]any, labels []string) (string, bool) {
	mrn := d.config.AssetMRN(assetType, provider, path...)
	if d.seen[mrn] {
		return "", false
	}
	d.seen[mrn] = true
	tags := pluginsdk.InterpolateTags(d.config.Tags, metadata)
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
			LastSyncAt: d.now,
			Properties: metadata,
			Priority:   1,
		}},
	}
	if desc := oneLine(description); desc != "" {
		asset.Description = &desc
	}
	if link != "" {
		asset.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: provider, Icon: "gitea", URL: link}}
	}
	d.result.Assets = append(d.result.Assets, asset)
	if parent != "" {
		d.result.Lineage = append(d.result.Lineage, pluginsdk.LineageEdge{Source: parent, Target: mrn, Type: "CONTAINS"})
	}
	return mrn, true
}

// document attaches text to an asset as documentation.
func (d *discovery) document(mrn, text string, limit int) {
	text = strings.TrimSpace(text)
	if text == "" {
		return
	}
	d.result.Documentation = append(d.result.Documentation, pluginsdk.Documentation{MRN: mrn, Content: capText(text, limit), Source: provider})
	d.result.Statistics = append(d.result.Statistics, pluginsdk.Statistic{AssetMRN: mrn, MetricName: openStatistic, Value: 1})
}

func (d *discovery) addOrganization(org *organization) string {
	name := org.Username
	if name == "" {
		name = org.Name
	}
	link := d.ownerURL
	metadata := map[string]any{"name": name, "url": link}
	setString(metadata, "full_name", org.FullName)
	setString(metadata, "website", org.Website)
	setString(metadata, "location", org.Location)
	setString(metadata, "visibility", org.Visibility)
	mrn, _ := d.add(organizationType, name, org.Description, link, "", []string{name}, metadata, nil)
	return mrn
}

func setString(m map[string]any, key, value string) {
	if v := oneLine(value); v != "" {
		m[key] = v
	}
}

func (d *discovery) fullName(r *repository) string { return d.config.Owner + "/" + r.Name }

func (d *discovery) addRepository(ctx context.Context, r *repository, isOrg bool, ownerMRN string) error {
	path := repoPath(d.config.Owner, r.Name)
	visibility := "public"
	if r.Private {
		visibility = "private"
	}
	metadata := map[string]any{
		"owner":          d.config.Owner,
		"repository":     r.Name,
		"full_name":      d.fullName(r),
		"default_branch": r.DefaultBranch,
		"visibility":     visibility,
		"archived":       r.Archived,
		"fork":           r.Fork,
		"mirror":         r.Mirror,
		"template":       r.Template,
		"url":            r.HTMLURL,
	}
	setString(metadata, "language", r.Language)
	setString(metadata, "website", r.Website)
	if r.Fork && r.Parent != nil && r.Parent.FullName != "" {
		metadata["parent"] = r.Parent.FullName
	}
	if len(r.Topics) > 0 {
		metadata["topics"] = slices.Clone(r.Topics)
	}
	if len(r.Licenses) > 0 {
		licenses := slices.Clone(r.Licenses)
		slices.Sort(licenses)
		metadata["licenses"] = licenses
	}
	if r.CreatedAt != nil {
		metadata["created_at"] = r.CreatedAt.UTC().Format(time.RFC3339)
	}
	if !r.Empty {
		// Byte counts per language change with every push, so only the names are kept, in a fixed order.
		var languages map[string]int64
		if err := d.c.get(ctx, path+"/languages", nil, &languages); err != nil {
			return fmt.Errorf("reading languages: %w", err)
		}
		if len(languages) > 0 {
			names := make([]string, 0, len(languages))
			for l := range languages {
				names = append(names, l)
			}
			slices.Sort(names)
			metadata["languages"] = names
		}
	}
	if isOrg && d.config.IncludeTeams {
		owners, err := d.teamOwners(ctx, path)
		if err != nil {
			return err
		}
		if len(owners) > 0 {
			metadata["owners"] = owners
		}
	}
	var readme string
	if d.config.IncludeReadme && !r.Empty {
		text, err := d.readme(ctx, r)
		if err != nil {
			return err
		}
		readme = text
	}

	mrn, ok := d.add(repositoryType, d.fullName(r), r.Description, r.HTMLURL, ownerMRN, []string{d.config.Owner, r.Name}, metadata, r.Topics)
	if !ok {
		return nil
	}
	d.repoMRNs[strings.ToLower(d.fullName(r))] = mrn
	d.document(mrn, readme, maxReadmeBytes)
	return d.addChildren(ctx, r, mrn)
}

type team struct {
	Name                    string            `json:"name"`
	Permission              string            `json:"permission"`
	IncludesAllRepositories bool              `json:"includes_all_repositories"`
	UnitsMap                map[string]string `json:"units_map"`
}

// writes reports whether a team can write to a repository's code: through the code unit on servers with per-unit access, or its overall permission on those without.
func (t *team) writes() bool {
	level := t.Permission
	if u, ok := t.UnitsMap["repo.code"]; ok {
		level = u
	}
	return level == "write" || level == "admin" || level == "owner"
}

// teamOwners names the teams that can write to a repository's code. A team that holds every repository, such as Owners, says nothing about this one, so it is left out.
func (d *discovery) teamOwners(ctx context.Context, path string) ([]string, error) {
	teams, err := getPaged[team](ctx, d.c, path+"/teams", nil, maxChildren)
	if err != nil {
		return nil, fmt.Errorf("reading teams (turn include_teams off if the token may not read them): %w", err)
	}
	var owners []string
	for i := range teams {
		t := &teams[i]
		if t.IncludesAllRepositories || !t.writes() || t.Name == "" || slices.Contains(owners, t.Name) {
			continue
		}
		owners = append(owners, t.Name)
	}
	slices.Sort(owners)
	return owners, nil
}

type contentEntry struct {
	Name     string `json:"name"`
	Path     string `json:"path"`
	Type     string `json:"type"`
	SHA      string `json:"sha"`
	Size     int64  `json:"size"`
	Encoding string `json:"encoding"`
	Content  string `json:"content"`
	HTMLURL  string `json:"html_url"`
}

// readmeNames are the file names Gitea shows as a repository's README, in its order of preference.
var readmeNames = []string{"readme.md", "readme.markdown", "readme.mdown", "readme.mkd", "readme.txt", "readme.rst", "readme.org", "readme"}

// readme returns the README at the root of the default branch, or "" when there is none or it is not text.
func (d *discovery) readme(ctx context.Context, r *repository) (string, error) {
	path := repoPath(d.config.Owner, r.Name)
	var root []contentEntry
	if err := d.c.get(ctx, path+"/contents", url.Values{"ref": {r.DefaultBranch}}, &root); err != nil {
		return "", fmt.Errorf("listing the root of %s: %w", r.DefaultBranch, err)
	}
	best := -1
	for i := range root {
		if root[i].Type != "file" {
			continue
		}
		rank := slices.Index(readmeNames, strings.ToLower(root[i].Name))
		if rank >= 0 && (best < 0 || rank < slices.Index(readmeNames, strings.ToLower(root[best].Name))) {
			best = i
		}
	}
	if best < 0 {
		return "", nil
	}
	f, err := readFile(ctx, d.c, path, root[best].Path, r.DefaultBranch)
	if err != nil {
		return "", fmt.Errorf("reading %s: %w", root[best].Path, err)
	}
	data, err := f.decode()
	if err != nil || isBinary(data) {
		return "", nil
	}
	return capText(string(data), maxReadmeBytes), nil
}

// readFile reads one file at ref through the contents API.
func readFile(ctx context.Context, c *client, repo, path, ref string) (*contentEntry, error) {
	var f contentEntry
	q := url.Values{}
	if ref != "" {
		q.Set("ref", ref)
	}
	if err := c.get(ctx, repo+"/contents/"+escapePath(path), q, &f); err != nil {
		return nil, err
	}
	return &f, nil
}

func (f *contentEntry) decode() ([]byte, error) {
	if f.Type != "file" || f.Encoding != "base64" {
		return nil, fmt.Errorf("%s is a %s, not a file", f.Path, f.Type)
	}
	return base64.StdEncoding.DecodeString(strings.ReplaceAll(f.Content, "\n", ""))
}

// isBinary treats text with NUL bytes, or that is not UTF-8, as binary.
func isBinary(data []byte) bool {
	return slices.Contains(data, 0) || !utf8.Valid(data)
}

type label struct {
	ID        int64  `json:"id"`
	Name      string `json:"name"`
	Exclusive bool   `json:"exclusive"`
}

type branch struct {
	Name      string `json:"name"`
	Protected bool   `json:"protected"`
	Commit    struct {
		ID        string     `json:"id"`
		Timestamp *time.Time `json:"timestamp"`
	} `json:"commit"`
}

type prBranch struct {
	Ref  string      `json:"ref"`
	SHA  string      `json:"sha"`
	Repo *repository `json:"repo"`
}

type pullRequest struct {
	Number             int64      `json:"number"`
	Title              string     `json:"title"`
	Body               string     `json:"body"`
	State              string     `json:"state"`
	Draft              bool       `json:"draft"`
	Merged             bool       `json:"merged"`
	Mergeable          bool       `json:"mergeable"`
	HTMLURL            string     `json:"html_url"`
	User               account    `json:"user"`
	Labels             []label    `json:"labels"`
	Assignees          []account  `json:"assignees"`
	RequestedReviewers []account  `json:"requested_reviewers"`
	Head               prBranch   `json:"head"`
	Base               prBranch   `json:"base"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
	ClosedAt           *time.Time `json:"closed_at"`
	MergedAt           *time.Time `json:"merged_at"`
}

type issue struct {
	Number      int64      `json:"number"`
	Title       string     `json:"title"`
	Body        string     `json:"body"`
	State       string     `json:"state"`
	Locked      bool       `json:"is_locked"`
	HTMLURL     string     `json:"html_url"`
	User        account    `json:"user"`
	Labels      []label    `json:"labels"`
	Assignees   []account  `json:"assignees"`
	Comments    int        `json:"comments"`
	PullRequest *struct{}  `json:"pull_request"`
	CreatedAt   time.Time  `json:"created_at"`
	UpdatedAt   time.Time  `json:"updated_at"`
	ClosedAt    *time.Time `json:"closed_at"`
}

type workflow struct {
	ID      string `json:"id"`
	Name    string `json:"name"`
	Path    string `json:"path"`
	State   string `json:"state"`
	HTMLURL string `json:"html_url"`
}

// workflowDirs are where Gitea and Forgejo look for Actions workflows; a server without the workflows API is read through these.
var workflowDirs = []string{".forgejo/workflows", ".gitea/workflows", ".github/workflows"}

func (d *discovery) addChildren(ctx context.Context, r *repository, parent string) error {
	path := repoPath(d.config.Owner, r.Name)
	full := d.fullName(r)
	key := func(rest ...string) []string { return append([]string{d.config.Owner, r.Name}, rest...) }

	var pulls []pullRequest
	if r.HasPulls && (d.config.IncludePullRequests || (d.config.IncludeBranches && d.config.Branches == branchesActive)) {
		var err error
		if pulls, err = getPaged[pullRequest](ctx, d.c, path+"/pulls", url.Values{"state": {"open"}}, maxChildren); err != nil {
			return fmt.Errorf("listing open pull requests: %w", err)
		}
	}
	if d.config.IncludeBranches && !r.Empty {
		branches, err := getPaged[branch](ctx, d.c, path+"/branches", nil, maxChildren)
		if err != nil {
			return fmt.Errorf("listing branches: %w", err)
		}
		if d.config.Branches == branchesActive {
			branches = d.active(r, branches, pulls)
		}
		for _, b := range branches {
			metadata := map[string]any{
				"repository": full,
				"branch":     b.Name,
				"default":    b.Name == r.DefaultBranch,
				"protected":  b.Protected,
				"commit_sha": b.Commit.ID,
			}
			link := ""
			if r.HTMLURL != "" {
				link = r.HTMLURL + "/src/branch/" + escapePath(b.Name)
				metadata["url"] = link
			}
			d.add(branchType, full+":"+b.Name, "", link, parent, key(b.Name), metadata, nil)
		}
	}
	if d.config.IncludePullRequests && r.HasPulls {
		for i := range pulls {
			d.addPullRequest(r, &pulls[i], parent)
		}
		closed, err := d.recentlyClosed(ctx, path)
		if err != nil {
			return fmt.Errorf("listing closed pull requests: %w", err)
		}
		for i := range closed {
			// Only Marmot's own: people's closed pull requests stay out of the catalogue.
			if opensFromOurBranch(d.config, r, &closed[i]) {
				d.addPullRequest(r, &closed[i], parent)
			}
		}
	}
	if d.config.IncludeIssues && r.HasIssues {
		issues, err := getPaged[issue](ctx, d.c, path+"/issues", url.Values{"state": {"open"}, "type": {"issues"}}, maxChildren)
		if err != nil {
			return fmt.Errorf("listing open issues: %w", err)
		}
		for i := range issues {
			// Older servers ignore type and return pull requests too.
			if issues[i].PullRequest == nil {
				d.addIssue(r, &issues[i], parent)
			}
		}
	}
	if d.config.IncludeWorkflows && r.HasActions && !r.Empty {
		workflows, err := d.workflows(ctx, r)
		if err != nil {
			return fmt.Errorf("listing Actions workflows: %w", err)
		}
		for _, w := range workflows {
			metadata := map[string]any{"repository": full, "workflow": oneLine(w.Name), "path": w.Path}
			setString(metadata, "state", w.State)
			setString(metadata, "url", w.HTMLURL)
			d.add(workflowType, full+"/"+w.Path, "", w.HTMLURL, parent, key(w.Path), metadata, nil)
		}
	}
	return nil
}

// recentlyClosed reads one page of the most recently closed pull requests: enough to find those Marmot opened lately, which the catalogue keeps until they drop off it.
func (d *discovery) recentlyClosed(ctx context.Context, path string) ([]pullRequest, error) {
	var closed []pullRequest
	q := url.Values{"state": {"closed"}, "sort": {"recentupdate"}, "limit": {strconv.Itoa(decidedFirst)}, "page": {"1"}}
	if err := d.c.get(ctx, path+"/pulls", q, &closed); err != nil {
		return nil, err
	}
	return closed, nil
}

// active keeps the branches worth cataloguing: the default branch, the head of each open pull request from this repository and any branch whose last commit is within branch_max_age_days. A branch left out is not reported, so one that goes stale leaves the catalogue by itself.
func (d *discovery) active(r *repository, branches []branch, pulls []pullRequest) []branch {
	heads := map[string]bool{}
	for i := range pulls {
		// A fork's branch of the same name is not this repository's.
		if h := pulls[i].Head; h.Repo != nil && strings.EqualFold(h.Repo.FullName, d.fullName(r)) {
			heads[h.Ref] = true
		}
	}
	cutoff := d.now.Add(-d.config.branchMaxAge())
	var out []branch
	for _, b := range branches {
		if b.Name == r.DefaultBranch || heads[b.Name] || (b.Commit.Timestamp != nil && b.Commit.Timestamp.After(cutoff)) {
			out = append(out, b)
		}
	}
	return out
}

func (d *discovery) addPullRequest(r *repository, pr *pullRequest, parent string) {
	full := d.fullName(r)
	metadata := map[string]any{
		"repository":       full,
		"number":           pr.Number,
		"title":            oneLine(pr.Title),
		"author":           pr.User.Login,
		"draft":            pr.Draft,
		"head_branch":      pr.Head.Ref,
		"base_branch":      pr.Base.Ref,
		"url":              pr.HTMLURL,
		"state":            pullRequestState(pr),
		"opened_by_marmot": opensFromOurBranch(d.config, r, pr),
		"created_at":       pr.CreatedAt.UTC().Format(time.RFC3339),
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
	number := strconv.FormatInt(pr.Number, 10)
	if mrn, ok := d.add(pullRequestType, full+"#"+number, pr.Title, pr.HTMLURL, parent, []string{d.config.Owner, r.Name, number}, metadata, labels); ok {
		d.document(mrn, pr.Body, maxBodyBytes)
	}
}

// pullRequestState is open, closed or merged: Gitea's state says closed for a merged pull request too.
func pullRequestState(pr *pullRequest) string {
	switch {
	case pr.Merged || pr.MergedAt != nil:
		return "merged"
	case pr.State == "closed":
		return "closed"
	}
	return "open"
}

func (d *discovery) addIssue(r *repository, is *issue, parent string) {
	full := d.fullName(r)
	metadata := map[string]any{
		"repository": full,
		"number":     is.Number,
		"title":      oneLine(is.Title),
		"author":     is.User.Login,
		"url":        is.HTMLURL,
		"created_at": is.CreatedAt.UTC().Format(time.RFC3339),
	}
	setLogins(metadata, "assignees", is.Assignees)
	labels := labelNames(is.Labels)
	if len(labels) > 0 {
		metadata["labels"] = labels
	}
	number := strconv.FormatInt(is.Number, 10)
	if mrn, ok := d.add(issueType, full+"#"+number, is.Title, is.HTMLURL, parent, []string{d.config.Owner, r.Name, number}, metadata, labels); ok {
		d.document(mrn, is.Body, maxBodyBytes)
	}
}

// workflows lists a repository's Actions workflows through the workflows API, or, on a server without it such as Forgejo, from the workflow files on the default branch.
func (d *discovery) workflows(ctx context.Context, r *repository) ([]workflow, error) {
	path := repoPath(d.config.Owner, r.Name)
	var out struct {
		Workflows []workflow `json:"workflows"`
	}
	err := d.c.get(ctx, path+"/actions/workflows", nil, &out)
	if err == nil {
		slices.SortFunc(out.Workflows, func(a, b workflow) int { return strings.Compare(a.Path, b.Path) })
		return out.Workflows, nil
	}
	if !isNotFound(err) {
		return nil, err
	}
	var found []workflow
	for _, dir := range workflowDirs {
		var entries []contentEntry
		err := d.c.get(ctx, path+"/contents/"+escapePath(dir), url.Values{"ref": {r.DefaultBranch}}, &entries)
		if err != nil {
			if err := optional(err); err != nil {
				return nil, err
			}
			continue
		}
		for _, e := range entries {
			lower := strings.ToLower(e.Name)
			if e.Type == "file" && (strings.HasSuffix(lower, ".yml") || strings.HasSuffix(lower, ".yaml")) {
				found = append(found, workflow{ID: e.Name, Name: e.Name, Path: e.Path, HTMLURL: e.HTMLURL})
			}
		}
	}
	return found, nil
}

type pkg struct {
	Type       string      `json:"type"`
	Name       string      `json:"name"`
	Repository *repository `json:"repository"`
}

// addPackages catalogues the owner's packages, one asset per type and name whatever its versions, under the repository each is linked to when that is catalogued, else under the organisation.
func (d *discovery) addPackages(ctx context.Context, ownerMRN string) error {
	pkgs, err := getPaged[pkg](ctx, d.c, "/packages/"+url.PathEscape(d.config.Owner), nil, maxPackages)
	if err != nil {
		return fmt.Errorf("listing packages (turn include_packages off if the token may not read them): %w", err)
	}
	slices.SortStableFunc(pkgs, func(a, b pkg) int {
		if c := strings.Compare(a.Type, b.Type); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	for _, p := range pkgs {
		if p.Type == "" || p.Name == "" {
			continue
		}
		link := d.ownerURL + "/-/packages/" + url.PathEscape(p.Type) + "/" + url.PathEscape(p.Name)
		metadata := map[string]any{"owner": d.config.Owner, "package_type": p.Type, "package": p.Name, "url": link}
		parent := ownerMRN
		if p.Repository != nil && p.Repository.FullName != "" {
			if mrn, ok := d.repoMRNs[strings.ToLower(p.Repository.FullName)]; ok {
				metadata["repository"] = p.Repository.FullName
				parent = mrn
			} else if !d.config.inScope(p.Repository) {
				// Linked to a repository the settings leave out, so the package is left out too.
				continue
			}
		}
		d.add(packageType, d.config.Owner+"/"+p.Type+"/"+p.Name, "", link, parent, []string{d.config.Owner, p.Type, p.Name}, metadata, nil)
	}
	return nil
}

func setLogins(metadata map[string]any, key string, accounts []account) {
	var logins []string
	for _, a := range accounts {
		if a.Login != "" && !slices.Contains(logins, a.Login) {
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
