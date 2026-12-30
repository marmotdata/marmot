// Package linear catalogues the teams, projects, issues and, optionally,
// cycles of a Linear workspace, with project and issue descriptions as
// documentation and CONTAINS edges from each team to what it holds. Its
// tools read issues and change them in the teams a runner allows, and its
// triggers report issues created in, or moved between workflow states of,
// watched teams.
package linear

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// openStatistic marks an asset whose texts everybody around it may read, which lets models and searches read them in Marmot. What only some may see, or nothing is known of, is left out before, so every text that is sent gets it.
const openStatistic = "marmot.text.open"

const (
	provider    = "Linear"
	teamType    = "Team"
	projectType = "Project"
	issueType   = "Issue"
	cycleType   = "Cycle"

	defaultMaxIssues = 1000
	// maxDocBytes caps a description kept as documentation.
	maxDocBytes = 64 << 10
)

// teamKeyPattern is what Linear accepts as a team key.
var teamKeyPattern = regexp.MustCompile(`^[A-Za-z0-9_]{1,10}$`)

// Config for the Linear plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	// Token is asked for only without a connection: connected, Marmot sets
	// it from the Linear connection before every run.
	Token string `json:"token,omitempty" label:"API key" description:"A personal API key from your Linear security settings, or an OAuth access token with read access." sensitive:"true" show_when:"connection:unset"`
	// Connection is what "Connect to Linear" stores. It is not a
	// credential: Marmot trades it for an access token and sets Token.
	Connection string `json:"connection,omitempty" label:"Linear connection" description:"Set by Marmot when the pipeline is connected to Linear." hidden:"true" sensitive:"true"`

	Teams []string `json:"teams,omitempty" label:"Teams" description:"Only catalogue these teams, by key such as ENG. Leave empty for every public team. A private team is catalogued only when it is named here."`

	IncludeProjects     bool `json:"include_projects" group:"What to include" label:"Projects" description:"Catalogue the projects of each team." default:"true"`
	IncludeIssues       bool `json:"include_issues" group:"What to include" label:"Issues" description:"Catalogue open issues: those not completed or cancelled." default:"true"`
	IncludeClosedIssues bool `json:"include_closed_issues" group:"What to include" label:"Closed issues" description:"Catalogue completed and cancelled issues as well." default:"false" show_when:"include_issues:true"`
	IncludeCycles       bool `json:"include_cycles" group:"What to include" label:"Cycles" description:"Catalogue each team's current and upcoming cycles." default:"false"`
	IncludeDescriptions bool `json:"include_descriptions" group:"What to include" label:"Descriptions as documentation" description:"Attach project and issue descriptions to them as documentation." default:"true"`

	MaxIssues int `json:"max_issues_per_team,omitempty" group:"Advanced" label:"Most issues per team" description:"Stop reading a team's issues after this many, most recently updated first." default:"1000" validate:"omitempty,min=1,max=50000"`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on the changes tools may make. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// Example configuration for the plugin
var _ = `
token: "${LINEAR_API_KEY}"
teams:
  - "ENG"
include_cycles: true
tags:
  - "linear"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "linear",
		MarmotVersion: ">=0.17.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Linear",
		Description:   "Discover teams, projects, issues and cycles from a Linear workspace",
		Icon:          "linear",
		Category:      "knowledge",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Documentation", "Unread Parts"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(TeamFields{}, teamType, "Linear team metadata fields"),
			pluginsdk.AssetSchemaOf(ProjectFields{}, projectType, "Linear project metadata fields"),
			pluginsdk.AssetSchemaOf(IssueFields{}, issueType, "Linear issue metadata fields"),
			pluginsdk.AssetSchemaOf(CycleFields{}, cycleType, "Linear cycle metadata fields"),
		},
	}
}

// Source implements the Linear plugin.
type Source struct {
	// endpoint is the GraphQL endpoint; empty is Linear's. Tests point it
	// at a fake.
	endpoint string
	// now is the clock; nil is the real one. Tests set it.
	now func() time.Time
}

func (s *Source) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

var _ pluginsdk.Source = (*Source)(nil)

func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	pluginsdk.ApplyDefaults(config, rawConfig)
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	for _, k := range config.Teams {
		if !teamKeyPattern.MatchString(k) {
			return nil, fmt.Errorf("teams: %q is not a Linear team key", k)
		}
	}
	if config.MaxIssues == 0 {
		config.MaxIssues = defaultMaxIssues
	}
	if err := config.Tools.Validate(); err != nil {
		return nil, err
	}
	return config, nil
}

var errConnectionNotExchanged = errors.New("this pipeline is connected to Linear, which this Marmot cannot use; set an API key instead")

func (c *Config) credential() (string, error) {
	if c.Token != "" {
		return c.Token, nil
	}
	if c.Connection != "" {
		return "", errConnectionNotExchanged
	}
	return "", errors.New("no Linear API key: set token, or connect the pipeline to Linear")
}

// Validate validates the plugin configuration without calling Linear.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

// openTeam reports whether what a team holds may be read through Marmot. Only its members see a private team, or a team inside one, so the pipeline has to name it.
func (c *Config) openTeam(key, visibility string) bool {
	return visibility == "public" || slices.ContainsFunc(c.Teams, func(k string) bool { return strings.EqualFold(k, key) })
}

// Discover catalogues the workspace's teams and what they hold.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	token, err := config.credential()
	if err != nil {
		return nil, err
	}
	c := newClient(s.endpoint, token)
	b := &builder{config: config, result: &pluginsdk.DiscoveryResult{}, teamMRN: map[string]string{}, projectMRN: map[string]string{}, seen: map[string]bool{}}

	var org struct {
		Organization struct {
			Name   string `json:"name"`
			URLKey string `json:"urlKey"`
		} `json:"organization"`
	}
	if err := c.query(ctx, `query { organization { name urlKey } }`, nil, &org); err != nil {
		return nil, fmt.Errorf("reading the Linear workspace: %w", err)
	}
	b.urlKey = org.Organization.URLKey

	teams, err := listTeams(ctx, c)
	if err != nil {
		return nil, fmt.Errorf("listing Linear teams: %w", err)
	}
	for _, k := range config.Teams {
		if !slices.ContainsFunc(teams, func(t team) bool { return strings.EqualFold(t.Key, k) }) {
			log.Warn().Str("team", k).Msg("Configured team is not in the Linear workspace, or the token cannot see it")
		}
	}
	var kept []team
	private := 0
	var left []leftOut
	for _, t := range teams {
		if len(config.Teams) == 0 && !config.openTeam(t.Key, t.Visibility) {
			private++
			left = append(left, leftOut{config.AssetMRN(teamType, provider, t.Key), teamType, provider})
			continue
		}
		if len(config.Teams) == 0 || slices.ContainsFunc(config.Teams, func(k string) bool { return strings.EqualFold(t.Key, k) }) {
			kept = append(kept, t)
			b.addTeam(t)
		}
	}

	if private > 0 {
		log.Info().Int("teams", private).Msg("Left out private teams the pipeline does not name")
	}

	if config.IncludeProjects {
		projects, err := listProjects(ctx, c)
		if err != nil {
			return nil, fmt.Errorf("listing Linear projects: %w", err)
		}
		for i := range projects {
			b.addProject(&projects[i])
		}
	}
	for _, t := range kept {
		if config.IncludeIssues {
			issues, err := listIssues(ctx, c, t.ID, config.IncludeClosedIssues, config.MaxIssues)
			if err != nil {
				log.Warn().Err(err).Str("team", t.Key).Msg("Failed to list Linear issues")
				b.result.NotRead = append(b.result.NotRead, notListed(b.teamMRN[t.ID], issueType, "issues of some teams"))
			}
			for i := range issues {
				b.addIssue(t, &issues[i])
			}
		}
		if config.IncludeCycles && t.CyclesEnabled {
			cycles, err := listCycles(ctx, c, t.ID)
			if err != nil {
				log.Warn().Err(err).Str("team", t.Key).Msg("Failed to list Linear cycles")
				b.result.NotRead = append(b.result.NotRead, notListed(b.teamMRN[t.ID], cycleType, "cycles of some teams"))
			}
			for i := range cycles {
				b.addCycle(t, &cycles[i])
			}
		}
	}

	// An issue of a private team can be in a project another team shares, where nothing tells it from one that is unread, or from one of a run that found nothing.
	if len(left) > 0 && config.IncludeIssues && (len(b.result.NotRead) > 0 || len(b.result.Assets) == 0) && pluginsdk.AcceptsNotRead(ctx) {
		for _, t := range teams {
			if config.openTeam(t.Key, t.Visibility) {
				continue
			}
			issues, err := listIssues(ctx, c, t.ID, true, 0)
			if err != nil {
				log.Warn().Err(err).Msg("Failed to list the issues of a private Linear team, so those in shared projects stay until they can be listed")
				b.result.NotRead = append(b.result.NotRead, notListed("", issueType, "issues of some teams"))
			}
			for i := range issues {
				left = append(left, leftOut{config.AssetMRN(issueType, provider, t.Key, issues[i].Identifier), issueType, provider})
			}
		}
	}
	letGo(ctx, b.result, left)

	log.Info().
		Int("assets", len(b.result.Assets)).
		Int("lineage", len(b.result.Lineage)).
		Int("documentation", len(b.result.Documentation)).
		Msg("Linear discovery completed")
	return b.result, nil
}

// builder turns what was read into assets, edges and documentation.
type builder struct {
	config *Config
	result *pluginsdk.DiscoveryResult
	urlKey string
	// teamMRN and projectMRN resolve Linear ids to catalogued assets.
	teamMRN    map[string]string
	projectMRN map[string]string
	seen       map[string]bool
}

func (b *builder) addTeam(t team) {
	mrn := b.config.AssetMRN(teamType, provider, t.Key)
	b.teamMRN[t.ID] = mrn
	metadata := map[string]any{
		"team_id":        t.ID,
		"key":            t.Key,
		"cycles_enabled": t.CyclesEnabled,
		"created_at":     t.CreatedAt,
	}
	link := ""
	if b.urlKey != "" {
		link = "https://linear.app/" + b.urlKey + "/team/" + t.Key
		metadata["url"] = link
	}
	b.add(teamType, oneLine(t.Name), mrn, oneLine(t.Description), link, metadata, nil)
}

func (b *builder) addProject(p *project) {
	var teamMRNs []string
	var keys []string
	for _, t := range p.Teams.Nodes {
		if mrn, ok := b.teamMRN[t.ID]; ok {
			teamMRNs = append(teamMRNs, mrn)
			keys = append(keys, t.Key)
		}
	}
	// A project belongs to the catalogue when one of its teams does.
	if len(teamMRNs) == 0 {
		return
	}
	mrn := b.config.AssetMRN(projectType, provider, p.SlugID)
	b.projectMRN[p.ID] = mrn
	metadata := map[string]any{
		"project_id":  p.ID,
		"teams":       keys,
		"url":         p.URL,
		"status":      p.Status.Name,
		"status_type": p.Status.Type,
		"progress":    p.Progress,
		"created_at":  p.CreatedAt,
		"updated_at":  p.UpdatedAt,
	}
	if p.StartDate != "" {
		metadata["start_date"] = p.StartDate
	}
	if p.TargetDate != "" {
		metadata["target_date"] = p.TargetDate
	}
	if lead := userName(p.Lead); lead != "" {
		metadata["lead"] = lead
		metadata["owner"] = lead
		metadata["owners"] = []string{lead}
	}
	if b.add(projectType, oneLine(p.Name), mrn, oneLine(p.Description), p.URL, metadata, nil) {
		for _, t := range teamMRNs {
			b.contains(t, mrn)
		}
		b.document(mrn, p.Content)
	}
}

func (b *builder) addIssue(t team, is *issue) {
	mrn := b.config.AssetMRN(issueType, provider, t.Key, is.Identifier)
	metadata := map[string]any{
		"identifier": is.Identifier,
		"team":       t.Key,
		"title":      oneLine(is.Title),
		"url":        is.URL,
		"state":      is.State.Name,
		"state_type": is.State.Type,
		"priority":   is.PriorityLabel,
		"created_at": is.CreatedAt,
		"updated_at": is.UpdatedAt,
	}
	if is.Estimate != nil {
		metadata["estimate"] = *is.Estimate
	}
	if is.DueDate != "" {
		metadata["due_date"] = is.DueDate
	}
	if a := userName(is.Assignee); a != "" {
		metadata["assignee"] = a
		metadata["owner"] = a
		metadata["owners"] = []string{a}
	}
	if c := userName(is.Creator); c != "" {
		metadata["creator"] = c
	}
	if is.Cycle != nil {
		metadata["cycle"] = is.Cycle.Number
	}
	var labels []string
	for _, l := range is.Labels.Nodes {
		if n := oneLine(l.Name); n != "" && !slices.Contains(labels, n) {
			labels = append(labels, n)
		}
	}
	if len(labels) > 0 {
		metadata["labels"] = labels
	}
	// An issue in a catalogued project hangs under it; otherwise under
	// its team.
	parent := b.teamMRN[t.ID]
	if is.Project != nil {
		if pm, ok := b.projectMRN[is.Project.ID]; ok {
			parent = pm
			metadata["project"] = is.Project.Name
		}
	}
	if b.add(issueType, is.Identifier, mrn, oneLine(is.Title), is.URL, metadata, labels) {
		b.contains(parent, mrn)
		b.document(mrn, is.Description)
	}
}

func (b *builder) addCycle(t team, cy *cycle) {
	number := fmt.Sprintf("%g", cy.Number)
	mrn := b.config.AssetMRN(cycleType, provider, t.Key, number)
	metadata := map[string]any{
		"team":      t.Key,
		"number":    cy.Number,
		"starts_at": cy.StartsAt,
		"ends_at":   cy.EndsAt,
		"active":    cy.IsActive,
		"progress":  cy.Progress,
	}
	name := t.Key + " cycle " + number
	if n := oneLine(cy.Name); n != "" {
		name = t.Key + " " + n
		metadata["name"] = n
	}
	link := ""
	if b.urlKey != "" {
		link = "https://linear.app/" + b.urlKey + "/team/" + t.Key + "/cycle/" + number
		metadata["url"] = link
	}
	if b.add(cycleType, name, mrn, oneLine(cy.Description), link, metadata, nil) {
		b.contains(b.teamMRN[t.ID], mrn)
	}
}

func (b *builder) add(assetType, name, mrn, description, link string, metadata map[string]any, labels []string) bool {
	if b.seen[mrn] {
		return false
	}
	b.seen[mrn] = true
	tags := pluginsdk.InterpolateTags(b.config.Tags, metadata)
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
	if description != "" {
		asset.Description = &description
	}
	if link != "" {
		asset.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "Linear", Icon: "linear", URL: link}}
	}
	b.result.Assets = append(b.result.Assets, asset)
	return true
}

func (b *builder) contains(parent, child string) {
	if parent != "" {
		b.result.Lineage = append(b.result.Lineage, pluginsdk.LineageEdge{Source: parent, Target: child, Type: "CONTAINS"})
	}
}

func (b *builder) document(mrn, text string) {
	if !b.config.IncludeDescriptions || strings.TrimSpace(text) == "" {
		return
	}
	b.result.Documentation = append(b.result.Documentation, pluginsdk.Documentation{
		MRN: mrn, Content: capText(text, maxDocBytes), Source: provider,
	})
	b.result.Statistics = append(b.result.Statistics, pluginsdk.Statistic{AssetMRN: mrn, MetricName: openStatistic, Value: 1})
}

func userName(u *user) string {
	if u == nil {
		return ""
	}
	if n := oneLine(u.Name); n != "" {
		return n
	}
	return oneLine(u.DisplayName)
}

// oneLine keeps a title on one line, without control characters.
func oneLine(s string) string {
	return strings.Join(strings.Fields(stripControl(s)), " ")
}
