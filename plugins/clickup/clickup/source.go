// Package clickup catalogues the structure of ClickUp through its REST API v2: workspaces, spaces, folders and lists, with the status set of each, every list's custom fields as its schema, CONTAINS edges down the hierarchy and REFERENCES edges for relationship fields that link one list to another. Discovery never reads a task, a comment or an attachment. An opt-in preview reads ten tasks of a list, its tools create, delete, comment on and change the status of tasks in allowed lists, and its triggers report tasks created and statuses changed on watched lists.
package clickup

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	provider          = "ClickUp"
	workspaceType     = "Workspace"
	spaceType         = "Space"
	folderType        = "Folder"
	listType          = "List"
	containsEdge      = "CONTAINS"
	referencesEdge    = "REFERENCES"
	maxConfigListSize = 500
)

var (
	// idPattern is the shape of a ClickUp workspace, space, folder or list ID: a string of digits.
	idPattern = regexp.MustCompile(`^[0-9]{1,20}$`)
	// taskIDPattern is the shape of a ClickUp task ID, such as 86b2x4k1m.
	taskIDPattern = regexp.MustCompile(`^[0-9a-z]{1,32}$`)
)

// Config for the ClickUp plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	// Token is asked for only without a connection: connected, Marmot sets it from the ClickUp connection before every run.
	Token string `json:"token,omitempty" label:"API token" description:"A personal API token, starting pk_, from the Apps page of your ClickUp settings. It reads what its user can see." sensitive:"true" show_when:"connection:unset"`
	// Connection is what "Connect to ClickUp" stores, through ClickUp's OAuth authorization at https://app.clickup.com/api, which has no scopes: the user picks the workspaces the app may reach. It is not a credential: Marmot trades it for an access token and sets Token.
	Connection string `json:"connection,omitempty" label:"ClickUp connection" description:"Set by Marmot when the pipeline is connected to ClickUp." hidden:"true" sensitive:"true"`

	Workspaces []string `json:"workspaces,omitempty" label:"Workspaces" description:"Only catalog these workspaces, by ID, the first number in a ClickUp URL. Leave empty for every workspace the token can reach."`
	Spaces     []string `json:"spaces,omitempty" label:"Spaces" description:"Only catalog these spaces, by ID, private ones too. Leave empty for every space in the catalogued workspaces that is not private."`

	IncludeArchived     bool `json:"include_archived" group:"What to include" label:"Archived spaces, folders and lists" description:"Catalog archived spaces, folders and lists as well." default:"false"`
	IncludeCustomFields bool `json:"include_custom_fields" group:"What to include" label:"Custom fields" description:"Read the custom fields of each list as its schema, with their types and options." default:"true"`
	IncludeLimited      bool `json:"include_limited" group:"What to include" label:"Content only some may see" description:"Also catalog private spaces, folders and lists. Everyone who can view assets in Marmot then sees them, and the tools reach them." default:"false"`
	IncludeMembers      bool `json:"include_members" group:"What to include" label:"Members" description:"Keep the display names of workspace and space members as metadata. Email addresses are never kept." default:"false"`

	EnablePreview bool `json:"enable_preview" group:"Data preview" label:"Task preview" description:"Let people preview ten tasks of a list, with their status and custom field text. Discovery never reads tasks either way." default:"false"`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on the changes tools may make. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// Example configuration for the plugin
var _ = `
token: "${CLICKUP_TOKEN}"
workspaces:
  - "9001"
tags:
  - "clickup"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "clickup",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "ClickUp",
		Description:   "Discover ClickUp workspaces, spaces, folders and lists with their statuses and custom fields, with lineage from relationship fields",
		Icon:          "clickup",
		Category:      "knowledge",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Documentation", "Unread Parts"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(WorkspaceFields{}, workspaceType, "ClickUp workspace metadata fields"),
			pluginsdk.AssetSchemaOf(SpaceFields{}, spaceType, "ClickUp space metadata fields"),
			pluginsdk.AssetSchemaOf(FolderFields{}, folderType, "ClickUp folder metadata fields"),
			pluginsdk.AssetSchemaOf(ListFields{}, listType, "ClickUp list metadata fields. Its custom fields become the list's schema, with their type, options and the list a relationship field links to"),
		},
	}
}

// Source implements the ClickUp plugin.
type Source struct {
	// baseURL replaces ClickUp's API address. Only tests set it, to point at a fake.
	baseURL string
	// now is the clock; nil is the real one. Tests set it.
	now func() time.Time
	// sleep replaces the wait between retries. Only tests set it.
	sleep func(context.Context, time.Duration) error
}

var (
	_ pluginsdk.Source      = (*Source)(nil)
	_ pluginsdk.DataFetcher = (*Source)(nil)
	_ pluginsdk.Toolset     = (*Source)(nil)
	_ pluginsdk.Watcher     = (*Source)(nil)
)

func (s *Source) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// loadConfig decodes, defaults and checks a raw config without calling ClickUp. Discovery, preview, tools and triggers share it, since the host starts a fresh process for each call.
func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	// This defaults to true, which a bool's zero value cannot say, so an absent key is what turns it on.
	if _, ok := rawConfig["include_custom_fields"]; !ok {
		config.IncludeCustomFields = true
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	for name, ids := range map[string][]string{"workspaces": config.Workspaces, "spaces": config.Spaces} {
		if len(ids) > maxConfigListSize {
			return nil, fmt.Errorf("%s takes at most %d IDs", name, maxConfigListSize)
		}
		for _, id := range ids {
			if !idPattern.MatchString(id) {
				return nil, fmt.Errorf("%s: %q is not a ClickUp ID", name, id)
			}
		}
	}
	if err := config.Tools.Validate(); err != nil {
		return nil, err
	}
	return config, nil
}

var errConnectionNotExchanged = errors.New("this pipeline is connected to ClickUp, which this Marmot cannot use; set an API token instead")

// credential returns the token to call ClickUp with. A connected pipeline carries both its connection and the access token Marmot set from it; a connection left with no token means this Marmot could not exchange it.
func (c *Config) credential() (string, error) {
	switch {
	case c.Token != "":
		return c.Token, nil
	case c.Connection != "":
		return "", errConnectionNotExchanged
	}
	return "", errors.New("no ClickUp token: set an API token, or connect the pipeline to ClickUp")
}

// newAPIClient returns a client signed in with the config's credential.
func (s *Source) newAPIClient(ctx context.Context, config *Config, userAgent string) (*client, error) {
	token, err := config.credential()
	if err != nil {
		return nil, err
	}
	c := newClient(ctx, s.baseURL, token, userAgent)
	if s.sleep != nil {
		c.sleep = s.sleep
	}
	if s.now != nil {
		c.now = s.now
	}
	return c, nil
}

// Validate validates the plugin configuration without calling ClickUp.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}
