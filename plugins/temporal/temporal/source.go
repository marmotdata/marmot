// Package temporal catalogues the namespaces, schedules, workflow types, task queues and Nexus endpoints of a Temporal service, self-hosted or Temporal Cloud, with schedules, task queues and endpoints linked to the workflow types they start and serve. Its tools read workflow executions and schedules, trigger, pause and unpause schedules and cancel or terminate workflows in the namespaces a runner allows, and its trigger reports failed and timed-out executions of watched workflow types.
package temporal

import (
	"errors"
	"fmt"
	"net"
	"regexp"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	provider          = "Temporal"
	namespaceType     = "Namespace"
	scheduleType      = "Schedule"
	workflowType      = "Workflow"
	taskQueueType     = "Task Queue"
	nexusEndpointType = "Nexus Endpoint"

	defaultLookbackDays     = 30
	defaultMaxWorkflowTypes = 500

	// systemNamespace is the server's own namespace, which holds its internal workflows and is never catalogued unless named.
	systemNamespace = "temporal-system"
)

// namespacePattern is the shape of a Temporal namespace name: Temporal allows letters, digits, dots, hyphens and underscores, and Temporal Cloud adds the account ID after a dot.
var namespacePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,254}$`)

// Config for the Temporal plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	HostPort   string   `json:"host_port" label:"Address" description:"Host and port of the Temporal frontend service, such as temporal.internal:7233, or your Temporal Cloud endpoint." validate:"required"`
	Namespaces []string `json:"namespaces,omitempty" label:"Namespaces" description:"Namespaces to catalog. Leave empty to catalog every namespace the server lists; Temporal Cloud does not list them, so name them there."`

	APIKey            string `json:"api_key,omitempty" group:"Authentication" label:"API key" description:"A Temporal Cloud API key, or a token your server's authorizer accepts. It is only ever sent over TLS." sensitive:"true"`
	TLS               bool   `json:"tls" group:"Authentication" label:"TLS" description:"Connect over TLS. Always on with an API key or a client certificate." default:"false"`
	CACertificate     string `json:"ca_certificate,omitempty" group:"Authentication" label:"CA certificate" description:"PEM certificate of the CA that signed the server's certificate, for a private CA. Replaces the system roots."`
	ClientCertificate string `json:"client_certificate,omitempty" group:"Authentication" label:"Client certificate" description:"PEM client certificate for mutual TLS, as namespaces that sign in with certificates need."`
	ClientKey         string `json:"client_key,omitempty" group:"Authentication" label:"Client key" description:"PEM private key of the client certificate." sensitive:"true"`
	ServerName        string `json:"server_name,omitempty" group:"Authentication" label:"TLS server name" description:"Name to check the server's certificate against, when it differs from the host in the address."`

	IncludeSchedules      bool `json:"include_schedules" group:"Discovery" label:"Schedules" description:"Catalog schedules, with the workflow type each one starts." default:"true"`
	IncludeWorkflowTypes  bool `json:"include_workflow_types" group:"Discovery" label:"Workflow types" description:"Catalog the workflow types that ran within the lookback, are still running or that a schedule starts." default:"true"`
	IncludeTaskQueues     bool `json:"include_task_queues" group:"Discovery" label:"Task queues" description:"Catalog the task queues that workflows, schedules and Nexus endpoints use." default:"true"`
	IncludeNexusEndpoints bool `json:"include_nexus_endpoints" group:"Discovery" label:"Nexus endpoints" description:"Catalog the server's Nexus endpoints. Temporal Cloud manages endpoints in its own API, so leave this off there." default:"false"`
	LookbackDays          int  `json:"workflow_lookback_days,omitempty" group:"Discovery" label:"Workflow lookback (days)" description:"How far back to look for workflow executions when finding workflow types. Running executions count whenever they started." default:"30" validate:"omitempty,min=1,max=365"`

	MaxWorkflowTypes int `json:"max_workflow_types,omitempty" group:"Advanced" label:"Most workflow types per namespace" description:"The run fails when a namespace has more workflow types than this, rather than catalog only some of them." default:"500" validate:"omitempty,min=1,max=5000"`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on the changes tools may make. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// Example configuration for the plugin
var _ = `
host_port: "temporal.internal:7233"
namespaces:
  - "orders"
tags:
  - "temporal"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "temporal",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeNetwork,
		Name:          "Temporal",
		Description:   "Discover namespaces, schedules, workflow types, task queues and Nexus endpoints from Temporal, with the lineage between them",
		Icon:          "temporal",
		Category:      "orchestration",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(NamespaceFields{}, namespaceType, "Temporal namespace metadata fields"),
			pluginsdk.AssetSchemaOf(ScheduleFields{}, scheduleType, "Temporal schedule metadata fields"),
			pluginsdk.AssetSchemaOf(WorkflowFields{}, workflowType, "Temporal workflow type metadata fields"),
			pluginsdk.AssetSchemaOf(TaskQueueFields{}, taskQueueType, "Temporal task queue metadata fields"),
			pluginsdk.AssetSchemaOf(NexusEndpointFields{}, nexusEndpointType, "Temporal Nexus endpoint metadata fields"),
		},
	}
}

// Source implements the Temporal plugin.
type Source struct{}

var (
	_ pluginsdk.Source  = (*Source)(nil)
	_ pluginsdk.Toolset = (*Source)(nil)
	_ pluginsdk.Watcher = (*Source)(nil)
)

// loadConfig decodes, defaults and checks a raw config without calling Temporal. Discovery, tools and triggers share it, since the host starts a fresh process for each call.
func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	config.HostPort = strings.TrimSpace(config.HostPort)
	if config.LookbackDays == 0 {
		config.LookbackDays = defaultLookbackDays
	}
	if config.MaxWorkflowTypes == 0 {
		config.MaxWorkflowTypes = defaultMaxWorkflowTypes
	}
	// These default to true, which a bool's zero value cannot say, so an absent key is what turns them on.
	for key, field := range map[string]*bool{
		"include_schedules":      &config.IncludeSchedules,
		"include_workflow_types": &config.IncludeWorkflowTypes,
		"include_task_queues":    &config.IncludeTaskQueues,
	} {
		if _, ok := rawConfig[key]; !ok {
			*field = true
		}
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if err := config.check(rawConfig); err != nil {
		return nil, err
	}
	if err := config.Tools.Validate(); err != nil {
		return nil, err
	}
	return config, nil
}

func (c *Config) check(rawConfig pluginsdk.RawConfig) error {
	if _, port, err := net.SplitHostPort(c.HostPort); err != nil || port == "" || strings.Contains(c.HostPort, "/") {
		return fmt.Errorf("host_port: %q is not host:port, such as temporal.internal:7233", c.HostPort)
	}
	for _, ns := range c.Namespaces {
		if !namespacePattern.MatchString(ns) {
			return fmt.Errorf("namespaces: %q is not a Temporal namespace name", ns)
		}
	}
	if (c.ClientCertificate == "") != (c.ClientKey == "") {
		return errors.New("the client certificate and client key must be set together")
	}
	// An explicit tls: false next to a credential would send it in plain text, so it is refused rather than overridden.
	if v, ok := rawConfig["tls"].(bool); ok && !v && (c.APIKey != "" || c.ClientCertificate != "") {
		return errors.New("an API key or a client certificate needs TLS: remove tls: false")
	}
	if _, err := c.transportCredentials(); err != nil {
		return err
	}
	return nil
}

// Validate validates the plugin configuration without calling Temporal.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}
