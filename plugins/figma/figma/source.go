// Package figma catalogues the design system kept in Figma: the configured teams, their projects and files, and the published components, component sets, styles and, on Enterprise plans, variable collections of each file, with CONTAINS edges down that hierarchy. Dev Mode links from a component to a GitHub or GitLab repository become REFERENCES edges to the repository the matching Marmot plugin catalogues. Its tools read a component and add or remove its dev resources in allowed files, and its trigger reports when a watched library is published again.
package figma

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	provider          = "Figma"
	teamType          = "Team"
	projectType       = "Project"
	fileType          = "File"
	componentType     = "Component"
	componentSetType  = "Component Set"
	styleType         = "Style"
	collectionType    = "Variable Collection"
	referencesEdge    = "REFERENCES"
	containsEdge      = "CONTAINS"
	maxConfigListSize = 500
)

var (
	// idPattern is the shape of a Figma team or project ID: a string of digits.
	idPattern = regexp.MustCompile(`^[0-9]{1,32}$`)
	// fileKeyPattern is the shape of a Figma file key, the part of a file URL after /design/ or /file/.
	fileKeyPattern = regexp.MustCompile(`^[A-Za-z0-9]{1,64}$`)
)

// Config for the Figma plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	// Token is asked for only without a connection: connected, Marmot sets it from the Figma connection before every run.
	Token string `json:"token,omitempty" label:"Personal access token" description:"A personal access token from your Figma account settings, with read access to file metadata, library content, projects and dev resources." sensitive:"true" show_when:"connection:unset"`
	// Connection is what "Connect to Figma" stores, through Figma's OAuth authorization at https://www.figma.com/oauth. It is not a credential: Marmot trades it for an OAuth access token and sets Token.
	Connection string `json:"connection,omitempty" label:"Figma connection" description:"Set by Marmot when the pipeline is connected to Figma." hidden:"true" sensitive:"true"`

	Teams    []string `json:"teams" label:"Teams" description:"IDs of the Figma teams to catalog, the number after /team/ in a team's URL. Figma cannot list the teams a token belongs to. Everyone who can view assets in Marmot sees what the plugin catalogs of them." validate:"required,min=1"`
	Projects []string `json:"projects,omitempty" label:"Projects" description:"Only catalog these projects, by ID, invite-only ones too. Leave empty for every project of the teams that is not invite-only."`

	IncludeComponents   bool `json:"include_components" group:"What to include" label:"Components" description:"Catalog the published components and component sets of each file." default:"true"`
	IncludeStyles       bool `json:"include_styles" group:"What to include" label:"Styles" description:"Catalog the published fill, text, effect and grid styles of each file." default:"true"`
	IncludeDevResources bool `json:"include_dev_resources" group:"What to include" label:"Dev resources" description:"Read the Dev Mode links on published components and link components to the repositories they point at." default:"true" show_when:"include_components:true"`
	IncludeLimited      bool `json:"include_limited" group:"What to include" label:"Content only some may see" description:"Also catalog invite-only projects, and open the descriptions in files Figma does not tell this token about. Everyone who can view assets in Marmot then sees them." default:"false"`
	IncludeVariables    bool `json:"include_variables" group:"What to include" label:"Variable collections" description:"Catalog published variable collections with their variables as columns. Figma offers this to full members of Enterprise organizations only." default:"false"`

	RepositoryHosts map[string]string `json:"repository_hosts,omitempty" group:"Advanced" label:"Self-hosted repository hosts" description:"Hosts of self-hosted GitHub Enterprise or GitLab instances, as host to github or gitlab, so dev resources on them link to repositories. github.com and gitlab.com are known."`
	RepositoryZones map[string]string `json:"repository_zones,omitempty" group:"Advanced" label:"Repository zones" description:"Marmot zone of the GitHub or GitLab plugin that catalogs each repository host, as host to zone. Without an entry, repositories are linked with no zone."`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on what tools may read and change. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// Example configuration for the plugin
var _ = `
token: "${FIGMA_TOKEN}"
teams:
  - "1234567890123456789"
tags:
  - "figma"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "figma",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Figma",
		Description:   "Discover teams, projects, files and the published components, styles and variables of a Figma design system, with links from components to their code",
		Icon:          "figma",
		Category:      "knowledge",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Documentation"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(TeamFields{}, teamType, "Figma team metadata fields"),
			pluginsdk.AssetSchemaOf(ProjectFields{}, projectType, "Figma project metadata fields"),
			pluginsdk.AssetSchemaOf(FileFields{}, fileType, "Figma file metadata fields"),
			pluginsdk.AssetSchemaOf(ComponentFields{}, componentType, "Figma published component metadata fields"),
			pluginsdk.AssetSchemaOf(ComponentFields{}, componentSetType, "Figma published component set metadata fields"),
			pluginsdk.AssetSchemaOf(StyleFields{}, styleType, "Figma published style metadata fields"),
			pluginsdk.AssetSchemaOf(CollectionFields{}, collectionType, "Figma published variable collection metadata fields. Its variables become the collection's schema"),
		},
	}
}

// Source implements the Figma plugin.
type Source struct {
	// baseURL replaces Figma's API address. Only tests set it, to point at a fake.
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

// loadConfig decodes, defaults and checks a raw config without calling Figma. Discovery, tools and triggers share it, since the host starts a fresh process for each call.
func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	// These default to true, which a bool's zero value cannot say, so an absent key is what turns them on.
	for key, field := range map[string]*bool{
		"include_components":    &config.IncludeComponents,
		"include_styles":        &config.IncludeStyles,
		"include_dev_resources": &config.IncludeDevResources,
	} {
		if _, ok := rawConfig[key]; !ok {
			*field = true
		}
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if len(config.Teams) > maxConfigListSize || len(config.Projects) > maxConfigListSize {
		return nil, fmt.Errorf("teams and projects take at most %d IDs each", maxConfigListSize)
	}
	for _, id := range config.Teams {
		if !idPattern.MatchString(id) {
			return nil, fmt.Errorf("teams: %q is not a Figma team ID", id)
		}
	}
	for _, id := range config.Projects {
		if !idPattern.MatchString(id) {
			return nil, fmt.Errorf("projects: %q is not a Figma project ID", id)
		}
	}
	hosts := make(map[string]string, len(config.RepositoryHosts))
	for host, kind := range config.RepositoryHosts {
		k := strings.ToLower(strings.TrimSpace(kind))
		if k != "github" && k != "gitlab" {
			return nil, fmt.Errorf("repository_hosts: %q must map to github or gitlab, not %q", host, kind)
		}
		h := strings.ToLower(strings.TrimSpace(host))
		if h == "" || strings.ContainsAny(h, "/ ") {
			return nil, fmt.Errorf("repository_hosts: %q is not a host", host)
		}
		hosts[h] = k
	}
	config.RepositoryHosts = hosts
	zones := make(map[string]string, len(config.RepositoryZones))
	for host, zone := range config.RepositoryZones {
		zones[strings.ToLower(strings.TrimSpace(host))] = strings.TrimSpace(zone)
	}
	config.RepositoryZones = zones
	if err := config.Tools.Validate(); err != nil {
		return nil, err
	}
	return config, nil
}

var errConnectionNotExchanged = errors.New("this pipeline is connected to Figma, which this Marmot cannot use; set a personal access token instead")

// credential returns the token to call Figma with and whether it is an OAuth access token. A connected pipeline carries both its connection and the access token Marmot set from it; a connection left with no token means this Marmot could not exchange it.
func (c *Config) credential() (string, bool, error) {
	switch {
	case c.Token != "":
		return c.Token, c.Connection != "", nil
	case c.Connection != "":
		return "", false, errConnectionNotExchanged
	}
	return "", false, errors.New("no Figma token: set a personal access token, or connect the pipeline to Figma")
}

// newAPIClient returns a client signed in with the config's credential.
func (s *Source) newAPIClient(ctx context.Context, config *Config, userAgent string) (*client, error) {
	token, oauth, err := config.credential()
	if err != nil {
		return nil, err
	}
	return newClient(ctx, s.baseURL, token, oauth, userAgent), nil
}

// Validate validates the plugin configuration without calling Figma.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}
