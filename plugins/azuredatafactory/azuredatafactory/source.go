// Package azuredatafactory catalogues Azure Data Factory through the Azure Resource Manager REST API (factories, pipelines, datasets, linked services, data flows and triggers, with lineage from the tables and containers Copy activities and data flows read and write) and offers typed tools to read pipeline runs, run and cancel pipelines and start and stop triggers.
package azuredatafactory

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// provider is the provider of every asset the plugin owns.
const provider = "Azure Data Factory"

const requestTimeout = 2 * time.Minute

var (
	uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	// tenantPattern also takes a verified domain such as contoso.onmicrosoft.com, which Entra ID accepts in place of the tenant id.
	tenantPattern = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)
	// resourceGroupPattern is what Azure accepts as a resource group name.
	resourceGroupPattern = regexp.MustCompile(`^` + resourceGroupChars + `$`)
	// factoryPattern is what Azure accepts as a data factory name.
	factoryPattern = regexp.MustCompile(`^` + factoryChars + `$`)
)

const (
	resourceGroupChars = `[-A-Za-z0-9._()]{1,90}`
	factoryChars       = `[A-Za-z0-9]+(?:-[A-Za-z0-9]+)*`
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "azuredatafactory",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Azure Data Factory",
		Description:   "Discover pipelines, datasets, linked services, data flows and triggers from Azure Data Factory, with lineage from the tables and containers they copy",
		Icon:          "azuredatafactory",
		Category:      "orchestration",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
		SignIn:        signInMethods(),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(FactoryFields{}, factoryType, "Azure Data Factory factory metadata fields"),
			pluginsdk.AssetSchemaOf(PipelineFields{}, pipelineType, "Azure Data Factory pipeline metadata fields"),
			pluginsdk.AssetSchemaOf(DatasetFields{}, datasetType, "Azure Data Factory dataset metadata fields"),
			pluginsdk.AssetSchemaOf(LinkedServiceFields{}, linkedServiceType, "Azure Data Factory linked service metadata fields"),
			pluginsdk.AssetSchemaOf(DataFlowFields{}, dataFlowType, "Azure Data Factory data flow metadata fields"),
			pluginsdk.AssetSchemaOf(TriggerFields{}, triggerType, "Azure Data Factory trigger metadata fields"),
		},
	}
}

// Ways the plugin signs in.
const (
	signInSecret    = "secret"
	signInFederated = "marmot"
)

// signInMethods are the ways to sign in the host offers: Marmot's identity presented to the app registration as a federated credential, or a client secret of it.
func signInMethods() []pluginsdk.SignInMethod {
	fields := []string{"tenant_id", "client_id", "client_secret"}
	return []pluginsdk.SignInMethod{
		pluginsdk.AzureIdentitySignInAt(""),
		{ID: signInSecret, Label: "Client secret", Description: "Paste the app registration's tenant ID, client ID and a client secret.", Fields: fields, Required: fields},
	}
}

// Config for the Azure Data Factory plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`
	pluginsdk.Federation `json:",inline"`

	TenantID       string `json:"tenant_id,omitempty" label:"Tenant ID" description:"The Entra tenant ID, or a verified domain of the tenant such as contoso.onmicrosoft.com."`
	ClientID       string `json:"client_id,omitempty" label:"Client ID" description:"The application (client) ID of the app registration or managed identity Marmot signs in as. Give it the Data Factory Contributor role, or Reader for discovery alone, on the factories."`
	ClientSecret   string `json:"client_secret,omitempty" label:"Client secret" description:"A client secret of the app registration. Leave it empty to sign in with Marmot's identity through a federated credential instead." sensitive:"true"`
	SubscriptionID string `json:"subscription_id" label:"Subscription ID" description:"The Azure subscription that holds the data factories." validate:"required"`

	ResourceGroups []string `json:"resource_groups,omitempty" group:"Discovery" label:"Resource groups" description:"Resource groups to read factories from. Leave empty to read every factory in the subscription."`
	Factories      []string `json:"factories,omitempty" group:"Discovery" label:"Factories" description:"Names of the factories to catalog. Leave empty to catalog every factory in the resource groups."`

	LinkedServiceZones map[string]string `json:"linked_service_zones,omitempty" group:"Advanced" label:"Linked service zones" description:"Marmot zone of the system each linked service connects to, as a linked service name, or factory/linked service, to a zone. Without it, lineage to a server carries its host as a hint."`

	// Tools bounds what tools may change. A runner sets it in its own config, and tools never run from a pipeline, so the pipeline form does not show it.
	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on the changes tools may make. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner." hidden:"true"`
}

// ToolsConfig bounds what the plugin's tools may change, on top of what the identity may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Factories []string `json:"factories,omitempty" description:"Factories whose pipelines and triggers tools may run, cancel, start or stop, each as resource group/factory. Empty allows none; reads need no entry here"`
}

// Example configuration for the plugin
var _ = `
tenant_id: "00000000-0000-0000-0000-000000000000"
client_id: "11111111-1111-1111-1111-111111111111"
client_secret: "${ADF_CLIENT_SECRET}"
subscription_id: "22222222-2222-2222-2222-222222222222"
resource_groups:
  - "rg-data"
tags:
  - "adf"
`

// Source implements the Azure Data Factory plugin.
type Source struct {
	// loginBase and apiBase stand in for Microsoft's endpoints in tests.
	loginBase string
	apiBase   string
	// watchInterval replaces a trigger's poll interval in tests.
	watchInterval time.Duration
	// now replaces the clock in tests.
	now func() time.Time
}

func (s *Source) clock() time.Time {
	if s != nil && s.now != nil {
		return s.now()
	}
	return time.Now().UTC()
}

// parseConfig decodes a raw config and checks it. No setting has a default to apply.
func parseConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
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

// signIn says how the config signs in: with a client secret, or else with Marmot's identity through the app registration's federated credential.
func (c *Config) signIn() string {
	if c.ClientSecret != "" {
		return signInSecret
	}
	return signInFederated
}

func (c *Config) azureCredentials() *pluginsdk.AzureCredentials {
	return &pluginsdk.AzureCredentials{TenantID: c.TenantID, ClientID: c.ClientID}
}

func (c *Config) check() error {
	if c.TenantID == "" || c.ClientID == "" {
		return fieldError("client_id", "set tenant_id and client_id, with client_secret or a federated credential that trusts Marmot")
	}
	if !tenantPattern.MatchString(c.TenantID) {
		return fieldError("tenant_id", "tenant_id must be the tenant's ID or one of its domains")
	}
	if !uuidPattern.MatchString(c.ClientID) {
		return fieldError("client_id", "client_id must be the application (client) ID, a UUID")
	}
	if !uuidPattern.MatchString(c.SubscriptionID) {
		return fieldError("subscription_id", "subscription_id must be the subscription's ID, a UUID")
	}
	for _, rg := range c.ResourceGroups {
		if !resourceGroupPattern.MatchString(rg) {
			return fieldError("resource_groups", fmt.Sprintf("%q is not a resource group name", rg))
		}
	}
	for _, f := range c.Factories {
		if !factoryPattern.MatchString(f) {
			return fieldError("factories", fmt.Sprintf("%q is not a data factory name", f))
		}
	}
	for _, entry := range c.Tools.Factories {
		rg, f, ok := strings.Cut(entry, "/")
		if !ok || !resourceGroupPattern.MatchString(rg) || !factoryPattern.MatchString(f) {
			return fieldError("tools.factories", fmt.Sprintf("%q is not resource group/factory", entry))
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

// Discover reads the factories the config names and everything in them. Any failed request fails the run, so a partial read never withdraws what the catalog holds.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c, err := newClient(ctx, config, s, "marmot-plugin-azuredatafactory")
	if err != nil {
		return nil, err
	}

	factories, err := c.listFactories(ctx, config.ResourceGroups)
	if err != nil {
		return nil, err
	}
	if len(config.Factories) > 0 {
		factories = slices.DeleteFunc(factories, func(f factory) bool {
			return !slices.ContainsFunc(config.Factories, func(name string) bool { return strings.EqualFold(name, f.Name) })
		})
	}

	b := newBuilder(config, s.clock())
	for _, f := range factories {
		contents, err := c.readFactory(ctx, f)
		if err != nil {
			return nil, err
		}
		b.factory(f, contents)
	}
	log.Info().Int("factories", len(factories)).Int("assets", len(b.result.Assets)).Int("lineage", len(b.result.Lineage)).Msg("Azure Data Factory discovery completed")
	return b.result, nil
}
