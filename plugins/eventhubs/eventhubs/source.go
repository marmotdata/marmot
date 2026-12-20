// Package eventhubs catalogues Azure Event Hubs namespaces, event hubs, consumer groups and schema registry groups and schemas, through Azure Resource Manager or, for the Event Hubs emulator and namespaces without Resource Manager access, a connection string, with lineage from Capture to the Blob containers it writes, and offers a typed tool to read an event hub's partition sequence numbers.
package eventhubs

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
const provider = "Azure Event Hubs"

const requestTimeout = 2 * time.Minute

const (
	resourceGroupChars = `[-A-Za-z0-9._()]{1,90}`
	// namespaceChars is what Azure accepts as an Event Hubs namespace name, with the emulator's mixed case allowed.
	namespaceChars = `[A-Za-z][A-Za-z0-9-]{4,48}[A-Za-z0-9]`
	// hubChars is what Azure accepts as an event hub name.
	hubChars = `[A-Za-z0-9][A-Za-z0-9._-]{0,255}`
	// schemaPartChars is what the schema registry accepts as a schema group or schema name.
	schemaPartChars = `[A-Za-z0-9][A-Za-z0-9._-]{0,49}`
)

var (
	uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	// tenantPattern also takes a verified domain such as contoso.onmicrosoft.com, which Entra ID accepts in place of the tenant id.
	tenantPattern        = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)
	resourceGroupPattern = regexp.MustCompile(`^` + resourceGroupChars + `$`)
	namespacePattern     = regexp.MustCompile(`^` + namespaceChars + `$`)
	hubPattern           = regexp.MustCompile(`^` + hubChars + `$`)
	schemaEntryPattern   = regexp.MustCompile(`^(` + namespaceChars + `)/(` + schemaPartChars + `)/(` + schemaPartChars + `)$`)
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "eventhubs",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Azure Event Hubs",
		Description:   "Discover namespaces, event hubs, consumer groups and schema registry schemas from Azure Event Hubs, with lineage from Capture to the Blob containers it writes",
		Icon:          "eventhubs",
		Category:      "streaming",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
		SignIn:        signInMethods(),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(NamespaceFields{}, namespaceType, "Azure Event Hubs namespace metadata fields"),
			pluginsdk.AssetSchemaOf(EventHubFields{}, eventHubType, "Azure Event Hubs event hub metadata fields"),
			pluginsdk.AssetSchemaOf(ConsumerGroupFields{}, consumerGroupType, "Azure Event Hubs consumer group metadata fields"),
			pluginsdk.AssetSchemaOf(SchemaGroupFields{}, schemaGroupType, "Azure Event Hubs schema group metadata fields"),
			pluginsdk.AssetSchemaOf(SchemaFields{}, schemaType, "Azure Event Hubs schema registry schema metadata fields"),
		},
	}
}

// Ways the plugin signs in.
const (
	signInSecret     = "secret"
	signInFederated  = "marmot"
	signInConnString = "connection_string"
)

// signInMethods are the ways to sign in the host offers: Marmot's identity presented to the app registration as a federated credential, a client secret of it, or a namespace connection string.
func signInMethods() []pluginsdk.SignInMethod {
	fields := []string{"tenant_id", "client_id", "client_secret"}
	return []pluginsdk.SignInMethod{
		pluginsdk.AzureIdentitySignInAt(""),
		{ID: signInSecret, Label: "Client secret", Description: "Paste the app registration's tenant ID, client ID and a client secret.", Fields: fields, Required: fields},
		{ID: signInConnString, Label: "Connection string", Description: "Paste a namespace connection string and name the event hubs to read.", Fields: []string{"connection_string", "event_hubs"}, Required: []string{"connection_string", "event_hubs"}},
	}
}

// Config for the Azure Event Hubs plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`
	pluginsdk.Federation `json:",inline"`

	TenantID       string `json:"tenant_id,omitempty" label:"Tenant ID" description:"The Entra tenant ID, or a verified domain of the tenant such as contoso.onmicrosoft.com."`
	ClientID       string `json:"client_id,omitempty" label:"Client ID" description:"The application (client) ID of the app registration or managed identity Marmot signs in as. Give it the Reader role on the namespaces."`
	ClientSecret   string `json:"client_secret,omitempty" label:"Client secret" description:"A client secret of the app registration. Leave it empty to sign in with Marmot's identity through a federated credential instead." sensitive:"true"`
	SubscriptionID string `json:"subscription_id,omitempty" label:"Subscription ID" description:"The Azure subscription that holds the namespaces. Needed with a tenant and client ID."`

	ConnectionString string   `json:"connection_string,omitempty" label:"Connection string" description:"A namespace connection string, used in place of an Entra identity: for the Event Hubs emulator, or a namespace Marmot cannot reach through Azure Resource Manager. It needs the Listen claim." sensitive:"true"`
	EventHubs        []string `json:"event_hubs,omitempty" label:"Event hubs" description:"Event hubs to read through the connection string, which cannot list them."`
	Namespace        string   `json:"namespace,omitempty" group:"Discovery" label:"Namespace name" description:"Name of the namespace the connection string points at. Defaults to the first part of its endpoint's host name."`

	ResourceGroups []string `json:"resource_groups,omitempty" group:"Discovery" label:"Resource groups" description:"Resource groups to read namespaces from. Leave empty to read every namespace in the subscription."`
	Namespaces     []string `json:"namespaces,omitempty" group:"Discovery" label:"Namespaces" description:"Names of the namespaces to catalog. Leave empty to catalog every namespace in the resource groups."`
	Schemas        []string `json:"schemas,omitempty" group:"Discovery" label:"Schemas" description:"Schema registry schemas to catalog with their fields, each as namespace/schema group/schema. The registry cannot list a group's schemas. Needs the Schema Registry Reader role."`

	StorageAccountZones map[string]string `json:"storage_account_zones,omitempty" group:"Advanced" label:"Storage account zones" description:"Marmot zone of each storage account Capture writes to, as account name to zone, matching the zone of its Azure Blob Storage pipeline. Without it, lineage carries the account's Blob endpoint as a hint."`
}

// Example configuration for the plugin
var _ = `
tenant_id: "00000000-0000-0000-0000-000000000000"
client_id: "11111111-1111-1111-1111-111111111111"
client_secret: "${EVENTHUBS_CLIENT_SECRET}"
subscription_id: "22222222-2222-2222-2222-222222222222"
resource_groups:
  - "rg-streaming"
tags:
  - "eventhubs"
`

// Source implements the Azure Event Hubs plugin.
type Source struct {
	// loginBase, apiBase and schemaBase stand in for Microsoft's endpoints in tests.
	loginBase  string
	apiBase    string
	schemaBase string
	// readers replaces the AMQP reader in tests.
	readers func(config *Config, c *client, namespace string) (hubReader, error)
	// now replaces the clock in tests.
	now func() time.Time
}

func (s *Source) clock() time.Time {
	if s != nil && s.now != nil {
		return s.now()
	}
	return time.Now().UTC()
}

func parseConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if config.ConnectionString != "" && config.Namespace == "" {
		host, _ := connectionEndpoint(config.ConnectionString)
		config.Namespace = namespaceFromHost(host)
	}
	if err := config.check(); err != nil {
		return nil, err
	}
	return config, nil
}

func fieldError(field, message string) error {
	return pluginsdk.ValidationErrors{Errors: []pluginsdk.ValidationError{{Field: field, Message: message}}}
}

// signIn says how the config signs in: with a connection string, a client secret or else Marmot's identity through the app registration's federated credential.
func (c *Config) signIn() string {
	switch {
	case c.ConnectionString != "":
		return signInConnString
	case c.ClientSecret != "":
		return signInSecret
	}
	return signInFederated
}

func (c *Config) azureCredentials() *pluginsdk.AzureCredentials {
	return &pluginsdk.AzureCredentials{TenantID: c.TenantID, ClientID: c.ClientID}
}

func (c *Config) check() error {
	if c.ConnectionString != "" {
		if c.TenantID != "" || c.ClientID != "" || c.ClientSecret != "" || c.SubscriptionID != "" {
			return fieldError("connection_string", "a connection string excludes tenant_id, client_id, client_secret and subscription_id")
		}
		host, entity := connectionEndpoint(c.ConnectionString)
		if host == "" {
			return fieldError("connection_string", "the connection string has no Endpoint")
		}
		if entity {
			return fieldError("connection_string", "use a namespace connection string, without EntityPath")
		}
		if len(c.EventHubs) == 0 {
			return fieldError("event_hubs", "name the event hubs to read through the connection string")
		}
		for _, h := range c.EventHubs {
			if !hubPattern.MatchString(h) {
				return fieldError("event_hubs", fmt.Sprintf("%q is not an event hub name", h))
			}
		}
		if len(c.Schemas) > 0 || len(c.ResourceGroups) > 0 || len(c.Namespaces) > 0 {
			return fieldError("connection_string", "schemas, resource_groups and namespaces need a tenant and client ID")
		}
		return nil
	}
	if c.TenantID == "" || c.ClientID == "" {
		return fieldError("client_id", "set tenant_id and client_id, with client_secret or a federated credential that trusts Marmot, or a connection_string")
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
	if len(c.EventHubs) > 0 || c.Namespace != "" {
		return fieldError("event_hubs", "event_hubs and namespace go with a connection_string; Azure Resource Manager lists every event hub")
	}
	for _, rg := range c.ResourceGroups {
		if !resourceGroupPattern.MatchString(rg) {
			return fieldError("resource_groups", fmt.Sprintf("%q is not a resource group name", rg))
		}
	}
	for _, n := range c.Namespaces {
		if !namespacePattern.MatchString(n) {
			return fieldError("namespaces", fmt.Sprintf("%q is not a namespace name", n))
		}
	}
	for _, s := range c.Schemas {
		if !schemaEntryPattern.MatchString(s) {
			return fieldError("schemas", fmt.Sprintf("%q is not namespace/schema group/schema", s))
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

// Discover reads the namespaces the config names and everything in them. Any failed request fails the run, so a partial read never withdraws what the catalog holds.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	b := newBuilder(config, s.clock())
	if config.signIn() == signInConnString {
		contents, err := s.readConnectionString(ctx, config)
		if err != nil {
			return nil, err
		}
		b.namespace(contents)
		log.Info().Int("event_hubs", len(contents.Hubs)).Int("assets", len(b.result.Assets)).Msg("Azure Event Hubs discovery completed")
		return b.result, nil
	}

	c, err := newClient(ctx, config, s, "marmot-plugin-eventhubs")
	if err != nil {
		return nil, err
	}
	namespaces, err := c.listNamespaces(ctx, config.ResourceGroups)
	if err != nil {
		return nil, err
	}
	if len(config.Namespaces) > 0 {
		namespaces = slices.DeleteFunc(namespaces, func(n namespace) bool {
			return !slices.ContainsFunc(config.Namespaces, func(name string) bool { return strings.EqualFold(name, n.Name) })
		})
	}
	for _, n := range namespaces {
		contents, err := c.readNamespace(ctx, n)
		if err != nil {
			return nil, err
		}
		if err := s.readSchemas(ctx, c, config, contents); err != nil {
			return nil, err
		}
		b.namespace(contents)
	}
	log.Info().Int("namespaces", len(namespaces)).Int("assets", len(b.result.Assets)).Int("lineage", len(b.result.Lineage)).Msg("Azure Event Hubs discovery completed")
	return b.result, nil
}

// readSchemas reads the schemas the config names in one namespace. A schema whose group the namespace does not have fails the run, as does one the registry cannot return.
func (s *Source) readSchemas(ctx context.Context, c *client, config *Config, contents *namespaceContents) error {
	for _, entry := range config.Schemas {
		m := schemaEntryPattern.FindStringSubmatch(entry)
		if m == nil || !strings.EqualFold(m[1], contents.Namespace.Name) {
			continue
		}
		group := ""
		for _, g := range contents.SchemaGroups {
			if strings.EqualFold(g.Name, m[2]) {
				group = g.Name
			}
		}
		if group == "" {
			return fmt.Errorf("namespace %s has no schema group %s", contents.Namespace.Name, m[2])
		}
		schema, err := c.readSchema(ctx, s.schemaEndpoint(contents.Namespace.Name), group, m[3])
		if err != nil {
			return err
		}
		contents.Schemas = append(contents.Schemas, *schema)
	}
	return nil
}

// reader opens the AMQP reader for a namespace: the connection string's, or the Entra identity's for namespace.servicebus.windows.net.
func (s *Source) reader(config *Config, c *client, ns string) (hubReader, error) {
	if s != nil && s.readers != nil {
		return s.readers(config, c, ns)
	}
	if config.signIn() == signInConnString {
		return newSDKReader(config.ConnectionString, "", nil), nil
	}
	return newSDKReader("", strings.ToLower(ns)+".servicebus.windows.net", c), nil
}

// readConnectionString reads the event hubs the config names through the AMQP management node. An event hub that cannot be read fails the run.
func (s *Source) readConnectionString(ctx context.Context, config *Config) (*namespaceContents, error) {
	r, err := s.reader(config, nil, config.Namespace)
	if err != nil {
		return nil, err
	}
	defer r.close(ctx)
	host, _ := connectionEndpoint(config.ConnectionString)
	out := &namespaceContents{}
	out.Namespace.Name = config.Namespace
	out.Namespace.Properties.ServiceBusEndpoint = "sb://" + host + "/"
	seen := map[string]bool{}
	for _, name := range config.EventHubs {
		if seen[strings.ToLower(name)] {
			continue
		}
		seen[strings.ToLower(name)] = true
		info, err := r.hub(ctx, name)
		if err != nil {
			return nil, err
		}
		var h eventHub
		h.Name = name
		if info.Name != "" {
			h.Name = info.Name
		}
		h.Properties.PartitionIDs = info.PartitionIDs
		h.Properties.PartitionCount = len(info.PartitionIDs)
		if !info.CreatedOn.IsZero() {
			h.Properties.CreatedAt = info.CreatedOn.UTC().Format(time.RFC3339Nano)
		}
		out.Hubs = append(out.Hubs, hubContents{Hub: h})
	}
	return out, nil
}
