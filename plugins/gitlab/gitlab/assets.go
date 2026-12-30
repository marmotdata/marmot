package gitlab

import (
	"context"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/rs/zerolog/log"
)

type user struct {
	Username string `json:"username"`
	Name     string `json:"name"`
}

type group struct {
	ID          int    `json:"id"`
	Name        string `json:"name"`
	Path        string `json:"path"`
	FullPath    string `json:"full_path"`
	FullName    string `json:"full_name"`
	Description string `json:"description"`
	Visibility  string `json:"visibility"`
	WebURL      string `json:"web_url"`
	ParentID    int    `json:"parent_id"`
	CreatedAt   string `json:"created_at"`
}

type project struct {
	ID                       int      `json:"id"`
	Name                     string   `json:"name"`
	PathWithNamespace        string   `json:"path_with_namespace"`
	Description              string   `json:"description"`
	DefaultBranch            string   `json:"default_branch"`
	CIConfigPath             string   `json:"ci_config_path"`
	Visibility               string   `json:"visibility"`
	Archived                 bool     `json:"archived"`
	WebURL                   string   `json:"web_url"`
	ReadmeURL                string   `json:"readme_url"`
	Topics                   []string `json:"topics"`
	StarCount                int      `json:"star_count"`
	ForksCount               int      `json:"forks_count"`
	OpenIssuesCount          int      `json:"open_issues_count"`
	IssuesAccessLevel        string   `json:"issues_access_level"`
	IssuesEnabled            *bool    `json:"issues_enabled"`
	MergeRequestsAccessLevel string   `json:"merge_requests_access_level"`
	MergeRequestsEnabled     *bool    `json:"merge_requests_enabled"`
	RepositoryAccessLevel    string   `json:"repository_access_level"`
	BuildsAccessLevel        string   `json:"builds_access_level"`
	CreatedAt                string   `json:"created_at"`
	LastActivityAt           string   `json:"last_activity_at"`
	ForkedFrom               *struct {
		PathWithNamespace string `json:"path_with_namespace"`
	} `json:"forked_from_project"`
	Namespace struct {
		ID       int    `json:"id"`
		Kind     string `json:"kind"`
		FullPath string `json:"full_path"`
	} `json:"namespace"`
}

type branch struct {
	Name      string `json:"name"`
	Default   bool   `json:"default"`
	Protected bool   `json:"protected"`
	Merged    bool   `json:"merged"`
	WebURL    string `json:"web_url"`
	Commit    struct {
		ID            string     `json:"id"`
		CommittedDate *time.Time `json:"committed_date"`
	} `json:"commit"`
}

type mergeRequest struct {
	IID             int      `json:"iid"`
	Title           string   `json:"title"`
	Description     string   `json:"description"`
	State           string   `json:"state"`
	Draft           bool     `json:"draft"`
	SourceBranch    string   `json:"source_branch"`
	TargetBranch    string   `json:"target_branch"`
	SourceProjectID int      `json:"source_project_id"`
	Author          *user    `json:"author"`
	Assignees       []user   `json:"assignees"`
	Reviewers       []user   `json:"reviewers"`
	Labels          []string `json:"labels"`
	WebURL          string   `json:"web_url"`
	CreatedAt       string   `json:"created_at"`
	UpdatedAt       string   `json:"updated_at"`
}

type issue struct {
	IID            int      `json:"iid"`
	Title          string   `json:"title"`
	Description    string   `json:"description"`
	State          string   `json:"state"`
	Confidential   *bool    `json:"confidential"`
	Author         *user    `json:"author"`
	Assignees      []user   `json:"assignees"`
	Labels         []string `json:"labels"`
	UserNotesCount int      `json:"user_notes_count"`
	WebURL         string   `json:"web_url"`
	DueDate        string   `json:"due_date"`
	CreatedAt      string   `json:"created_at"`
	UpdatedAt      string   `json:"updated_at"`
	Milestone      *struct {
		Title string `json:"title"`
	} `json:"milestone"`
}

// codeownersPaths are where GitLab looks for CODEOWNERS, in its order.
var codeownersPaths = []string{"CODEOWNERS", "docs/CODEOWNERS", ".gitlab/CODEOWNERS"}

func (b *builder) addGroup(g *group) {
	mrn := b.mrn(groupType, g.FullPath)
	metadata := map[string]any{
		"group_id":   g.ID,
		"full_path":  g.FullPath,
		"visibility": g.Visibility,
		"url":        g.WebURL,
		"created_at": g.CreatedAt,
	}
	if b.add(groupType, g.FullPath, mrn, g.Description, g.WebURL, metadata, nil) {
		b.groupMRN[g.ID] = mrn
	}
}

func (b *builder) addProject(ctx context.Context, p *project) string {
	mrn := b.mrn(projectType, p.PathWithNamespace)
	metadata := map[string]any{
		"project_id":       p.ID,
		"full_path":        p.PathWithNamespace,
		"namespace":        p.Namespace.FullPath,
		"default_branch":   p.DefaultBranch,
		"visibility":       p.Visibility,
		"archived":         p.Archived,
		"url":              p.WebURL,
		"stars":            p.StarCount,
		"forks":            p.ForksCount,
		"open_issues":      p.OpenIssuesCount,
		"created_at":       p.CreatedAt,
		"last_activity_at": p.LastActivityAt,
	}
	if p.ForkedFrom != nil {
		metadata["forked_from"] = p.ForkedFrom.PathWithNamespace
	}
	var topics []string
	for _, t := range p.Topics {
		if t = oneLine(t); t != "" && !slices.Contains(topics, t) {
			topics = append(topics, t)
		}
	}
	if len(topics) > 0 {
		metadata["topics"] = topics
	}
	code := b.partLimited(p, p.RepositoryAccessLevel)
	if !code && b.config.IncludeOwners && p.DefaultBranch != "" {
		if owners := b.readCodeowners(ctx, p); len(owners) > 0 {
			metadata["owner"] = owners[0]
			metadata["owners"] = owners
		}
	}
	if !b.add(projectType, p.PathWithNamespace, mrn, p.Description, p.WebURL, metadata, topics) {
		return ""
	}
	if !code && b.config.IncludeReadme {
		if readme := b.readReadme(ctx, p); readme != "" {
			b.document(mrn, readme, maxReadmeBytes, b.config.everybody(p, p.RepositoryAccessLevel))
		}
	}
	return mrn
}

// readmePath is the README's path in the repository, taken from the
// project's readme_url, which points at it on the default branch.
func readmePath(p *project) string {
	if p.ReadmeURL == "" || p.DefaultBranch == "" {
		return ""
	}
	_, rest, ok := strings.Cut(p.ReadmeURL, "/-/blob/"+p.DefaultBranch+"/")
	if !ok || rest == "" {
		return ""
	}
	if unescaped, err := url.PathUnescape(rest); err == nil {
		rest = unescaped
	}
	return rest
}

func (b *builder) readFile(ctx context.Context, p *project, path string, limit int) (string, bool) {
	q := url.Values{"ref": {p.DefaultBranch}}
	text, err := b.client.getRaw(ctx, "/projects/"+strconv.Itoa(p.ID)+"/repository/files/"+url.PathEscape(path)+"/raw", q)
	if err != nil {
		if !isNotFound(err) {
			log.Warn().Err(err).Str("project", p.PathWithNamespace).Str("path", path).Msg("Failed to read file")
		}
		return "", false
	}
	if strings.ContainsRune(text, 0) || !utf8.ValidString(text) {
		return "", false
	}
	return capText(text, limit), true
}

func (b *builder) readReadme(ctx context.Context, p *project) string {
	path := readmePath(p)
	if path == "" {
		return ""
	}
	text, _ := b.readFile(ctx, p, path, maxReadmeBytes)
	return text
}

func (b *builder) readCodeowners(ctx context.Context, p *project) []string {
	for _, path := range codeownersPaths {
		if text, ok := b.readFile(ctx, p, path, maxCodeownersBytes); ok {
			return defaultOwners(text)
		}
	}
	return nil
}

// defaultOwners returns the owners of the last catch-all rule outside any
// section, which is who GitLab asks to approve a file no later rule
// claims. Per-path owners say nothing about the project as a whole.
func defaultOwners(text string) []string {
	var owners []string
	inSection := false
	for _, line := range strings.Split(text, "\n") {
		if i := strings.Index(line, " #"); i >= 0 {
			line = line[:i]
		}
		fields := strings.Fields(line)
		if len(fields) == 0 || strings.HasPrefix(fields[0], "#") {
			continue
		}
		if strings.HasPrefix(fields[0], "[") || strings.HasPrefix(fields[0], "^[") {
			inSection = true
			continue
		}
		if !inSection && (fields[0] == "*" || fields[0] == "/**" || fields[0] == "**") && len(fields) > 1 {
			owners = fields[1:]
		}
	}
	return owners
}

// children adds a project's branches (only the active ones unless all),
// open merge requests and open issues, each linked to it by CONTAINS.
func (b *builder) children(ctx context.Context, p *project, parent string) {
	base := "/projects/" + strconv.Itoa(p.ID)
	open := url.Values{"state": {"opened"}, "order_by": {"updated_at"}, "sort": {"desc"}}
	b.leavePart(p)

	// A project answers 403 or 404 for what is turned off in it, as it does for what the token may not read.
	off := func(level string, enabled *bool) bool { return level == "disabled" || enabled != nil && !*enabled }
	var mrs []mergeRequest
	if (b.config.IncludeMergeRequests || b.config.activeBranches()) && !off(p.MergeRequestsAccessLevel, p.MergeRequestsEnabled) && !b.partLimited(p, p.MergeRequestsAccessLevel, p.RepositoryAccessLevel) {
		var err error
		mrs, err = getPaged[mergeRequest](ctx, b.client, base+"/merge_requests", open, maxChildren)
		b.warn(err, p, parent, mergeRequestType, "merge requests")
		if err != nil && !refused(err) && b.config.activeBranches() {
			b.result.NotRead = append(b.result.NotRead, notListed(parent, branchType, "branches of some projects"))
		}
	}
	if b.config.IncludeBranches && p.DefaultBranch != "" && !off(p.RepositoryAccessLevel, nil) && !b.config.membersOnly(p, p.RepositoryAccessLevel) {
		branches, err := getPaged[branch](ctx, b.client, base+"/repository/branches", nil, maxChildren)
		b.warn(err, p, parent, branchType, "branches")
		if b.config.activeBranches() {
			branches = b.active(p, branches, mrs)
		}
		for i := range branches {
			b.addBranch(p, parent, &branches[i])
		}
	}
	if b.config.IncludeMergeRequests {
		for i := range mrs {
			b.addMergeRequest(p, parent, &mrs[i])
		}
	}
	if b.config.IncludeIssues && !off(p.IssuesAccessLevel, p.IssuesEnabled) && !b.partLimited(p, p.IssuesAccessLevel) {
		shared := maps.Clone(open)
		shared.Set("confidential", "false")
		issues, err := getPaged[issue](ctx, b.client, base+"/issues", shared, maxChildren)
		b.warn(err, p, parent, issueType, "issues")
		for i := range issues {
			if confidential(issues[i].Confidential) {
				continue
			}
			b.addIssue(p, parent, &issues[i])
		}
	}
}

// confidential reports whether only some of a project's members may read an issue. One that does not say counts as confidential.
func confidential(c *bool) bool { return c == nil || *c }

// warn notes how listing something of a project went. What a project refuses for good is not unread, or Marmot would keep that of projects gone out of sight for as long.
func (b *builder) warn(err error, p *project, parent, assetType, what string) {
	b.asked[what]++
	if err == nil {
		return
	}
	log.Warn().Err(err).Str("project", p.PathWithNamespace).Msgf("Failed to list %s", what)
	if statusOf(err) == http.StatusForbidden {
		b.forbidden[what]++
	}
	if !refused(err) {
		b.result.NotRead = append(b.result.NotRead, notListed(parent, assetType, what+" of some projects"))
	}
}

// lostRight fails a run whose token may not list something in any project, since it lost that right or never had it.
func (b *builder) lostRight() error {
	var kinds []string
	for _, what := range slices.Sorted(maps.Keys(b.asked)) {
		// Merge requests may be asked for only to tell which branches are active
		if b.forbidden[what] == b.asked[what] && (what != "merge requests" || b.config.IncludeMergeRequests) {
			kinds = append(kinds, what)
		}
	}
	if len(kinds) == 0 {
		return nil
	}
	return fmt.Errorf("GitLab answers 403 for the %s of every project; give the token the read_api scope and an account that may read them, or turn them off in the pipeline", strings.Join(kinds, " and "))
}

// active keeps the default branch, the source branch of each open merge
// request from this project (not a fork's) and any branch whose last
// commit is within the configured days. GitLab's branch list carries each
// branch's last commit date, so no further requests are needed.
func (b *builder) active(p *project, branches []branch, mrs []mergeRequest) []branch {
	heads := map[string]bool{}
	for _, mr := range mrs {
		if mr.SourceProjectID == p.ID {
			heads[mr.SourceBranch] = true
		}
	}
	cutoff := time.Now().Add(-time.Duration(b.config.BranchMaxAgeDays) * 24 * time.Hour)
	var out []branch
	for _, br := range branches {
		if br.Default || br.Name == p.DefaultBranch || heads[br.Name] ||
			br.Commit.CommittedDate != nil && br.Commit.CommittedDate.After(cutoff) {
			out = append(out, br)
		}
	}
	return out
}

func (b *builder) addBranch(p *project, parent string, br *branch) {
	metadata := map[string]any{
		"project":    p.PathWithNamespace,
		"branch":     br.Name,
		"default":    br.Default || br.Name == p.DefaultBranch,
		"protected":  br.Protected,
		"merged":     br.Merged,
		"commit_sha": br.Commit.ID,
	}
	if br.Commit.CommittedDate != nil {
		metadata["committed_at"] = br.Commit.CommittedDate.UTC().Format(time.RFC3339)
	}
	if br.WebURL != "" {
		metadata["url"] = br.WebURL
	}
	mrn := b.mrn(branchType, p.PathWithNamespace, br.Name)
	if b.add(branchType, p.PathWithNamespace+":"+br.Name, mrn, "", br.WebURL, metadata, nil) {
		b.contains(parent, mrn)
	}
}

func usernames(users []user) []string {
	var out []string
	for _, u := range users {
		if u.Username != "" && !slices.Contains(out, u.Username) {
			out = append(out, u.Username)
		}
	}
	return out
}

func cleanLabels(labels []string) []string {
	var out []string
	for _, l := range labels {
		if l = oneLine(l); l != "" && !slices.Contains(out, l) {
			out = append(out, l)
		}
	}
	return out
}

func (b *builder) addMergeRequest(p *project, parent string, mr *mergeRequest) {
	metadata := map[string]any{
		"project":       p.PathWithNamespace,
		"iid":           mr.IID,
		"title":         oneLine(mr.Title),
		"state":         mr.State,
		"draft":         mr.Draft,
		"source_branch": mr.SourceBranch,
		"target_branch": mr.TargetBranch,
		"from_fork":     mr.SourceProjectID != 0 && mr.SourceProjectID != p.ID,
		"url":           mr.WebURL,
		"created_at":    mr.CreatedAt,
		"updated_at":    mr.UpdatedAt,
	}
	if mr.Author != nil {
		metadata["author"] = mr.Author.Username
	}
	if a := usernames(mr.Assignees); len(a) > 0 {
		metadata["assignees"] = a
		metadata["owner"] = a[0]
		metadata["owners"] = a
	}
	if r := usernames(mr.Reviewers); len(r) > 0 {
		metadata["reviewers"] = r
	}
	labels := cleanLabels(mr.Labels)
	if len(labels) > 0 {
		metadata["labels"] = labels
	}
	key := "!" + strconv.Itoa(mr.IID)
	mrn := b.mrn(mergeRequestType, p.PathWithNamespace, key)
	if b.add(mergeRequestType, p.PathWithNamespace+key, mrn, mr.Title, mr.WebURL, metadata, labels) {
		b.contains(parent, mrn)
		b.document(mrn, mr.Description, maxBodyBytes, b.config.everybody(p, p.MergeRequestsAccessLevel, p.RepositoryAccessLevel))
	}
}

func (b *builder) addIssue(p *project, parent string, is *issue) {
	metadata := map[string]any{
		"project":    p.PathWithNamespace,
		"iid":        is.IID,
		"title":      oneLine(is.Title),
		"state":      is.State,
		"comments":   is.UserNotesCount,
		"url":        is.WebURL,
		"created_at": is.CreatedAt,
		"updated_at": is.UpdatedAt,
	}
	if is.Author != nil {
		metadata["author"] = is.Author.Username
	}
	if a := usernames(is.Assignees); len(a) > 0 {
		metadata["assignees"] = a
		metadata["owner"] = a[0]
		metadata["owners"] = a
	}
	if is.DueDate != "" {
		metadata["due_date"] = is.DueDate
	}
	if is.Milestone != nil && is.Milestone.Title != "" {
		metadata["milestone"] = oneLine(is.Milestone.Title)
	}
	labels := cleanLabels(is.Labels)
	if len(labels) > 0 {
		metadata["labels"] = labels
	}
	key := "#" + strconv.Itoa(is.IID)
	mrn := b.mrn(issueType, p.PathWithNamespace, key)
	if b.add(issueType, p.PathWithNamespace+key, mrn, is.Title, is.WebURL, metadata, labels) {
		b.contains(parent, mrn)
		b.document(mrn, is.Description, maxBodyBytes, b.config.everybody(p, p.IssuesAccessLevel))
	}
}
