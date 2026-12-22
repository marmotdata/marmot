// Package servicebus catalogues Azure Service Bus namespaces, queues, topics and subscriptions with their rules, through Azure Resource Manager or, for the Service Bus emulator and namespaces without Resource Manager access, a connection string, with lineage from topics to their subscriptions and along auto-forwarding and dead-letter forwarding. It offers typed tools to read an entity's message counts and to disable and enable a queue or subscription, and a trigger that fires when a dead-letter count rises above a threshold.
package servicebus

import (
	"context"
	"fmt"
	"net"
	"regexp"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// provider is the provider of every asset the plugin owns.
const provider = "Azure Service Bus"

const requestTimeout = 2 * time.Minute

const (
	resourceGroupChars = `[-A-Za-z0-9._()]{1,90}`
	// namespaceChars is what Azure accepts as a Service Bus namespace name, with mixed case allowed.
	namespaceChars = `[A-Za-z][A-Za-z0-9-]{4,48}[A-Za-z0-9]`
	// entityChars is an entity path: a queue name, or topic/Subscriptions/subscription. Queue and topic names may hold slashes, periods, hyphens and underscores.
	entityChars = `[A-Za-z0-9][A-Za-z0-9._/~-]{0,520}`
)

var (
	uuidPattern = regexp.MustCompile(`^[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}$`)
	// tenantPattern also takes a verified domain such as contoso.onmicrosoft.com, which Entra ID accepts in place of the tenant id.
	tenantPattern        = regexp.MustCompile(`^[A-Za-z0-9](?:[A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)
	resourceGroupPattern = regexp.MustCompile(`^` + resourceGroupChars + `$`)
	namespacePattern     = regexp.MustCompile(`^` + namespaceChars + `$`)
	entityRefPattern     = regexp.MustCompile(`^(` + namespaceChars + `)/(` + entityChars + `)$`)
)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "servicebus",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Azure Service Bus",
		Description:   "Discover namespaces, queues, topics and subscriptions from Azure Service Bus, with lineage from topics to subscriptions and along forwarding and dead-letter forwarding",
		Icon:          "servicebus",
		Category:      "streaming",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.GenerateConfigSpec(Config{}),
		SignIn:        signInMethods(),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(NamespaceFields{}, namespaceType, "Azure Service Bus namespace metadata fields"),
			pluginsdk.AssetSchemaOf(QueueFields{}, queueType, "Azure Service Bus queue metadata fields"),
			pluginsdk.AssetSchemaOf(TopicFields{}, topicType, "Azure Service Bus topic metadata fields"),
			pluginsdk.AssetSchemaOf(SubscriptionFields{}, subscriptionType, "Azure Service Bus subscription metadata fields"),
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
		{ID: signInConnString, Label: "Connection string", Description: "Paste a namespace connection string with the Manage claim.", Fields: []string{"connection_string"}, Required: []string{"connection_string"}},
	}
}

// Config for the Azure Service Bus plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline"`
	pluginsdk.Federation `json:",inline"`

	TenantID       string `json:"tenant_id,omitempty" label:"Tenant ID" description:"The Entra tenant ID, or a verified domain of the tenant such as contoso.onmicrosoft.com."`
	ClientID       string `json:"client_id,omitempty" label:"Client ID" description:"The application (client) ID of the app registration or managed identity Marmot signs in as. Give it the Reader role on the namespaces, or Contributor for the tools that disable and enable entities."`
	ClientSecret   string `json:"client_secret,omitempty" label:"Client secret" description:"A client secret of the app registration. Leave it empty to sign in with Marmot's identity through a federated credential instead." sensitive:"true"`
	SubscriptionID string `json:"subscription_id,omitempty" label:"Subscription ID" description:"The Azure subscription that holds the namespaces. Needed with a tenant and client ID."`

	ConnectionString string `json:"connection_string,omitempty" label:"Connection string" description:"A namespace connection string, used in place of an Entra identity: for the Service Bus emulator, or a namespace Marmot cannot reach through Azure Resource Manager. It needs the Manage claim. For the emulator, give its management port in the endpoint." sensitive:"true"`
	Namespace        string `json:"namespace,omitempty" group:"Discovery" label:"Namespace name" description:"Name of the namespace the connection string points at. Defaults to the first part of its endpoint's host name."`

	ResourceGroups []string `json:"resource_groups,omitempty" group:"Discovery" label:"Resource groups" description:"Resource groups to read namespaces from. Leave empty to read every namespace in the subscription."`
	Namespaces     []string `json:"namespaces,omitempty" group:"Discovery" label:"Namespaces" description:"Names of the namespaces to catalog. Leave empty to catalog every namespace in the resource groups."`

	// Tools bounds what tools may change. A runner sets it in its own config, and tools never run from a pipeline, so the pipeline form does not show it.
	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on the changes tools may make. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner." hidden:"true"`
}

// ToolsConfig bounds what the plugin's tools may change, on top of what the identity may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	Entities []string `json:"entities,omitempty" description:"Queues and subscriptions tools may disable and enable, each as namespace/queue or namespace/topic/Subscriptions/subscription. Empty allows none; reads need no entry here"`
}

// Example configuration for the plugin
var _ = `
tenant_id: "00000000-0000-0000-0000-000000000000"
client_id: "11111111-1111-1111-1111-111111111111"
client_secret: "${SERVICEBUS_CLIENT_SECRET}"
subscription_id: "22222222-2222-2222-2222-222222222222"
resource_groups:
  - "rg-messaging"
tags:
  - "servicebus"
`

// Source implements the Azure Service Bus plugin.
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

func parseConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if config.ConnectionString != "" && config.Namespace == "" {
		config.Namespace = namespaceFromHost(parseConnString(config.ConnectionString).Host)
	}
	if err := config.check(); err != nil {
		return nil, err
	}
	return config, nil
}

// namespaceFromHost is the namespace a host names: its first label, or the host itself for an IP address or a single-label name such as localhost.
func namespaceFromHost(host string) string {
	h := host
	if hh, _, err := net.SplitHostPort(host); err == nil {
		h = hh
	}
	if net.ParseIP(h) != nil {
		return h
	}
	first, _, _ := strings.Cut(h, ".")
	return strings.ToLower(first)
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
	for _, entry := range c.Tools.Entities {
		if _, _, ok := splitEntityRef(entry); !ok {
			return fieldError("tools.entities", fmt.Sprintf("%q is not namespace/queue or namespace/topic/Subscriptions/subscription", entry))
		}
	}
	if c.ConnectionString != "" {
		if c.TenantID != "" || c.ClientID != "" || c.ClientSecret != "" || c.SubscriptionID != "" {
			return fieldError("connection_string", "a connection string excludes tenant_id, client_id, client_secret and subscription_id")
		}
		cs := parseConnString(c.ConnectionString)
		switch {
		case cs.Host == "":
			return fieldError("connection_string", "the connection string has no Endpoint")
		case cs.Entity != "":
			return fieldError("connection_string", "use a namespace connection string, without EntityPath")
		case cs.Signature == "" && (cs.KeyName == "" || cs.Key == ""):
			return fieldError("connection_string", "the connection string needs SharedAccessKeyName and SharedAccessKey, or SharedAccessSignature")
		}
		if len(c.ResourceGroups) > 0 || len(c.Namespaces) > 0 {
			return fieldError("connection_string", "resource_groups and namespaces need a tenant and client ID")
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
	if c.Namespace != "" {
		return fieldError("namespace", "namespace goes with a connection_string; use namespaces to choose namespaces in a subscription")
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
	return nil
}

// splitEntityRef reads namespace/entity-path.
func splitEntityRef(s string) (string, entityRef, bool) {
	m := entityRefPattern.FindStringSubmatch(s)
	if m == nil {
		return "", entityRef{}, false
	}
	e, ok := parseEntity(m[2])
	return m[1], e, ok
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

// backend opens the API the config reads through.
func (s *Source) backend(ctx context.Context, config *Config, userAgent string) (backend, error) {
	if config.signIn() == signInConnString {
		hc := pluginsdk.HTTPClient(ctx)
		hc.Timeout = requestTimeout
		return newAtomBackend(hc, config, userAgent), nil
	}
	c, err := newClient(ctx, config, s, userAgent)
	if err != nil {
		return nil, err
	}
	return &armBackend{c: c, resourceGroups: config.ResourceGroups, names: config.Namespaces}, nil
}

// Discover reads the namespaces the config names and everything in them. Any failed request fails the run, so a partial read never withdraws what the catalog holds.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := parseConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	be, err := s.backend(ctx, config, "marmot-plugin-servicebus")
	if err != nil {
		return nil, err
	}
	namespaces, err := be.namespaces(ctx)
	if err != nil {
		return nil, err
	}
	b := newBuilder(config, s.clock())
	for _, n := range namespaces {
		contents, err := be.read(ctx, n)
		if err != nil {
			return nil, err
		}
		b.namespace(contents)
	}
	log.Info().Int("namespaces", len(namespaces)).Int("assets", len(b.result.Assets)).Int("lineage", len(b.result.Lineage)).Msg("Azure Service Bus discovery completed")
	return b.result, nil
}
