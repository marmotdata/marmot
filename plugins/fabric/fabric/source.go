// Package fabric catalogues the data engineering items of a Microsoft Fabric tenant through the Fabric REST API (workspaces, lakehouses with their tables and shortcuts, warehouses, SQL analytics endpoints, notebooks, data pipelines, Spark job definitions, eventhouses, KQL databases, eventstreams, mirrored databases and environments, with lineage between them and from the storage and databases they read) and offers typed tools to read, run and cancel item jobs.
package fabric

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

// provider is the provider of every asset the plugin owns.
const provider = "Fabric"

// mrnProvider is the provider part of every MRN the plugin builds. Fabric items live in the same tenant, with the same IDs, as the Power BI items the powerbi plugin catalogues, and that plugin already names workspaces and Fabric items under power-bi. Sharing the namespace makes a workspace or lakehouse both plugins see one asset with two sources, not two assets.
const mrnProvider = "Power BI"

const (
	requestTimeout = 2 * time.Minute
	// definitionTimeout bounds how long the plugin waits for Fabric to prepare one item definition.
	definitionTimeout = 5 * time.Minute
	defaultPoll       = 2 * time.Second
)

var (
	uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	// tenantPattern also takes a verified domain such as contoso.onmicrosoft.com, which Entra ID accepts in place of the tenant id.
	tenantPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "fabric",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Microsoft Fabric",
		Description:   "Discover lakehouses, warehouses, notebooks, pipelines, eventhouses and mirrored databases from Microsoft Fabric, with lineage from the storage and databases they read",
		Icon:          "fabric",
		Category:      "data-warehouse",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
		SignIn:        signInMethods(),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(WorkspaceFields{}, workspaceType, "Fabric workspace metadata fields"),
			pluginsdk.AssetSchemaOf(ItemFields{}, lakehouseType, "Fabric lakehouse metadata fields"),
			pluginsdk.AssetSchemaOf(ItemFields{}, warehouseType, "Fabric warehouse metadata fields"),
			pluginsdk.AssetSchemaOf(ItemFields{}, mirroredDatabaseType, "Fabric mirrored database metadata fields"),
			pluginsdk.AssetSchemaOf(ItemFields{}, kqlDatabaseType, "Fabric KQL database metadata fields"),
			pluginsdk.AssetSchemaOf(TableFields{}, tableType, "Fabric lakehouse and mirrored database table metadata fields"),
		},
	}
}

// signInMethods are the ways to sign in the host offers: Marmot's identity presented to the app registration as a federated credential, or a client secret of it.
func signInMethods() []pluginsdk.SignInMethod {
	fields := []string{"tenant_id", "client_id", "client_secret"}
	return []pluginsdk.SignInMethod{
		pluginsdk.AzureIdentitySignInAt(""),
		{ID: signInSecret, Label: "Client secret", Description: "Paste the app registration's tenant ID, client ID and a client secret.", Fields: fields, Required: fields},
	}
}

// Config for the Fabric plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`
	pluginsdk.Federation `json:",inline"`

	// The app registration fields are asked for only without a connection: connected, Marmot signs in for the pipeline and sets AccessToken before every call.
	TenantID     string `json:"tenant_id,omitempty" label:"Tenant ID" description:"The Entra tenant ID, or a verified domain of the tenant such as contoso.onmicrosoft.com." show_when:"connection:unset"`
	ClientID     string `json:"client_id,omitempty" label:"Client ID" description:"The application (client) ID of the app registration Marmot signs in as. Give it the Viewer role on each workspace to catalog, or Contributor to read item definitions and run tools." show_when:"connection:unset"`
	ClientSecret string `json:"client_secret,omitempty" label:"Client secret" description:"A client secret of the app registration. Leave it empty to sign in with Marmot's identity through a federated credential instead." sensitive:"true" show_when:"connection:unset"`
	AccessToken  string `json:"access_token,omitempty" group:"Authentication" label:"Access token" description:"An Entra access token for the Fabric API, used in place of the app registration. Marmot sets it before each run when the pipeline is connected to Fabric." sensitive:"true" show_when:"connection:unset"`
	// Connection is what "Connect to Fabric" stores. It is not a credential: Marmot trades it for an access token and sets AccessToken. The plugin never sends it anywhere, and refuses to run with a Connection but no AccessToken.
	Connection string `json:"connection,omitempty" label:"Fabric connection" description:"Set by Marmot when the pipeline is connected to Fabric." hidden:"true" sensitive:"true"`

	Workspaces       []string `json:"workspaces,omitempty" group:"Discovery" description:"IDs of the workspaces to catalog. Leave empty to catalog every workspace the app registration can see."`
	IncludeTables    bool     `json:"include_tables" group:"Discovery" label:"Tables" description:"Catalog the tables of each lakehouse and mirrored database." default:"true"`
	IncludeShortcuts bool     `json:"include_shortcuts" group:"Discovery" label:"Shortcuts" description:"Read each lakehouse's OneLake shortcuts for lineage from the storage they point at." default:"true"`
	ReadDefinitions  bool     `json:"read_definitions" group:"Discovery" label:"Item definitions" description:"Read data pipeline and mirrored database definitions for lineage to the items a pipeline runs and the database a mirror copies. Fabric serves definitions only to the Contributor role or above." default:"false"`

	// Tools bounds what tools may change. A runner sets it in its own config, and tools never run from a pipeline, so the pipeline form does not show it.
	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on the changes tools may make. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner." hidden:"true"`
}

// ToolsConfig bounds what the plugin's tools may change, on top of what the app registration may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Workspaces []string `json:"workspaces,omitempty" description:"IDs of the workspaces whose items tools may run, cancel or refresh. Empty allows none; reads need no entry here"`
}

// Example configuration for the plugin
var _ = `
tenant_id: "00000000-0000-0000-0000-000000000000"
client_id: "11111111-1111-1111-1111-111111111111"
client_secret: "${FABRIC_CLIENT_SECRET}"
tags:
  - "fabric"
`

// Source implements the Fabric plugin.
type Source struct {
	// loginBase, apiBase and pollInterval stand in for Microsoft's endpoints and the operation poll interval in tests.
	loginBase    string
	apiBase      string
	pollInterval time.Duration
	// watchInterval replaces a trigger's poll interval in tests.
	watchInterval time.Duration
}

// parseConfig decodes a raw config, applies the defaults its tags document and checks it.
func parseConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	if _, ok := rawConfig["include_tables"]; !ok {
		config.IncludeTables = true
	}
	if _, ok := rawConfig["include_shortcuts"]; !ok {
		config.IncludeShortcuts = true
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if err := config.check(); err != nil {
		return nil, err
	}
	return config, nil
}

func fieldError(field, message string) error {
	return pluginsdk.ValidationErrors{Errors: []pluginsdk.ValidationError{{Field: field, Message: message}}}
}

// Ways the plugin signs in, in the order signIn picks them.
const (
	signInToken      = "token"
	signInConnection = "connection"
	signInSecret     = "secret"
	signInFederated  = "marmot"
)

var errConnectionNotExchanged = errors.New("this pipeline is connected to Fabric, which this Marmot cannot use; set tenant_id, client_id and client_secret instead")

// signIn says how the config signs in: with an access token Marmot or a person set, through a connection Marmot has not exchanged, with a client secret, or else with Marmot's identity through the app registration's federated credential.
func (c *Config) signIn() string {
	switch {
	case c.AccessToken != "":
		return signInToken
	case c.Connection != "":
		return signInConnection
	case c.ClientSecret != "":
		return signInSecret
	}
	return signInFederated
}

func (c *Config) azureCredentials() *pluginsdk.AzureCredentials {
	return &pluginsdk.AzureCredentials{TenantID: c.TenantID, ClientID: c.ClientID}
}

func (c *Config) check() error {
	if mode := c.signIn(); mode == signInSecret || mode == signInFederated {
		if c.TenantID == "" || c.ClientID == "" {
			return fieldError("client_id", "set tenant_id and client_id, with client_secret or a federated credential that trusts Marmot, or connect the pipeline to Fabric")
		}
		if !tenantPattern.MatchString(c.TenantID) {
			return fieldError("tenant_id", "tenant_id must be the tenant's ID or one of its domains")
		}
		if !uuidPattern.MatchString(c.ClientID) {
			return fieldError("client_id", "client_id must be the application (client) ID, a UUID")
		}
	}
	for _, id := range c.Workspaces {
		if !uuidPattern.MatchString(id) {
			return fieldError("workspaces", fmt.Sprintf("%q is not a workspace ID", id))
		}
	}
	for _, id := range c.Tools.Workspaces {
		if !uuidPattern.MatchString(id) {
			return fieldError("tools.workspaces", fmt.Sprintf("%q is not a workspace ID", id))
		}
	}
	return nil
}

// Validate checks a raw config and returns it.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	if config.signIn() == signInFederated {
		// Federate checks the ids and records the audience Marmot mints identity tokens for.
		if err := config.azureCredentials().Federate(rawConfig); err != nil {
			return nil, err
		}
	} else {
		pluginsdk.SetAudience(rawConfig, "")
	}
	return rawConfig, nil
}

// Discover reads the configured workspaces, or every one the app registration can see, and catalogues their data engineering items. Any failed request fails the run, so a partial read never withdraws what the catalog holds.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c, err := newClient(ctx, config, s, "marmot-plugin-fabric")
	if err != nil {
		return nil, err
	}
	poll := s.pollInterval
	if poll == 0 {
		poll = defaultPoll
	}
	r := &reader{client: c, config: config, poll: poll}
	ws, err := r.workspaces(ctx)
	if err != nil {
		return nil, err
	}
	snap := &snapshot{}
	for _, w := range ws {
		wsnap, err := r.workspace(ctx, w)
		if err != nil {
			return nil, err
		}
		snap.Workspaces = append(snap.Workspaces, *wsnap)
	}
	result, err := build(config, snap)
	if err != nil {
		return nil, err
	}
	log.Info().Int("workspaces", len(snap.Workspaces)).Int("assets", len(result.Assets)).Int("lineage", len(result.Lineage)).Msg("Fabric discovery completed")
	return result, nil
}

func lower(s string) string { return strings.ToLower(s) }

// normaliseIDs lowercases, sorts and deduplicates IDs.
func normaliseIDs(ids []string) []string {
	out := make([]string, 0, len(ids))
	for _, id := range ids {
		out = append(out, lower(id))
	}
	slices.Sort(out)
	return slices.Compact(out)
}
