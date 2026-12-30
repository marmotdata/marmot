// Package asana catalogues the workspaces, teams, portfolios, projects, sections, goals, custom fields and, optionally, open tasks of Asana, with CONTAINS edges from what holds each object and goal support as lineage. Its tools read tasks and change them in the projects a runner allows, and its trigger reports tasks tagged or assigned, and projects whose status turns at risk or off track.
package asana

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	provider        = "Asana"
	workspaceType   = "Workspace"
	teamType        = "Team"
	portfolioType   = "Portfolio"
	projectType     = "Project"
	sectionType     = "Section"
	goalType        = "Goal"
	customFieldType = "Custom Field"
	taskType        = "Task"

	defaultMaxTasks = 1000
)

// gidPattern is the shape of an Asana object ID: a string of digits.
var gidPattern = regexp.MustCompile(`^[0-9]{1,32}$`)

// Config for the Asana plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	// Token is asked for only without a connection: connected, Marmot sets it from the Asana connection before every run.
	Token string `json:"token,omitempty" label:"Access token" description:"A personal access token or service account token from the Asana developer console." sensitive:"true" show_when:"connection:unset"`
	// Connection is what "Connect to Asana" stores, through Asana's OAuth authorization at https://app.asana.com/-/oauth_authorize. It is not a credential: Marmot trades it for an access token and sets Token.
	Connection string `json:"connection,omitempty" label:"Asana connection" description:"Set by Marmot when the pipeline is connected to Asana." hidden:"true" sensitive:"true"`

	Workspaces []string `json:"workspaces,omitempty" label:"Workspaces" description:"Only catalog these workspaces, by ID. Leave empty for every workspace the token can see."`
	Teams      []string `json:"teams,omitempty" label:"Teams" description:"Only catalog these teams, by name or ID, with their projects and goals. Leave empty for every team that is not secret. A secret team is cataloged only when it is named here."`

	IncludePortfolios     bool `json:"include_portfolios" group:"What to include" label:"Portfolios" description:"Catalog portfolios and the projects in each." default:"true"`
	IncludeSections       bool `json:"include_sections" group:"What to include" label:"Sections" description:"Catalog the sections of each project." default:"true"`
	IncludeGoals          bool `json:"include_goals" group:"What to include" label:"Goals" description:"Catalog goals, with sub-goals and the projects and portfolios that support them." default:"true"`
	IncludeCustomFields   bool `json:"include_custom_fields" group:"What to include" label:"Custom fields" description:"Catalog the custom fields of each workspace." default:"true"`
	IncludeArchived       bool `json:"include_archived_projects" group:"What to include" label:"Archived projects" description:"Catalog archived projects as well." default:"false"`
	IncludeTasks          bool `json:"include_tasks" group:"What to include" label:"Tasks" description:"Catalog the open tasks of each project." default:"true"`
	IncludeCompletedTasks bool `json:"include_completed_tasks" group:"What to include" label:"Completed tasks" description:"Catalog completed tasks as well." default:"false" show_when:"include_tasks:true"`
	IncludeDescriptions   bool `json:"include_descriptions" group:"What to include" label:"Descriptions as documentation" description:"Attach project, goal and task notes to them as documentation." default:"true"`

	MaxTasks int `json:"max_tasks_per_project,omitempty" group:"Advanced" label:"Most tasks per project" description:"Stop reading a project's tasks after this many, in the project's own order." default:"1000" validate:"omitempty,min=1,max=50000"`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on the changes tools may make. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// Example configuration for the plugin
var _ = `
token: "${ASANA_TOKEN}"
teams:
  - "Data Platform"
tags:
  - "asana"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "asana",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Asana",
		Description:   "Discover workspaces, teams, portfolios, projects, sections, goals, custom fields and tasks from Asana",
		Icon:          "asana",
		Category:      "knowledge",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Documentation", "Unread Parts"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(WorkspaceFields{}, workspaceType, "Asana workspace metadata fields"),
			pluginsdk.AssetSchemaOf(TeamFields{}, teamType, "Asana team metadata fields"),
			pluginsdk.AssetSchemaOf(PortfolioFields{}, portfolioType, "Asana portfolio metadata fields"),
			pluginsdk.AssetSchemaOf(ProjectFields{}, projectType, "Asana project metadata fields. Custom field settings become the project's schema"),
			pluginsdk.AssetSchemaOf(SectionFields{}, sectionType, "Asana section metadata fields"),
			pluginsdk.AssetSchemaOf(GoalFields{}, goalType, "Asana goal metadata fields"),
			pluginsdk.AssetSchemaOf(CustomFieldFields{}, customFieldType, "Asana custom field metadata fields"),
			pluginsdk.AssetSchemaOf(TaskFields{}, taskType, "Asana task metadata fields"),
		},
	}
}

// Source implements the Asana plugin.
type Source struct {
	// baseURL replaces Asana's API address. Only tests set it, to point at a fake.
	baseURL string
	// now is the clock; nil is the real one. Tests set it.
	now func() time.Time
}

var _ pluginsdk.Source = (*Source)(nil)

func (s *Source) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// loadConfig decodes, defaults and checks a raw config without calling Asana. Discovery, tools and triggers share it, since the host starts a fresh process for each call.
func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	// These default to true, which a bool's zero value cannot say, so an absent key is what turns them on.
	for key, field := range map[string]*bool{
		"include_portfolios":    &config.IncludePortfolios,
		"include_sections":      &config.IncludeSections,
		"include_goals":         &config.IncludeGoals,
		"include_custom_fields": &config.IncludeCustomFields,
		"include_tasks":         &config.IncludeTasks,
		"include_descriptions":  &config.IncludeDescriptions,
	} {
		if _, ok := rawConfig[key]; !ok {
			*field = true
		}
	}
	if config.MaxTasks == 0 {
		config.MaxTasks = defaultMaxTasks
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	for _, w := range config.Workspaces {
		if !gidPattern.MatchString(w) {
			return nil, fmt.Errorf("workspaces: %q is not an Asana workspace ID", w)
		}
	}
	for _, t := range config.Teams {
		if oneLine(t) == "" || len(t) > 255 {
			return nil, fmt.Errorf("teams: %q is not a team name or ID", t)
		}
	}
	if err := config.Tools.Validate(); err != nil {
		return nil, err
	}
	return config, nil
}

var errConnectionNotExchanged = errors.New("this pipeline is connected to Asana, which this Marmot cannot use; set an access token instead")

// credential returns the token to call Asana with. A connection left in the config with no token means this Marmot could not exchange it.
func (c *Config) credential() (string, error) {
	switch {
	case c.Token != "":
		return c.Token, nil
	case c.Connection != "":
		return "", errConnectionNotExchanged
	}
	return "", errors.New("no Asana access token: set token, or connect the pipeline to Asana")
}

// newAPIClient returns a client signed in with the config's credential.
func (s *Source) newAPIClient(ctx context.Context, config *Config, userAgent string) (*client, error) {
	token, err := config.credential()
	if err != nil {
		return nil, err
	}
	return newClient(ctx, s.baseURL, token, userAgent), nil
}

// Validate validates the plugin configuration without calling Asana.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}
