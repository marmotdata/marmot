// Package sentry catalogues the organizations, teams, projects, cron monitors and alerts of a Sentry account, with team ownership, code mappings to GitHub and GitLab repositories and monitors as lineage. Its tools read issues and releases, and resolve, assign, ignore and comment on issues in the projects a runner allows; its trigger reports new and regressed issues.
package sentry

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	provider         = "Sentry"
	organizationType = "Organization"
	teamType         = "Team"
	projectType      = "Project"
	monitorType      = "Cron Monitor"
	alertType        = "Alert"

	defaultURL = "https://sentry.io"
)

// slugPattern is the shape of a Sentry organization, team or project slug.
var slugPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,49}$`)

// Config for the Sentry plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	URL string `json:"url,omitempty" label:"Sentry address" description:"Address of Sentry: https://sentry.io, https://de.sentry.io for an organization in the EU region, or your self-hosted Sentry. It must use https." default:"https://sentry.io"`
	// Token is asked for only without a connection: connected, Marmot sets it to an OAuth access token from the Sentry connection before every run.
	Token string `json:"token,omitempty" label:"Auth token" description:"A Sentry auth token: an organization token, or a personal token with org:read, project:read, team:read and alerts:read. Tools that change issues also need event:write." sensitive:"true" show_when:"connection:unset"`
	// Connection is what "Connect to Sentry" stores. It is not a credential: Marmot trades it for an access token and sets Token.
	Connection string `json:"connection,omitempty" label:"Sentry connection" description:"Set by Marmot when the pipeline is connected to Sentry." hidden:"true" sensitive:"true"`

	Organizations []string `json:"organizations,omitempty" group:"Discovery" label:"Organizations" description:"Slugs of the organizations to catalog. Empty catalogs every organization the token can see; a listed one the token cannot see fails the run."`
	Projects      []string `json:"projects,omitempty" group:"Discovery" label:"Projects" description:"Slugs of the projects to catalog. Empty catalogs every project."`

	IncludeTeams        bool `json:"include_teams" group:"Discovery" label:"Teams" description:"Catalog teams, with the projects each one owns." default:"true"`
	IncludeMonitors     bool `json:"include_monitors" group:"Discovery" label:"Cron monitors" description:"Catalog cron monitors with their schedules." default:"true"`
	IncludeAlerts       bool `json:"include_alerts" group:"Discovery" label:"Alerts" description:"Catalog alerts, linked to the projects they listen to. Needs the workflows API, so turn it off for an older self-hosted Sentry." default:"true"`
	IncludeCodeMappings bool `json:"include_code_mappings" group:"Discovery" label:"Code mappings" description:"Read code mappings as lineage from GitHub and GitLab repositories to projects." default:"true"`

	RepositoryZones map[string]string `json:"repository_zones,omitempty" group:"Advanced" label:"Repository zones" description:"Marmot zone of the GitHub or GitLab plugin for each repository host, such as github.example.com: corp."`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on the changes tools may make. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// Example configuration for the plugin
var _ = `
url: "https://sentry.io"
token: "${SENTRY_AUTH_TOKEN}"
organizations:
  - "acme"
tags:
  - "sentry"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "sentry",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Sentry",
		Description:   "Discover organizations, teams, projects, cron monitors and alerts from Sentry, with code mappings to GitHub and GitLab repositories as lineage",
		Icon:          "sentry",
		Category:      "observability",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Unread Parts"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(OrganizationFields{}, organizationType, "Sentry organization metadata fields"),
			pluginsdk.AssetSchemaOf(TeamFields{}, teamType, "Sentry team metadata fields"),
			pluginsdk.AssetSchemaOf(ProjectFields{}, projectType, "Sentry project metadata fields"),
			pluginsdk.AssetSchemaOf(CronMonitorFields{}, monitorType, "Sentry cron monitor metadata fields"),
			pluginsdk.AssetSchemaOf(AlertFields{}, alertType, "Sentry alert metadata fields"),
		},
	}
}

// Source implements the Sentry plugin.
type Source struct {
	// now is the clock; nil is the real one. Tests set it.
	now func() time.Time
	// transport replaces the HTTP transport. Only tests set it, to trust a fake's certificate.
	transport http.RoundTripper
}

var _ pluginsdk.Source = (*Source)(nil)

func (s *Source) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// loadConfig decodes, defaults and checks a raw config without calling Sentry. Discovery, tools and triggers share it, since the host starts a fresh process for each call.
func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	if config.URL == "" {
		config.URL = defaultURL
	}
	// Every include defaults to true, which a bool's zero value cannot say, so an absent key is what turns it on.
	for key, field := range map[string]*bool{
		"include_teams":         &config.IncludeTeams,
		"include_monitors":      &config.IncludeMonitors,
		"include_alerts":        &config.IncludeAlerts,
		"include_code_mappings": &config.IncludeCodeMappings,
	} {
		if _, ok := rawConfig[key]; !ok {
			*field = true
		}
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	base, err := normaliseURL(config.URL)
	if err != nil {
		return nil, err
	}
	config.URL = base
	for _, list := range []struct {
		name  string
		slugs []string
	}{{"organizations", config.Organizations}, {"projects", config.Projects}} {
		for _, s := range list.slugs {
			if !slugPattern.MatchString(s) {
				return nil, fmt.Errorf("%s: %q is not a Sentry slug", list.name, s)
			}
		}
	}
	zones := map[string]string{}
	for host, zone := range config.RepositoryZones {
		zones[strings.ToLower(strings.TrimSpace(host))] = strings.TrimSpace(zone)
	}
	config.RepositoryZones = zones
	if err := config.Tools.Validate(); err != nil {
		return nil, err
	}
	return config, nil
}

// normaliseURL checks Sentry's address: https, a host and nothing after it, since the token travels with every request.
func normaliseURL(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil {
		return "", fmt.Errorf("url: %w", err)
	}
	if u.Scheme != "https" || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("url: %q must be an https address such as https://sentry.io", raw)
	}
	path := strings.TrimRight(u.Path, "/")
	path = strings.TrimSuffix(path, apiPath)
	return "https://" + strings.ToLower(u.Host) + path, nil
}

var errConnectionNotExchanged = errors.New("this pipeline is connected to Sentry, which this Marmot cannot use; set an auth token instead")

// credential returns the token to call Sentry with. A token alongside a connection is the access token Marmot set from it; a connection left in the config with no token means this Marmot could not exchange it. Sentry takes both as a bearer token.
func (c *Config) credential() (string, error) {
	switch {
	case c.Token != "":
		return c.Token, nil
	case c.Connection != "":
		return "", errConnectionNotExchanged
	}
	return "", errors.New("no Sentry auth token: set one, or connect the pipeline to Sentry")
}

// newAPIClient returns a client signed in with the config's credential.
func (s *Source) newAPIClient(ctx context.Context, config *Config, userAgent string) (*client, error) {
	token, err := config.credential()
	if err != nil {
		return nil, err
	}
	c := newClient(ctx, config.URL, token, userAgent)
	if s.transport != nil {
		c.http.Transport = s.transport
	}
	return c, nil
}

// orgAllowed says whether the config lets the plugin read an organization.
func (c *Config) orgAllowed(slug string) bool {
	return len(c.Organizations) == 0 || slices.Contains(c.Organizations, slug)
}

// projectAllowed says whether the config lets the plugin read a project.
func (c *Config) projectAllowed(slug string) bool {
	return len(c.Projects) == 0 || slices.Contains(c.Projects, slug)
}

// Validate validates the plugin configuration without calling Sentry.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

type organization struct {
	ID          string `json:"id"`
	Slug        string `json:"slug"`
	Name        string `json:"name"`
	DateCreated string `json:"dateCreated"`
	Links       struct {
		OrganizationURL string `json:"organizationUrl"`
	} `json:"links"`
}

type teamRef struct {
	ID   string `json:"id"`
	Slug string `json:"slug"`
	Name string `json:"name"`
}

type team struct {
	ID          string `json:"id"`
	Slug        string `json:"slug"`
	Name        string `json:"name"`
	DateCreated string `json:"dateCreated"`
}

type project struct {
	ID           string    `json:"id"`
	Slug         string    `json:"slug"`
	Name         string    `json:"name"`
	Platform     string    `json:"platform"`
	DateCreated  string    `json:"dateCreated"`
	Teams        []teamRef `json:"teams"`
	Environments []string  `json:"environments"`
}

type repository struct {
	ID       string            `json:"id"`
	Name     string            `json:"name"`
	URL      string            `json:"url"`
	Provider map[string]string `json:"provider"`
	Status   string            `json:"status"`
}

type codeMapping struct {
	ID            string `json:"id"`
	ProjectID     string `json:"projectId"`
	ProjectSlug   string `json:"projectSlug"`
	RepoID        string `json:"repoId"`
	RepoName      string `json:"repoName"`
	StackRoot     string `json:"stackRoot"`
	SourceRoot    string `json:"sourceRoot"`
	DefaultBranch string `json:"defaultBranch"`
}

type actor struct {
	Type string `json:"type"`
	ID   string `json:"id"`
	Name string `json:"name"`
}

type monitor struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Slug        string `json:"slug"`
	Status      string `json:"status"`
	IsMuted     bool   `json:"isMuted"`
	DateCreated string `json:"dateCreated"`
	Config      struct {
		ScheduleType          string `json:"schedule_type"`
		Schedule              any    `json:"schedule"`
		CheckinMargin         *int   `json:"checkin_margin"`
		MaxRuntime            *int   `json:"max_runtime"`
		Timezone              string `json:"timezone"`
		FailureIssueThreshold *int   `json:"failure_issue_threshold"`
		RecoveryThreshold     *int   `json:"recovery_threshold"`
	} `json:"config"`
	Project struct {
		ID   string `json:"id"`
		Slug string `json:"slug"`
	} `json:"project"`
	Owner *actor `json:"owner"`
}

type condition struct {
	Type string `json:"type"`
}

type workflow struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Type        string  `json:"type"`
	DateCreated string  `json:"dateCreated"`
	Environment *string `json:"environment"`
	Enabled     bool    `json:"enabled"`
	Owner       *string `json:"owner"`
	DetectorIDs []any   `json:"detectorIds"`
	Config      struct {
		Frequency *int `json:"frequency"`
	} `json:"config"`
	Triggers struct {
		Conditions []condition `json:"conditions"`
	} `json:"triggers"`
	ActionFilters []struct {
		Conditions []condition `json:"conditions"`
		Actions    []struct {
			Type string `json:"type"`
		} `json:"actions"`
	} `json:"actionFilters"`
}

type detector struct {
	ID        string `json:"id"`
	ProjectID string `json:"projectId"`
}

// Discover catalogues the account. Any read that fails fails the run, so a denied or broken call never sends objects with fields missing or reads as their removal.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c, err := s.newAPIClient(ctx, config, "marmot-plugin-sentry")
	if err != nil {
		return nil, err
	}
	orgs, err := list[organization](ctx, c, "/organizations/", nil)
	if err != nil {
		return nil, fmt.Errorf("listing Sentry organizations: %w", err)
	}
	b := newBuilder(config)
	seen := 0
	for i := range orgs {
		org := &orgs[i]
		if !config.orgAllowed(org.Slug) {
			continue
		}
		seen++
		if err := b.discoverOrg(ctx, c, org); err != nil {
			return nil, err
		}
	}
	// A named organization the token cannot see is a configuration or permission fault, not an empty account.
	if len(config.Organizations) > seen {
		var missing []string
		for _, want := range config.Organizations {
			if !slices.ContainsFunc(orgs, func(o organization) bool { return o.Slug == want }) {
				missing = append(missing, want)
			}
		}
		return nil, fmt.Errorf("the token cannot see the Sentry organization(s) %s", strings.Join(missing, ", "))
	}
	log.Info().
		Int("assets", len(b.result.Assets)).
		Int("lineage", len(b.result.Lineage)).
		Msg("Sentry discovery completed")
	return b.result, nil
}

// builder turns what was read into assets and edges.
type builder struct {
	config *Config
	result *pluginsdk.DiscoveryResult
	seen   map[string]bool
	edges  map[string]bool
}

func newBuilder(config *Config) *builder {
	return &builder{
		config: config,
		result: &pluginsdk.DiscoveryResult{},
		seen:   map[string]bool{},
		edges:  map[string]bool{},
	}
}

// orgState holds what one organization's assets need from each other.
type orgState struct {
	org        *organization
	link       string
	mrn        string
	teamMRN    map[string]string
	teamSlug   map[string]string
	projectMRN map[string]string
	projectBy  map[string]*project
}

func (b *builder) discoverOrg(ctx context.Context, c *client, org *organization) error {
	slug := url.PathEscape(org.Slug)
	st := &orgState{
		org:        org,
		link:       orgLink(b.config.URL, org),
		mrn:        b.config.AssetMRN(organizationType, provider, org.Slug),
		teamMRN:    map[string]string{},
		teamSlug:   map[string]string{},
		projectMRN: map[string]string{},
		projectBy:  map[string]*project{},
	}
	metadata := map[string]any{"organization_id": org.ID, "slug": org.Slug}
	putIf(metadata, "url", st.link)
	putIf(metadata, "created_at", org.DateCreated)
	b.add(organizationType, oneLine(org.Name), st.mrn, "", st.link, metadata)

	if b.config.IncludeTeams {
		teams, err := list[team](ctx, c, "/organizations/"+slug+"/teams/", nil)
		if err != nil {
			return fmt.Errorf("listing the teams of Sentry organization %s: %w", org.Slug, err)
		}
		for _, t := range teams {
			mrn := b.config.AssetMRN(teamType, provider, org.Slug, t.Slug)
			st.teamMRN[t.ID] = mrn
			st.teamSlug[t.ID] = t.Slug
			md := map[string]any{"team_id": t.ID, "slug": t.Slug, "organization": org.Slug}
			putIf(md, "created_at", t.DateCreated)
			name := oneLine(t.Name)
			if name == "" {
				name = t.Slug
			}
			if b.add(teamType, name, mrn, "", "", md) {
				b.edge(st.mrn, mrn, "CONTAINS")
			}
		}
	}

	projects, err := list[project](ctx, c, "/organizations/"+slug+"/projects/", nil)
	if err != nil {
		return fmt.Errorf("listing the projects of Sentry organization %s: %w", org.Slug, err)
	}
	var kept []*project
	for i := range projects {
		p := &projects[i]
		if !b.config.projectAllowed(p.Slug) {
			continue
		}
		kept = append(kept, p)
		st.projectMRN[p.ID] = b.config.AssetMRN(projectType, provider, org.Slug, p.Slug)
		st.projectBy[p.ID] = p
	}

	mappings := map[string][]codeMapping{}
	repos := map[string]repository{}
	if b.config.IncludeCodeMappings && len(kept) > 0 {
		list, err := list[repository](ctx, c, "/organizations/"+slug+"/repos/", nil)
		if err != nil {
			return fmt.Errorf("listing the repositories of Sentry organization %s: %w", org.Slug, err)
		}
		for _, r := range list {
			repos[r.ID] = r
		}
		cms, err := listCodeMappings(ctx, c, slug)
		if err != nil {
			return fmt.Errorf("listing the code mappings of Sentry organization %s: %w", org.Slug, err)
		}
		for _, m := range cms {
			if _, ok := st.projectBy[m.ProjectID]; ok {
				mappings[m.ProjectID] = append(mappings[m.ProjectID], m)
			}
		}
	}
	for _, p := range kept {
		b.addProject(st, p, mappings[p.ID], repos)
	}

	if b.config.IncludeMonitors && len(kept) > 0 {
		monitors, err := list[monitor](ctx, c, "/organizations/"+slug+"/monitors/", nil)
		if err != nil {
			return fmt.Errorf("listing the cron monitors of Sentry organization %s: %w", org.Slug, err)
		}
		for i := range monitors {
			b.addMonitor(st, &monitors[i])
		}
	}

	if b.config.IncludeAlerts && len(kept) > 0 {
		workflows, err := list[workflow](ctx, c, "/organizations/"+slug+"/workflows/", nil)
		if err != nil {
			return fmt.Errorf("listing the alerts of Sentry organization %s (turn include_alerts off for a Sentry without them): %w", org.Slug, err)
		}
		detectorProject := map[string]string{}
		if slices.ContainsFunc(workflows, func(w workflow) bool { return len(w.DetectorIDs) > 0 }) {
			detectors, err := list[detector](ctx, c, "/organizations/"+slug+"/detectors/", nil)
			if err != nil {
				return fmt.Errorf("listing the monitors behind the alerts of Sentry organization %s: %w", org.Slug, err)
			}
			for _, d := range detectors {
				detectorProject[d.ID] = d.ProjectID
			}
		}
		for i := range workflows {
			b.addAlert(st, &workflows[i], detectorProject)
		}
	}
	return nil
}

// listCodeMappings reads every code mapping of an organization.
func listCodeMappings(ctx context.Context, c *client, orgSlug string) ([]codeMapping, error) {
	return list[codeMapping](ctx, c, "/organizations/"+orgSlug+"/code-mappings/", nil)
}

// orgLink is the organization's address in Sentry's web app: its own subdomain on sentry.io, the organizations path elsewhere.
func orgLink(base string, org *organization) string {
	if u := strings.TrimRight(org.Links.OrganizationURL, "/"); strings.HasPrefix(u, "https://") {
		return u
	}
	return base + "/organizations/" + url.PathEscape(org.Slug)
}

func (b *builder) addProject(st *orgState, p *project, mappings []codeMapping, repos map[string]repository) {
	mrn := st.projectMRN[p.ID]
	link := st.link + "/projects/" + url.PathEscape(p.Slug) + "/"
	metadata := map[string]any{"project_id": p.ID, "slug": p.Slug, "organization": st.org.Slug, "url": link}
	putIf(metadata, "platform", p.Platform)
	putIf(metadata, "created_at", p.DateCreated)
	var teams []string
	for _, t := range p.Teams {
		if t.Slug != "" && !slices.Contains(teams, t.Slug) {
			teams = append(teams, t.Slug)
		}
	}
	sort.Strings(teams)
	if len(teams) > 0 {
		metadata["teams"] = teams
		metadata["owners"] = teams
		if len(teams) == 1 {
			metadata["owner"] = teams[0]
		}
	}
	envs := slices.Clone(p.Environments)
	sort.Strings(envs)
	putList(metadata, "environments", slices.Compact(envs))

	slices.SortFunc(mappings, func(a, b codeMapping) int { return strings.Compare(a.ID, b.ID) })
	var repoNames, lines, repoMRNs []string
	for _, m := range mappings {
		r, known := repos[m.RepoID]
		name := oneLine(m.RepoName)
		if known && name == "" {
			name = oneLine(r.Name)
		}
		if name != "" && !slices.Contains(repoNames, name) {
			repoNames = append(repoNames, name)
		}
		line := name
		if m.DefaultBranch != "" {
			line += "@" + oneLine(m.DefaultBranch)
		}
		lines = append(lines, fmt.Sprintf("%s: %s -> %s", line, displayRoot(m.StackRoot), displayRoot(m.SourceRoot)))
		if known {
			if rm, ok := repositoryMRN(r.Provider["id"], r.URL, b.config.RepositoryZones); ok && !slices.Contains(repoMRNs, rm) {
				repoMRNs = append(repoMRNs, rm)
			}
		}
	}
	putList(metadata, "repositories", repoNames)
	putList(metadata, "code_mappings", lines)

	name := oneLine(p.Name)
	if name == "" {
		name = p.Slug
	}
	if !b.add(projectType, name, mrn, "", link, metadata) {
		return
	}
	owned := false
	for _, t := range p.Teams {
		if parent, ok := st.teamMRN[t.ID]; ok {
			b.edge(parent, mrn, "CONTAINS")
			owned = true
		}
	}
	if !owned {
		b.edge(st.mrn, mrn, "CONTAINS")
	}
	for _, rm := range repoMRNs {
		b.edge(rm, mrn, "DEPENDS_ON")
	}
}

// displayRoot shows an empty code mapping root, which matches every path, as a slash.
func displayRoot(s string) string {
	if s = oneLine(s); s == "" {
		return "/"
	}
	return s
}

func (b *builder) addMonitor(st *orgState, m *monitor) {
	projectMRN, ok := st.projectMRN[m.Project.ID]
	if !ok {
		// A monitor of a project outside the run stays out with it.
		return
	}
	projectSlug := st.projectBy[m.Project.ID].Slug
	// Newer Sentry scopes a monitor's slug to its project, so the project is part of the name.
	mrn := b.config.AssetMRN(monitorType, provider, st.org.Slug, projectSlug, m.Slug)
	metadata := map[string]any{
		"monitor_id":   m.ID,
		"slug":         m.Slug,
		"organization": st.org.Slug,
		"project":      projectSlug,
		"enabled":      m.Status != "disabled",
		"muted":        m.IsMuted,
	}
	putIf(metadata, "schedule_type", m.Config.ScheduleType)
	putIf(metadata, "schedule", scheduleText(m.Config.Schedule))
	putIf(metadata, "timezone", m.Config.Timezone)
	putInt(metadata, "checkin_margin", m.Config.CheckinMargin)
	putInt(metadata, "max_runtime", m.Config.MaxRuntime)
	putInt(metadata, "failure_issue_threshold", m.Config.FailureIssueThreshold)
	putInt(metadata, "recovery_threshold", m.Config.RecoveryThreshold)
	putIf(metadata, "owner", actorName(m.Owner))
	putIf(metadata, "created_at", m.DateCreated)
	name := oneLine(m.Name)
	if name == "" {
		name = m.Slug
	}
	if b.add(monitorType, name, mrn, "", "", metadata) {
		b.edge(mrn, projectMRN, "FEEDS")
	}
}

// scheduleText renders a monitor's schedule: a crontab as it is, an interval such as [1, "day"] as "1 day".
func scheduleText(v any) string {
	switch s := v.(type) {
	case string:
		return oneLine(s)
	case []any:
		parts := make([]string, 0, len(s))
		for _, p := range s {
			switch x := p.(type) {
			case float64:
				parts = append(parts, strconv.FormatFloat(x, 'f', -1, 64))
			case string:
				parts = append(parts, oneLine(x))
			}
		}
		return strings.Join(parts, " ")
	}
	return ""
}

func actorName(a *actor) string {
	if a == nil {
		return ""
	}
	if n := oneLine(a.Name); n != "" {
		return n
	}
	return a.Type + ":" + a.ID
}

func (b *builder) addAlert(st *orgState, w *workflow, detectorProject map[string]string) {
	var projects []string
	for _, raw := range w.DetectorIDs {
		var id string
		switch v := raw.(type) {
		case string:
			id = v
		case float64:
			id = strconv.FormatFloat(v, 'f', -1, 64)
		}
		if pid, ok := detectorProject[id]; ok {
			if pm, ok := st.projectMRN[pid]; ok && !slices.Contains(projects, pm) {
				projects = append(projects, pm)
			}
		}
	}
	sort.Strings(projects)
	mrn := b.config.AssetMRN(alertType, provider, st.org.Slug, w.ID)
	metadata := map[string]any{"alert_id": w.ID, "organization": st.org.Slug, "enabled": w.Enabled}
	if w.Environment != nil {
		putIf(metadata, "environment", oneLine(*w.Environment))
	}
	putInt(metadata, "frequency", w.Config.Frequency)
	var triggers, conditions, actions []string
	for _, c := range w.Triggers.Conditions {
		triggers = appendUnique(triggers, c.Type)
	}
	for _, f := range w.ActionFilters {
		for _, c := range f.Conditions {
			conditions = appendUnique(conditions, c.Type)
		}
		for _, a := range f.Actions {
			actions = appendUnique(actions, a.Type)
		}
	}
	putList(metadata, "triggers", triggers)
	putList(metadata, "conditions", conditions)
	putList(metadata, "actions", actions)
	var slugs []string
	for _, p := range st.projectBy {
		if slices.Contains(projects, st.projectMRN[p.ID]) {
			slugs = append(slugs, p.Slug)
		}
	}
	sort.Strings(slugs)
	putList(metadata, "projects", slugs)
	if w.Owner != nil {
		putIf(metadata, "owner", ownerName(st, *w.Owner))
	}
	putIf(metadata, "created_at", w.DateCreated)
	name := oneLine(w.Name)
	if name == "" {
		name = "Alert " + w.ID
	}
	if !b.add(alertType, name, mrn, "", "", metadata) {
		return
	}
	for _, pm := range projects {
		b.edge(pm, mrn, "FEEDS")
	}
}

// ownerName renders an alert's owner, such as team:456789, as the team's slug when the team is catalogued.
func ownerName(st *orgState, owner string) string {
	owner = oneLine(owner)
	if id, ok := strings.CutPrefix(owner, "team:"); ok {
		if slug, ok := st.teamSlug[id]; ok {
			return slug
		}
	}
	return owner
}

func appendUnique(list []string, v string) []string {
	if v = oneLine(v); v != "" && !slices.Contains(list, v) {
		return append(list, v)
	}
	return list
}

func (b *builder) edge(source, target, kind string) {
	key := source + " " + kind + " " + target
	if source == target || b.edges[key] {
		return
	}
	b.edges[key] = true
	b.result.Lineage = append(b.result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: kind})
}

func (b *builder) add(assetType, name, mrn, description, link string, metadata map[string]any) bool {
	if b.seen[mrn] {
		return false
	}
	b.seen[mrn] = true
	asset := pluginsdk.Asset{
		Name:      &name,
		MRN:       &mrn,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Tags:      pluginsdk.InterpolateTags(b.config.Tags, metadata),
		Sources: []pluginsdk.AssetSource{{
			Name:       provider,
			LastSyncAt: time.Now(),
			Properties: metadata,
			Priority:   1,
		}},
	}
	if d := oneLine(description); d != "" {
		asset.Description = &d
	}
	if u, err := url.Parse(link); err == nil && u.Scheme == "https" {
		asset.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "Sentry", Icon: "sentry", URL: link}}
	}
	b.result.Assets = append(b.result.Assets, asset)
	return true
}

func putIf(m map[string]any, key, value string) {
	if value != "" {
		m[key] = value
	}
}

func putInt(m map[string]any, key string, value *int) {
	if value != nil {
		m[key] = *value
	}
}

func putList(m map[string]any, key string, values []string) {
	if len(values) > 0 {
		m[key] = values
	}
}
