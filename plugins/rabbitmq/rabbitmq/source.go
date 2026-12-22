// Package rabbitmq catalogues a RabbitMQ broker through its management HTTP API: each virtual host, exchange, queue and stream, with lineage from exchanges to the queues and exchanges they are bound to and to their alternate exchange, from queues to their dead letter exchange, and along shovels and federation links. It also offers tools to read a queue's status, bind and unbind a queue and purge one, and a trigger that reports queues that back up or lose their consumers.
package rabbitmq

import (
	"context"
	"fmt"
	"net"
	"net/url"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	defaultPageSize = 500
	// maxPageSize is the largest page the management API serves.
	maxPageSize = 500
)

// Config for the RabbitMQ plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	URL      string `json:"url" label:"Management URL" description:"Address of the RabbitMQ management API, such as https://rabbitmq.example.com:15672." validate:"required"`
	Username string `json:"username,omitempty" description:"User to sign in as. It needs the monitoring tag to see every virtual host, or the management tag and permissions on the virtual hosts to catalog."`
	Password string `json:"password,omitempty" description:"Password of the user." sensitive:"true"`
	Token    string `json:"token,omitempty" group:"Authentication" label:"OAuth 2 access token" description:"An access token for a broker that signs users in with the OAuth 2 plugin, sent in place of the username and password." sensitive:"true"`

	TLSSkipVerify bool `json:"tls_skip_verify,omitempty" group:"Authentication" label:"Skip TLS verification" description:"Accept the management API's certificate without checking it."`

	VHosts                  []string `json:"vhosts,omitempty" group:"Discovery" label:"Virtual hosts" description:"Only catalog these virtual hosts. Leave empty for every virtual host the user can see; a listed one the user cannot see fails the run."`
	IncludeBuiltinExchanges bool     `json:"include_builtin_exchanges,omitempty" group:"Discovery" label:"Built-in exchanges" description:"Catalog the amq.* exchanges every virtual host has." default:"false"`
	IncludeExclusiveQueues  bool     `json:"include_exclusive_queues,omitempty" group:"Discovery" label:"Exclusive queues" description:"Catalog exclusive queues, which belong to one connection and go when it closes." default:"false"`
	DiscoverLineage         bool     `json:"discover_lineage" group:"Discovery" label:"Lineage" description:"Link exchanges to the queues and exchanges they are bound to, queues to their dead letter exchange, and the ends of shovels and federation links." default:"true"`

	AMQPAddress string `json:"amqp_address,omitempty" group:"Advanced" label:"AMQP address" description:"Host and port clients and other brokers use to reach this broker over AMQP, so their shovels and federation links find it. Defaults to the management URL's host on port 5672."`
	PageSize    int    `json:"page_size,omitempty" group:"Advanced" label:"Page size" description:"Exchanges and queues asked for per page." default:"500" validate:"omitempty,min=1,max=500"`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Which queues tools may change. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// Example configuration for the plugin
var _ = `
url: "https://rabbitmq.example.com:15672"
username: "marmot"
password: "${RABBITMQ_PASSWORD}"
vhosts:
  - "/"
tags:
  - "rabbitmq"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "rabbitmq",
		MarmotVersion: ">=0.13.0",
		Name:          "RabbitMQ",
		Description:   "Discover virtual hosts, exchanges, queues and streams from RabbitMQ, with lineage from bindings, shovels and federation",
		Icon:          "rabbitmq",
		Category:      "messaging",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(VHostFields{}, vhostType, "RabbitMQ virtual host metadata fields"),
			pluginsdk.AssetSchemaOf(ExchangeFields{}, exchangeType, "RabbitMQ exchange metadata fields"),
			pluginsdk.AssetSchemaOf(QueueFields{}, queueType, "RabbitMQ queue metadata fields"),
			pluginsdk.AssetSchemaOf(QueueFields{}, streamType, "RabbitMQ stream metadata fields"),
		},
	}
}

// Source implements the RabbitMQ plugin.
type Source struct{}

var (
	_ pluginsdk.Source  = (*Source)(nil)
	_ pluginsdk.Toolset = (*Source)(nil)
	_ pluginsdk.Watcher = (*Source)(nil)
)

func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	pluginsdk.ApplyDefaults(config, rawConfig)
	// discover_lineage is documented as on by default and applies only when its key is absent, since Go's zero value cannot tell unset from false.
	if _, ok := rawConfig["discover_lineage"]; !ok {
		config.DiscoverLineage = true
	}
	if config.PageSize == 0 {
		config.PageSize = defaultPageSize
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}

	u, err := url.Parse(config.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("url must be an http or https address, such as https://rabbitmq.example.com:15672")
	}
	if u.User != nil {
		return nil, fmt.Errorf("url must not carry credentials: set username and password instead")
	}
	if u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("url must not have a query or fragment")
	}
	if config.Token == "" && (config.Username == "" || config.Password == "") {
		return nil, fmt.Errorf("set username and password, or token for a broker that uses OAuth 2")
	}
	if config.AMQPAddress == "" {
		config.AMQPAddress = net.JoinHostPort(u.Hostname(), "5672")
	} else if _, _, err := net.SplitHostPort(config.AMQPAddress); err != nil {
		return nil, fmt.Errorf("amqp_address must be host:port: %w", err)
	}
	if config.PageSize < 1 || config.PageSize > maxPageSize {
		return nil, fmt.Errorf("page_size must be between 1 and %d", maxPageSize)
	}
	if err := config.Tools.Validate(); err != nil {
		return nil, err
	}
	return config, nil
}

func newAPIClient(ctx context.Context, config *Config) *client {
	return newClient(pluginsdk.HTTPClient(ctx), config)
}

// Validate validates the plugin configuration without calling the broker.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

// vhostState is everything read from one virtual host.
type vhostState struct {
	vhost     vhost
	exchanges []exchange
	queues    []queue
	bindings  []binding
	policies  []policy
	shovels   []parameter
	upstreams []parameter
	sets      []parameter
}

// Discover catalogues the broker's virtual hosts, exchanges, queues and streams.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c := newAPIClient(ctx, config)

	vhosts, err := c.vhosts(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing virtual hosts: %w", err)
	}
	selected, err := selectVHosts(vhosts, config.VHosts)
	if err != nil {
		return nil, err
	}

	states := make([]*vhostState, 0, len(selected))
	for _, vh := range selected {
		st, err := readVHost(ctx, c, config, vh)
		if err != nil {
			return nil, err
		}
		states = append(states, st)
	}
	return build(config, states, time.Now()), nil
}

// selectVHosts keeps the virtual hosts the config names, in the broker's order. A named virtual host the broker does not have fails the run, so a typo never empties the catalog.
func selectVHosts(all []vhost, want []string) ([]vhost, error) {
	if len(want) == 0 {
		return all, nil
	}
	var out []vhost
	for _, name := range want {
		i := slices.IndexFunc(all, func(v vhost) bool { return v.Name == name })
		if i < 0 {
			return nil, fmt.Errorf("virtual host %q is not on the broker or the user cannot see it", name)
		}
		out = append(out, all[i])
	}
	return out, nil
}

// readVHost reads every object of one virtual host. Any failed read fails the run (R-PLUGIN-8).
func readVHost(ctx context.Context, c *client, config *Config, vh vhost) (*vhostState, error) {
	st := &vhostState{vhost: vh}
	var err error
	if st.exchanges, err = c.exchanges(ctx, vh.Name, config.PageSize); err != nil {
		return nil, fmt.Errorf("listing exchanges of virtual host %q: %w", vh.Name, err)
	}
	if st.queues, err = c.queues(ctx, vh.Name, config.PageSize); err != nil {
		return nil, fmt.Errorf("listing queues of virtual host %q: %w", vh.Name, err)
	}
	if st.bindings, err = c.bindings(ctx, vh.Name); err != nil {
		return nil, fmt.Errorf("listing bindings of virtual host %q: %w", vh.Name, err)
	}
	if st.policies, err = c.policies(ctx, vh.Name); err != nil {
		return nil, fmt.Errorf("listing policies of virtual host %q: %w", vh.Name, err)
	}
	if st.shovels, err = c.parameters(ctx, "shovel", vh.Name); err != nil {
		return nil, fmt.Errorf("listing shovels of virtual host %q: %w", vh.Name, err)
	}
	if st.upstreams, err = c.parameters(ctx, "federation-upstream", vh.Name); err != nil {
		return nil, fmt.Errorf("listing federation upstreams of virtual host %q: %w", vh.Name, err)
	}
	if st.sets, err = c.parameters(ctx, "federation-upstream-set", vh.Name); err != nil {
		return nil, fmt.Errorf("listing federation upstream sets of virtual host %q: %w", vh.Name, err)
	}
	return st, nil
}

// keepExchange leaves out the default exchange, which every queue is bound to implicitly and which has no name to catalog, and the amq.* exchanges unless the config asks for them.
func keepExchange(config *Config, e exchange) bool {
	if e.Name == "" {
		return false
	}
	return config.IncludeBuiltinExchanges || !strings.HasPrefix(e.Name, "amq.")
}

// keepQueue leaves out the broker's own internal queues and, unless the config asks for them, exclusive queues, which come and go with their connection.
func keepQueue(config *Config, q queue) bool {
	if q.Internal {
		return false
	}
	return config.IncludeExclusiveQueues || !q.Exclusive
}

// build turns what was read into assets and lineage.
func build(config *Config, states []*vhostState, now time.Time) *pluginsdk.DiscoveryResult {
	result := &pluginsdk.DiscoveryResult{ZoneBindings: []pluginsdk.ZoneBinding{zoneBinding(config)}}
	l := newLineage(config)

	// Every vhost's objects are indexed first, so a shovel in one virtual host can link to a queue in another.
	for _, st := range states {
		for _, e := range st.exchanges {
			if keepExchange(config, e) {
				l.add(endpoint{VHost: e.VHost, Type: exchangeType, Name: e.Name}, exchangeMRN(config, e.VHost, e.Name))
			}
		}
		for _, q := range st.queues {
			if keepQueue(config, q) {
				l.add(endpoint{VHost: q.VHost, Type: queueType, Name: q.Name}, assetMRN(config, queueAssetType(q), q.VHost, q.Name))
			}
		}
	}

	for _, st := range states {
		vhMRN := vhostMRN(config, st.vhost.Name)
		result.Assets = append(result.Assets, vhostAsset(config, st, vhMRN, now))
		for _, e := range st.exchanges {
			if !keepExchange(config, e) {
				continue
			}
			a := exchangeAsset(config, e, now)
			result.Assets = append(result.Assets, a)
			l.edge(vhMRN, *a.MRN, "CONTAINS")
		}
		for _, q := range st.queues {
			if !keepQueue(config, q) {
				continue
			}
			a := queueAsset(config, q, now)
			result.Assets = append(result.Assets, a)
			l.edge(vhMRN, *a.MRN, "CONTAINS")
		}
		if config.DiscoverLineage {
			l.vhost(st)
		}
	}
	result.Lineage = l.edges
	return result
}

func newAsset(config *Config, assetType, name, mrnValue string, metadata map[string]any, now time.Time) pluginsdk.Asset {
	return pluginsdk.Asset{
		Name:      &name,
		MRN:       &mrnValue,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Tags:      pluginsdk.InterpolateTags(config.Tags, metadata),
		Sources: []pluginsdk.AssetSource{{
			Name:       provider,
			LastSyncAt: now,
			Properties: metadata,
			Priority:   1,
		}},
	}
}

func vhostAsset(config *Config, st *vhostState, mrnValue string, now time.Time) pluginsdk.Asset {
	vh := st.vhost
	description, tags, queueType := vh.Description, stringList(vh.Tags), vh.DefaultQueueType
	if vh.Metadata != nil {
		description = firstNonEmpty(vh.Metadata.Description, description)
		if t := stringList(vh.Metadata.Tags); len(t) > 0 {
			tags = t
		}
		queueType = firstNonEmpty(vh.Metadata.DefaultQueueType, queueType)
	}
	metadata := map[string]any{
		"vhost":                vh.Name,
		"default_queue_type":   queueType,
		"tracing":              vh.Tracing,
		"vhost_tags":           tags,
		"policies":             policyList(st.policies),
		"shovels":              shovelList(st.shovels),
		"federation_upstreams": upstreamList(st.upstreams),
	}
	if vh.ProtectedFromDeletion != nil {
		metadata["protected_from_deletion"] = *vh.ProtectedFromDeletion
	}
	a := newAsset(config, vhostType, vh.Name, mrnValue, metadata, now)
	if description != "" {
		a.Description = &description
	}
	return a
}

func exchangeAsset(config *Config, e exchange, now time.Time) pluginsdk.Asset {
	metadata := map[string]any{
		"vhost":         e.VHost,
		"exchange_type": e.Type,
		"durable":       e.Durable,
		"auto_delete":   e.AutoDelete,
		"internal":      e.Internal,
		"arguments":     nonNilMap(e.Arguments),
		"policy":        e.Policy,
	}
	return newAsset(config, exchangeType, e.Name, exchangeMRN(config, e.VHost, e.Name), metadata, now)
}

func queueAsset(config *Config, q queue, now time.Time) pluginsdk.Asset {
	metadata := map[string]any{
		"vhost":            q.VHost,
		"queue_type":       q.Type,
		"durable":          q.Durable,
		"auto_delete":      q.AutoDelete,
		"exclusive":        q.Exclusive,
		"arguments":        nonNilMap(q.Arguments),
		"policy":           deref(q.Policy),
		"operator_policy":  deref(q.OperatorPolicy),
		"effective_policy": nonNilMap(q.EffectivePolicy),
	}
	t := queueAssetType(q)
	return newAsset(config, t, q.Name, assetMRN(config, t, q.VHost, q.Name), metadata, now)
}

func policyList(policies []policy) []map[string]any {
	out := make([]map[string]any, 0, len(policies))
	for _, p := range policies {
		out = append(out, map[string]any{
			"name":       p.Name,
			"pattern":    p.Pattern,
			"apply_to":   p.ApplyTo,
			"priority":   p.Priority,
			"definition": nonNilMap(p.Definition),
		})
	}
	slices.SortFunc(out, func(a, b map[string]any) int { return strings.Compare(a["name"].(string), b["name"].(string)) })
	return out
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func nonNilMap(m map[string]any) map[string]any {
	if m == nil {
		return map[string]any{}
	}
	return m
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// stringList reads virtual host tags, which RabbitMQ gives as a list or, in older versions, as one comma-separated string.
func stringList(v any) []string {
	out := []string{}
	switch t := v.(type) {
	case []any:
		for _, item := range t {
			if s, ok := item.(string); ok && s != "" {
				out = append(out, s)
			}
		}
	case string:
		for _, s := range strings.Split(t, ",") {
			if s = strings.TrimSpace(s); s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}
