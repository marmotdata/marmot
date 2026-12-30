package atlassian

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// jiraPageSize is the projects or issues asked for per page.
const jiraPageSize = 100

type jiraUser struct {
	AccountID   string `json:"accountId"`
	DisplayName string `json:"displayName"`
}

func (u *jiraUser) name() string {
	if u == nil {
		return ""
	}
	return oneLine(u.DisplayName)
}

type jiraProject struct {
	ID             string    `json:"id"`
	Key            string    `json:"key"`
	Name           string    `json:"name"`
	Description    string    `json:"description"`
	ProjectTypeKey string    `json:"projectTypeKey"`
	Style          string    `json:"style"`
	IsPrivate      bool      `json:"isPrivate"`
	Archived       bool      `json:"archived"`
	Lead           *jiraUser `json:"lead"`
	URL            string    `json:"url"`
	Category       *struct {
		Name string `json:"name"`
	} `json:"projectCategory"`
}

type jiraIssue struct {
	ID     string `json:"id"`
	Key    string `json:"key"`
	Fields struct {
		Summary     string          `json:"summary"`
		Description json.RawMessage `json:"description"`
		Status      *struct {
			Name           string `json:"name"`
			StatusCategory struct {
				Key  string `json:"key"`
				Name string `json:"name"`
			} `json:"statusCategory"`
		} `json:"status"`
		IssueType *struct {
			Name string `json:"name"`
		} `json:"issuetype"`
		Priority *struct {
			Name string `json:"name"`
		} `json:"priority"`
		Assignee *jiraUser `json:"assignee"`
		Reporter *jiraUser `json:"reporter"`
		Labels   []string  `json:"labels"`
		Created  string    `json:"created"`
		Updated  string    `json:"updated"`
		Parent   *struct {
			Key string `json:"key"`
		} `json:"parent"`
		issueLimits
	} `json:"fields"`
}

// issueLimitFields are the fields that tell whether only some people may view an issue, for discovery, the tools and the triggers alike.
const issueLimitFields = "security,issuerestriction"

type issueLimits struct {
	// Security is the issue's security level, in a company-managed project.
	Security json.RawMessage `json:"security"`
	// Restriction holds the roles an issue is restricted to, in a team-managed project.
	Restriction json.RawMessage `json:"issuerestriction"`
}

// limited reports whether only some of the people in the project may view the issue. Jira leaves both fields out, or empty, on an issue without a limit.
func (l *issueLimits) limited() bool {
	if s := string(l.Security); s != "" && s != "null" {
		return true
	}
	if r := string(l.Restriction); r == "" || r == "null" {
		return false
	}
	var restriction struct {
		Roles *map[string]json.RawMessage `json:"issuerestrictions"`
	}
	return json.Unmarshal(l.Restriction, &restriction) != nil || restriction.Roles == nil || len(*restriction.Roles) > 0
}

// issueFields are the fields asked of each issue: enough for the asset,
// and nothing more, which keeps pages large.
const issueFields = "summary,description,status,issuetype,priority,assignee,reporter,labels,created,updated,parent," + issueLimitFields

func (b *builder) jira(ctx context.Context) error {
	projects, err := b.listProjects(ctx)
	if err != nil {
		return fmt.Errorf("listing Jira projects: %w", err)
	}
	b.noProjects = len(projects) == 0 && len(b.config.Projects) == 0
	for _, k := range b.config.Projects {
		if !slices.ContainsFunc(projects, func(p jiraProject) bool { return p.Key == k }) {
			log.Warn().Str("project", k).Msg("Configured Jira project is not on the site, or the credential cannot browse it")
			b.result.NotRead = append(b.result.NotRead, pluginsdk.NotRead{Under: b.config.AssetMRN(projectType, jiraProvider, b.host, k), Type: projectType, Reason: "Some Jira projects the pipeline names are not on the site, or the login may not browse them. Take those that are gone out of the pipeline."})
		}
	}
	// Issues are added once all are read, as an issue's parent may be in another project.
	type readProject struct {
		project *jiraProject
		mrn     string
		issues  []jiraIssue
		open    bool
	}
	var read []readProject
	private, limitedIssues := map[string]bool{}, map[string]bool{}
	limited := 0
	for i := range projects {
		p := &projects[i]
		if len(b.config.Projects) > 0 && !slices.Contains(b.config.Projects, p.Key) {
			private[p.Key] = p.IsPrivate
			continue
		}
		if p.IsPrivate && !slices.Contains(b.config.Projects, p.Key) {
			limited++
			private[p.Key] = true
			b.left = append(b.left, leftOut{b.config.AssetMRN(projectType, jiraProvider, b.host, p.Key), projectType, jiraProvider})
			continue
		}
		mrn := b.addProject(p)
		if mrn == "" || !b.config.IncludeIssues {
			continue
		}
		issues, err := b.listIssues(ctx, p.Key)
		if err != nil {
			log.Warn().Err(err).Str("project", p.Key).Msg("Failed to list Jira issues")
			b.result.NotRead = append(b.result.NotRead, notListed(mrn, issueType, "issues of some Jira projects"))
		}
		for j := range issues {
			if issues[j].Fields.limited() {
				limited++
				limitedIssues[issues[j].Key] = true
				b.left = append(b.left, leftOut{b.config.AssetMRN(issueType, jiraProvider, b.host, p.Key, issues[j].Key), issueType, jiraProvider})
			}
		}
		open := false
		if b.config.IncludeContent && len(issues) > 0 {
			if open, err = b.projectOpen(ctx, p); err != nil {
				return fmt.Errorf("reading who can browse Jira project %s: %w", p.Key, err)
			}
		}
		read = append(read, readProject{p, mrn, issues, open})
	}
	for _, r := range read {
		for i := range r.issues {
			is := &r.issues[i]
			if limitedIssues[is.Key] {
				continue
			}
			if parent := is.Fields.Parent; parent != nil && (limitedIssues[parent.Key] || private[projectOf(parent.Key)]) {
				is.Fields.Parent = nil
			}
			b.addIssue(r.project, r.mrn, is, r.open)
		}
	}
	if limited > 0 {
		log.Info().Int("items", limited).Msg("Left out Jira projects and issues that only some people may see")
	}
	return nil
}

// projectOf is the key of the project an issue key names.
func projectOf(issueKey string) string {
	return issueKey[:max(strings.LastIndex(issueKey, "-"), 0)]
}

// listProjects pages through every project the credential can browse.
func (b *builder) listProjects(ctx context.Context) ([]jiraProject, error) {
	var out []jiraProject
	for startAt := 0; ; {
		q := url.Values{
			"startAt":    {strconv.Itoa(startAt)},
			"maxResults": {strconv.Itoa(jiraPageSize)},
			"expand":     {"description,lead,url"},
		}
		var page struct {
			Values []jiraProject `json:"values"`
			IsLast bool          `json:"isLast"`
		}
		if err := b.client.get(ctx, b.client.jira, "/rest/api/3/project/search", q, &page); err != nil {
			return nil, err
		}
		out = append(out, page.Values...)
		if page.IsLast || len(page.Values) == 0 {
			return out, nil
		}
		startAt += len(page.Values)
	}
}

// listIssues reads a project's issues, most recently updated first, with
// the enhanced JQL search. Its JQL must be bounded, which the project
// clause is.
func (b *builder) listIssues(ctx context.Context, key string) ([]jiraIssue, error) {
	jql := fmt.Sprintf(`project = "%s" AND statusCategory != Done ORDER BY updated DESC`, key)
	if b.config.IncludeClosedIssues {
		jql = fmt.Sprintf(`project = "%s" ORDER BY updated DESC`, key)
	}
	var out []jiraIssue
	token := ""
	seen := map[string]bool{}
	for calls := 0; len(out) < b.config.MaxIssues; calls++ {
		q := url.Values{
			"jql":        {jql},
			"maxResults": {strconv.Itoa(min(jiraPageSize, b.config.MaxIssues-len(out)))},
			"fields":     {issueFields},
		}
		if token != "" {
			q.Set("nextPageToken", token)
		}
		var page struct {
			Issues        []jiraIssue `json:"issues"`
			NextPageToken string      `json:"nextPageToken"`
			IsLast        bool        `json:"isLast"`
		}
		if err := b.client.get(ctx, b.client.jira, "/rest/api/3/search/jql", q, &page); err != nil {
			return out, err
		}
		out = append(out, page.Issues...)
		// An empty page can have more after it.
		if page.IsLast || page.NextPageToken == "" {
			break
		}
		if seen[page.NextPageToken] || calls == maxCursorPages {
			return out, fmt.Errorf("searching issues: Jira's pages never end")
		}
		seen[page.NextPageToken] = true
		token = page.NextPageToken
	}
	if len(out) > b.config.MaxIssues {
		out = out[:b.config.MaxIssues]
	}
	return out, nil
}

func (b *builder) addProject(p *jiraProject) string {
	mrn := b.config.AssetMRN(projectType, jiraProvider, b.host, p.Key)
	link := b.client.site + "/browse/" + url.PathEscape(p.Key)
	metadata := map[string]any{
		"site":         b.client.site,
		"project_id":   p.ID,
		"key":          p.Key,
		"project_type": p.ProjectTypeKey,
		"style":        p.Style,
		"private":      p.IsPrivate,
		"url":          link,
	}
	if p.Category != nil && p.Category.Name != "" {
		metadata["category"] = oneLine(p.Category.Name)
	}
	if lead := p.Lead.name(); lead != "" {
		metadata["lead"] = lead
		setOwner(metadata, lead)
	}
	if !b.add(jiraProvider, projectType, oneLine(p.Name), mrn, oneLine(p.Description), link, metadata, nil) {
		return ""
	}
	return mrn
}

func (b *builder) addIssue(p *jiraProject, projectMRN string, is *jiraIssue, open bool) {
	f := &is.Fields
	mrn := b.config.AssetMRN(issueType, jiraProvider, b.host, p.Key, is.Key)
	link := b.client.site + "/browse/" + url.PathEscape(is.Key)
	metadata := map[string]any{
		"site":       b.client.site,
		"key":        is.Key,
		"project":    p.Key,
		"summary":    oneLine(f.Summary),
		"url":        link,
		"created_at": f.Created,
		"updated_at": f.Updated,
	}
	if f.Status != nil {
		metadata["status"] = f.Status.Name
		metadata["status_category"] = f.Status.StatusCategory.Key
	}
	if f.IssueType != nil {
		metadata["issue_type"] = f.IssueType.Name
	}
	if f.Priority != nil {
		metadata["priority"] = f.Priority.Name
	}
	if a := f.Assignee.name(); a != "" {
		metadata["assignee"] = a
		setOwner(metadata, a)
	}
	if r := f.Reporter.name(); r != "" {
		metadata["reporter"] = r
	}
	if f.Parent != nil && f.Parent.Key != "" {
		metadata["parent"] = f.Parent.Key
	}
	var labels []string
	for _, l := range f.Labels {
		if l = oneLine(l); l != "" && !slices.Contains(labels, l) {
			labels = append(labels, l)
		}
	}
	if len(labels) > 0 {
		metadata["labels"] = labels
	}
	if b.add(jiraProvider, issueType, is.Key, mrn, oneLine(f.Summary), link, metadata, labels) {
		b.contains(projectMRN, mrn)
		b.document(jiraProvider, mrn, adfToMarkdown(f.Description), metadata, open)
	}
}
