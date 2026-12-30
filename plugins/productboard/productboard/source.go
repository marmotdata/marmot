// Package productboard catalogues a Productboard workspace through its REST API v2: products, the components nested under them and the features and subfeatures under those, with each feature's description converted to Markdown as documentation, plus objectives with their key results and release groups with their releases. Lineage runs down the hierarchy as CONTAINS edges, and from a feature to the releases and objectives it is linked to, and to the Jira issues it is connected to, as REFERENCES. Discovery never reads notes, companies, users or members. Its tools create features under allowed products and components, delete the features they created and change a feature's status, and its trigger reports feature status changes in watched products.
package productboard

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
	provider          = "Productboard"
	productType       = "Product"
	componentType     = "Component"
	featureType       = "Feature"
	objectiveType     = "Objective"
	keyResultType     = "Key Result"
	releaseType       = "Release"
	releaseGroupType  = "Release Group"
	containsEdge      = "CONTAINS"
	referencesEdge    = "REFERENCES"
	maxConfigListSize = 500
)

var (
	// uuidPattern is the shape of every Productboard entity ID.
	uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	// hostPattern is the shape of an Atlassian site's host name, such as acme.atlassian.net.
	hostPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]*[a-z0-9])?(\.[a-z0-9]([a-z0-9-]*[a-z0-9])?)+$`)
)

// Config for the Productboard plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	// Token is asked for only without a connection: connected, Marmot sets it from the Productboard connection before every run.
	Token string `json:"token,omitempty" label:"Access token" description:"A Productboard public API access token, which a workspace admin creates under Settings, then Integrations. It reads everything in the workspace." sensitive:"true" show_when:"connection:unset"`
	// Connection is what "Connect to Productboard" stores, through Productboard's OAuth2 authorization at https://app.productboard.com/oauth2/authorize with the entities:read scope, plus entities:write and entities:delete for tools. It is not a credential: Marmot trades it for an access token and sets Token.
	Connection string `json:"connection,omitempty" label:"Productboard connection" description:"Set by Marmot when the pipeline is connected to Productboard." hidden:"true" sensitive:"true"`

	Products []string `json:"products,omitempty" label:"Products" description:"Only catalog these products and the components and features under them, by ID. Leave empty for every product in the workspace. Everyone who can view assets in Marmot sees what is catalogued, so if only some may see a product, name the others. Objectives are catalogued either way, unless you turn them off."`

	IncludeArchived     bool `json:"include_archived" group:"What to include" label:"Archived entities" description:"Catalog archived products, components, features, objectives and releases as well." default:"false"`
	IncludeDescriptions bool `json:"include_descriptions" group:"What to include" label:"Descriptions as documentation" description:"Convert each entity's description to Markdown and attach it as documentation, up to 128 KiB each. Email addresses in the text are removed." default:"true"`
	IncludeObjectives   bool `json:"include_objectives" group:"What to include" label:"Objectives and key results" description:"Catalog objectives and their key results, linked to the features that work towards them." default:"true"`
	IncludeReleases     bool `json:"include_releases" group:"What to include" label:"Releases" description:"Catalog release groups and their releases, linked to the features assigned to them." default:"true"`

	IncludeLimited bool `json:"include_limited" group:"What to include" label:"Texts of unknown access" description:"Open the texts to search and assistants although Productboard does not say who may see them. Turn it on when everyone may see all that is catalogued." default:"false"`

	JiraSite string `json:"jira_site,omitempty" group:"Jira links" label:"Jira site" description:"Host name of the Atlassian site your Productboard Jira integration connects to, such as acme.atlassian.net. When set, each feature points at the Jira issues connected to it, as the Atlassian plugin names them."`
	JiraZone string `json:"jira_zone,omitempty" group:"Jira links" label:"Jira zone" description:"Zone of the Atlassian pipeline that catalogs that site, so the links land on its issues. Leave empty when it has no zone."`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on the changes tools may make. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// Example configuration for the plugin
var _ = `
token: "${PRODUCTBOARD_TOKEN}"
products:
  - "0f8e2a52-6c1b-4a51-9e4f-3d2b1c0a9f87"
tags:
  - "productboard"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "productboard",
		MarmotVersion: ">=0.17.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Productboard",
		Description:   "Discover Productboard products, components, features, objectives and releases, with feature descriptions as documentation and lineage to releases, objectives and Jira issues",
		Icon:          "productboard",
		Category:      "knowledge",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Documentation", "Unread Parts"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(ProductFields{}, productType, "Productboard product metadata fields"),
			pluginsdk.AssetSchemaOf(ComponentFields{}, componentType, "Productboard component metadata fields"),
			pluginsdk.AssetSchemaOf(FeatureFields{}, featureType, "Productboard feature and subfeature metadata fields. A feature's description is its documentation"),
			pluginsdk.AssetSchemaOf(ObjectiveFields{}, objectiveType, "Productboard objective metadata fields"),
			pluginsdk.AssetSchemaOf(KeyResultFields{}, keyResultType, "Productboard key result metadata fields"),
			pluginsdk.AssetSchemaOf(ReleaseFields{}, releaseType, "Productboard release metadata fields"),
			pluginsdk.AssetSchemaOf(ReleaseGroupFields{}, releaseGroupType, "Productboard release group metadata fields"),
		},
	}
}

// Source implements the Productboard plugin.
type Source struct {
	// baseURL replaces Productboard's API address. Only tests set it, to point at a fake.
	baseURL string
	// now is the clock; nil is the real one. Tests set it.
	now func() time.Time
	// sleep replaces the wait between retries. Only tests set it.
	sleep func(context.Context, time.Duration) error
}

var (
	_ pluginsdk.Source  = (*Source)(nil)
	_ pluginsdk.Toolset = (*Source)(nil)
	_ pluginsdk.Watcher = (*Source)(nil)
)

func (s *Source) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// loadConfig decodes, defaults and checks a raw config without calling Productboard. Discovery, tools and triggers share it, since the host starts a fresh process for each call.
func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	// These default to true, which a bool's zero value cannot say, so an absent key is what turns them on.
	for key, field := range map[string]*bool{
		"include_descriptions": &config.IncludeDescriptions,
		"include_objectives":   &config.IncludeObjectives,
		"include_releases":     &config.IncludeReleases,
	} {
		if _, ok := rawConfig[key]; !ok {
			*field = true
		}
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if config.Products, err = checkIDs("products", config.Products); err != nil {
		return nil, err
	}
	config.JiraSite = strings.ToLower(strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(config.JiraSite), "https://"), "/"))
	if config.JiraSite != "" && !hostPattern.MatchString(config.JiraSite) {
		return nil, fmt.Errorf("jira_site: %q is not a host name such as acme.atlassian.net", config.JiraSite)
	}
	if config.JiraZone != "" && config.JiraSite == "" {
		return nil, errors.New("jira_zone needs jira_site")
	}
	if err := config.Tools.Validate(); err != nil {
		return nil, err
	}
	return config, nil
}

// checkIDs refuses a list that is too long or holds anything but entity IDs, and returns the IDs in lower case, as Productboard sends them.
func checkIDs(name string, ids []string) ([]string, error) {
	if len(ids) > maxConfigListSize {
		return nil, fmt.Errorf("%s takes at most %d IDs", name, maxConfigListSize)
	}
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		if !uuidPattern.MatchString(id) {
			return nil, fmt.Errorf("%s: %q is not a Productboard ID", name, id)
		}
		out = append(out, strings.ToLower(id))
	}
	return out, nil
}

var errConnectionNotExchanged = errors.New("this pipeline is connected to Productboard, which this Marmot cannot use; set an access token instead")

// credential returns the token to call Productboard with. A connected pipeline carries both its connection and the access token Marmot set from it; a connection left with no token means this Marmot could not exchange it.
func (c *Config) credential() (string, error) {
	switch {
	case c.Token != "":
		return c.Token, nil
	case c.Connection != "":
		return "", errConnectionNotExchanged
	}
	return "", errors.New("no Productboard token: set an access token, or connect the pipeline to Productboard")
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
	return c, nil
}

// Validate validates the plugin configuration without calling Productboard.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}
