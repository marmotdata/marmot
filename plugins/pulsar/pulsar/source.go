// Package pulsar catalogues an Apache Pulsar cluster through its admin REST API: tenants, namespaces with their policies, topics with their schemas and subscriptions, and Pulsar Functions and IO sources and sinks, with lineage from topics through functions and connectors to the systems connectors read and write. It also offers tools to read topic and subscription stats, move a subscription's cursor, start, stop and restart functions and connectors and change a namespace's retention or message TTL, and triggers that report subscription backlogs and failing functions.
package pulsar

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	provider      = "Pulsar"
	tenantType    = "Tenant"
	namespaceType = "Namespace"
	topicType     = "Topic"
	functionType  = "Function"
	connectorType = "Pipeline"
)

// Config for the Pulsar plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	AdminURL string `json:"admin_url" label:"Admin URL" description:"The broker or proxy's admin REST API, such as http://pulsar.example.com:8080 or a StreamNative Cloud cluster's HTTP service URL." validate:"required,url"`

	Token              string `json:"token,omitempty" group:"Authentication" label:"Token" description:"A JWT for token authentication. Leave empty to sign in with OAuth2 or for a cluster without authentication." sensitive:"true"`
	OAuth2IssuerURL    string `json:"oauth2_issuer_url,omitempty" group:"Authentication" label:"OAuth2 issuer URL" description:"The OAuth2 issuer for client credentials sign-in, such as https://auth.streamnative.cloud/. Its token endpoint is read from its OpenID configuration." validate:"omitempty,url"`
	OAuth2ClientID     string `json:"oauth2_client_id,omitempty" group:"Authentication" label:"OAuth2 client ID" description:"The client ID to sign in as, such as a StreamNative service account's client_id."`
	OAuth2ClientSecret string `json:"oauth2_client_secret,omitempty" group:"Authentication" label:"OAuth2 client secret" description:"The client's secret, such as a StreamNative service account's client_secret." sensitive:"true"`
	OAuth2Audience     string `json:"oauth2_audience,omitempty" group:"Authentication" label:"OAuth2 audience" description:"The audience the cluster expects in its tokens, such as urn:sn:pulsar:<organisation>:<instance> on StreamNative Cloud."`
	OAuth2Scope        string `json:"oauth2_scope,omitempty" group:"Authentication" label:"OAuth2 scope" description:"Scopes to ask for, separated by spaces. Most issuers need none."`

	Tenants              []string `json:"tenants,omitempty" group:"Discovery" label:"Tenants" description:"Only catalog these tenants. Leave empty for every tenant the credentials can see."`
	Namespaces           []string `json:"namespaces,omitempty" group:"Discovery" label:"Namespaces" description:"Only catalog these namespaces, as tenant/namespace. Leave empty for every namespace of the catalogued tenants."`
	IncludeSystem        bool     `json:"include_system" group:"Discovery" label:"System topics" description:"Catalog the pulsar tenant, the functions worker's namespace and topics whose names start with __." default:"false"`
	IncludeSchemas       bool     `json:"include_schemas" group:"Discovery" label:"Schemas" description:"Read each topic's schema, with columns for Avro, JSON and Protobuf record schemas." default:"true"`
	IncludeSubscriptions bool     `json:"include_subscriptions" group:"Discovery" label:"Subscriptions" description:"Record the names of each persistent topic's subscriptions." default:"true"`
	IncludeFunctions     bool     `json:"include_functions" group:"Discovery" label:"Functions and connectors" description:"Catalog Pulsar Functions and IO sources and sinks, with their lineage." default:"true"`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Which topics and namespaces tools may read and change. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// Example configuration for the plugin
var _ = `
admin_url: "https://pulsar.example.com:8443"
token: "${PULSAR_TOKEN}"
tenants:
  - "shop"
tags:
  - "pulsar"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "pulsar",
		MarmotVersion: ">=0.13.0",
		Name:          "Apache Pulsar",
		Description:   "Discover tenants, namespaces, topics with their schemas, and functions and IO connectors from Apache Pulsar, with lineage through functions and connectors",
		Icon:          "pulsar",
		Category:      "streaming",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(TenantFields{}, tenantType, "Pulsar tenant metadata fields"),
			pluginsdk.AssetSchemaOf(NamespaceFields{}, namespaceType, "Pulsar namespace metadata fields"),
			pluginsdk.AssetSchemaOf(TopicFields{}, topicType, "Pulsar topic metadata fields"),
			pluginsdk.AssetSchemaOf(FunctionFields{}, functionType, "Pulsar Function metadata fields"),
			pluginsdk.AssetSchemaOf(ConnectorFields{}, connectorType, "Pulsar IO source and sink metadata fields"),
		},
	}
}

// Source implements the Pulsar plugin.
type Source struct {
	// httpClient replaces the host's HTTP client in tests.
	httpClient *http.Client
}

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
	// The include switches default to true only when their key is absent, so an explicit false is kept.
	for key, field := range map[string]*bool{
		"include_schemas":       &config.IncludeSchemas,
		"include_subscriptions": &config.IncludeSubscriptions,
		"include_functions":     &config.IncludeFunctions,
	} {
		if _, ok := rawConfig[key]; !ok {
			*field = true
		}
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	config.AdminURL = strings.TrimRight(strings.TrimSpace(config.AdminURL), "/")
	if config.Token != "" && config.OAuth2IssuerURL != "" {
		return nil, errors.New("set either token or oauth2_issuer_url, not both")
	}
	if config.OAuth2IssuerURL != "" && (config.OAuth2ClientID == "" || config.OAuth2ClientSecret == "") {
		return nil, errors.New("OAuth2 sign-in needs oauth2_client_id and oauth2_client_secret")
	}
	for _, ns := range config.Namespaces {
		if _, err := parseNamespace(ns); err != nil {
			return nil, fmt.Errorf("namespaces: %w", err)
		}
	}
	if err := config.Tools.validate(); err != nil {
		return nil, err
	}
	return config, nil
}

func (s *Source) client(ctx context.Context, config *Config, origin string) *client {
	return newClient(ctx, httpClientFor(ctx, s.httpClient), config, origin)
}

// Validate validates the plugin configuration without calling Pulsar.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

// systemTenant and functionsNamespace hold Pulsar's own bookkeeping: the pulsar tenant's system namespace and the functions worker's state topics.
const (
	systemTenant       = "pulsar"
	functionsNamespace = "public/functions"
)

type discovery struct {
	config *Config
	c      *client
	result *pluginsdk.DiscoveryResult
	edges  map[string]bool
	topics map[string]bool
}

// Discover catalogues the cluster's tenants, namespaces, topics, functions and connectors.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	d := &discovery{
		config: config,
		c:      s.client(ctx, config, ""),
		result: &pluginsdk.DiscoveryResult{Assets: []pluginsdk.Asset{}, Lineage: []pluginsdk.LineageEdge{}},
		edges:  map[string]bool{},
		topics: map[string]bool{},
	}

	tenants, err := d.c.listTenants(ctx)
	if err != nil {
		return nil, fmt.Errorf("listing Pulsar tenants: %w", err)
	}
	sort.Strings(tenants)
	for _, want := range config.Tenants {
		if !slices.Contains(tenants, want) {
			log.Warn().Str("tenant", want).Msg("Configured tenant is not in the Pulsar cluster, or the credentials cannot see it")
		}
	}
	for _, tenant := range tenants {
		if !d.wantTenant(tenant) {
			continue
		}
		if err := d.discoverTenant(ctx, tenant); err != nil {
			return nil, err
		}
	}
	log.Info().Int("assets", len(d.result.Assets)).Int("lineage", len(d.result.Lineage)).Msg("Pulsar discovery completed")
	return d.result, nil
}

func (d *discovery) wantTenant(tenant string) bool {
	if len(d.config.Tenants) > 0 {
		return slices.Contains(d.config.Tenants, tenant)
	}
	if len(d.config.Namespaces) > 0 {
		return slices.ContainsFunc(d.config.Namespaces, func(ns string) bool { return strings.HasPrefix(ns, tenant+"/") })
	}
	return d.config.IncludeSystem || tenant != systemTenant
}

func (d *discovery) wantNamespace(ns string) bool {
	if len(d.config.Namespaces) > 0 {
		return slices.Contains(d.config.Namespaces, ns)
	}
	return d.config.IncludeSystem || ns != functionsNamespace
}

func (d *discovery) discoverTenant(ctx context.Context, tenant string) error {
	info, err := d.c.getTenant(ctx, tenant)
	if err != nil {
		return fmt.Errorf("reading Pulsar tenant %s: %w", tenant, err)
	}
	tenantMRN := d.config.AssetMRN(tenantType, provider, tenant)
	d.addAsset(tenantMRN, tenantType, tenant, tenantMetadata(tenant, info), nil, nil)

	namespaces, err := d.c.listNamespaces(ctx, tenant)
	if err != nil {
		return fmt.Errorf("listing the namespaces of Pulsar tenant %s: %w", tenant, err)
	}
	sort.Strings(namespaces)
	for _, full := range namespaces {
		if !d.wantNamespace(full) {
			continue
		}
		ns, err := parseNamespace(full)
		if err != nil {
			return err
		}
		if err := d.discoverNamespace(ctx, tenantMRN, ns); err != nil {
			return err
		}
	}
	return nil
}

func (d *discovery) namespaceMRN(ns namespaceName) string {
	return d.config.AssetMRN(namespaceType, provider, ns.Tenant, ns.Namespace)
}

// topicMRN is the single place a Pulsar topic MRN is built. The cluster is the zone; a partition is named by its partitioned topic.
func (d *discovery) topicMRN(t topicName) string {
	return topicMRN(d.config, t)
}

func topicMRN(config *Config, t topicName) string {
	p := t.parent()
	return config.AssetMRN(topicType, provider, p.Tenant, p.Namespace, p.Local)
}

func (d *discovery) componentMRN(assetType string, ns namespaceName, name string) string {
	return d.config.AssetMRN(assetType, provider, ns.Tenant, ns.Namespace, name)
}

func (d *discovery) discoverNamespace(ctx context.Context, tenantMRN string, ns namespaceName) error {
	policies, err := d.c.getPolicies(ctx, ns)
	if err != nil {
		return fmt.Errorf("reading the policies of Pulsar namespace %s: %w", ns, err)
	}
	nsMRN := d.namespaceMRN(ns)
	d.addAsset(nsMRN, namespaceType, ns.Namespace, namespaceMetadata(ns, policies), nil, nil)
	d.link(tenantMRN, nsMRN, "CONTAINS")

	if err := d.discoverTopics(ctx, nsMRN, ns); err != nil {
		return err
	}
	if d.config.IncludeFunctions {
		return d.discoverComponents(ctx, ns)
	}
	return nil
}

// discoverTopics catalogues a namespace's persistent topics, partitioned or not, and its partitioned non-persistent topics. A non-persistent topic that is not partitioned exists only while clients use it, so it is left out.
func (d *discovery) discoverTopics(ctx context.Context, nsMRN string, ns namespaceName) error {
	partitioned := map[string]topicName{}
	for _, persistence := range []string{persistent, nonPersistent} {
		names, err := d.c.listPartitionedTopics(ctx, persistence, ns)
		if err != nil {
			return fmt.Errorf("listing the partitioned %s topics of Pulsar namespace %s: %w", persistence, ns, err)
		}
		for _, name := range names {
			t, err := parseTopic(name)
			if err != nil {
				return err
			}
			partitioned[t.String()] = t
		}
	}
	plain, err := d.c.listTopics(ctx, persistent, ns)
	if err != nil {
		return fmt.Errorf("listing the topics of Pulsar namespace %s: %w", ns, err)
	}

	var topics []topicName
	seen := map[string]bool{}
	for _, t := range partitioned {
		topics = append(topics, t)
		seen[t.String()] = true
	}
	for _, name := range plain {
		t, err := parseTopic(name)
		if err != nil {
			return err
		}
		// A partition is listed on its own as <topic>-partition-<n>; its partitioned topic stands for it.
		if _, ok := partitioned[t.parent().String()]; ok && t.parent() != t {
			continue
		}
		if !seen[t.String()] {
			topics = append(topics, t)
			seen[t.String()] = true
		}
	}
	sort.Slice(topics, func(i, j int) bool { return topics[i].String() < topics[j].String() })

	for _, t := range topics {
		if !d.config.IncludeSystem && strings.HasPrefix(t.Local, "__") {
			continue
		}
		_, isPartitioned := partitioned[t.String()]
		if err := d.discoverTopic(ctx, nsMRN, t, isPartitioned); err != nil {
			return err
		}
	}
	return nil
}

func (d *discovery) discoverTopic(ctx context.Context, nsMRN string, t topicName, isPartitioned bool) error {
	topicMRN := d.topicMRN(t)
	if d.topics[topicMRN] {
		// A persistent and a non-persistent topic of one name share an asset; the persistent one, listed first, describes it.
		log.Warn().Str("topic", t.String()).Msg("A persistent topic of the same name is already catalogued; this one is skipped")
		return nil
	}
	d.topics[topicMRN] = true

	metadata := map[string]any{
		"topic_name":  t.String(),
		"persistence": t.Persistence,
		"partitions":  0,
	}
	if isPartitioned {
		n, err := d.c.getPartitions(ctx, t)
		if err != nil {
			return fmt.Errorf("reading the partitions of Pulsar topic %s: %w", t, err)
		}
		metadata["partitions"] = n
	}
	if d.config.IncludeSubscriptions && t.Persistence == persistent {
		subs, err := d.c.listSubscriptions(ctx, t)
		if err != nil {
			return fmt.Errorf("listing the subscriptions of Pulsar topic %s: %w", t, err)
		}
		sort.Strings(subs)
		metadata["subscriptions"] = nonNil(subs)
	}

	var schema *schemaInfo
	if d.config.IncludeSchemas {
		var err error
		schema, err = d.c.getSchema(ctx, t)
		if err != nil {
			return fmt.Errorf("reading the schema of Pulsar topic %s: %w", t, err)
		}
		if schema != nil {
			metadata["schema_type"] = schema.Type
			metadata["schema_version"] = schema.Version
		}
	}

	rawSchema := map[string]string{}
	if schema != nil && schema.Data != "" {
		rawSchema["value"] = schema.Data
	}
	d.addAsset(topicMRN, topicType, t.Local, metadata, rawSchema, schemaColumns(schema))
	d.link(nsMRN, topicMRN, "CONTAINS")
	return nil
}

// discoverComponents catalogues a namespace's functions, sources and sinks. A cluster with no functions worker answers 404, or 409 naming the worker, and has none.
func (d *discovery) discoverComponents(ctx context.Context, ns namespaceName) error {
	for _, kind := range []string{componentFunction, componentSource, componentSink} {
		names, err := d.c.listComponents(ctx, kind, ns)
		if err != nil {
			if noFunctionsWorker(err) {
				log.Info().Str("namespace", ns.String()).Msg("The Pulsar cluster has no functions worker; functions and connectors are not catalogued")
				return nil
			}
			return fmt.Errorf("listing the %ss of Pulsar namespace %s: %w", kind, ns, err)
		}
		sort.Strings(names)
		for _, name := range names {
			var err error
			switch kind {
			case componentFunction:
				err = d.discoverFunction(ctx, ns, name)
			case componentSource:
				err = d.discoverSource(ctx, ns, name)
			case componentSink:
				err = d.discoverSink(ctx, ns, name)
			}
			if err != nil {
				return err
			}
		}
	}
	return nil
}

func noFunctionsWorker(err error) bool {
	var ae *apiError
	if !errors.As(err, &ae) {
		return false
	}
	return ae.Status == http.StatusNotFound && ae.Reason == "" ||
		(ae.Status == http.StatusConflict || ae.Status == http.StatusServiceUnavailable) && strings.Contains(strings.ToLower(ae.Reason), "worker")
}

func (d *discovery) discoverFunction(ctx context.Context, ns namespaceName, name string) error {
	fn, err := d.c.getFunction(ctx, ns, name)
	if err != nil {
		return fmt.Errorf("reading Pulsar function %s/%s: %w", ns, name, err)
	}
	inputs, pattern := inputTopics(fn.Inputs, fn.InputSpecs, fn.TopicsPattern)
	fnMRN := d.componentMRN(functionType, ns, name)
	metadata := map[string]any{
		"namespace":   ns.String(),
		"parallelism": fn.Parallelism,
		"inputs":      topicStrings(inputs),
	}
	setString(metadata, "runtime", fn.Runtime)
	setString(metadata, "class_name", fn.ClassName)
	setString(metadata, "package", packageURL(firstNonEmpty(fn.Jar, fn.Py, fn.Go)))
	setString(metadata, "processing_guarantees", fn.ProcessingGuarantees)
	setString(metadata, "topics_pattern", pattern)
	setString(metadata, "output", fn.Output)
	setString(metadata, "log_topic", fn.LogTopic)
	setString(metadata, "subscription_name", fn.SubName)
	if cfg := safeConfig(fn.UserConfig); len(cfg) > 0 {
		metadata["user_config"] = cfg
	}
	d.addAsset(fnMRN, functionType, name, metadata, nil, nil)

	for _, t := range inputs {
		d.link(d.topicMRN(t), fnMRN, "FEEDS")
	}
	if fn.Output != "" {
		if t, err := parseTopic(fn.Output); err == nil {
			d.link(fnMRN, d.topicMRN(t), "PRODUCES")
		}
	}
	return nil
}

func (d *discovery) discoverSource(ctx context.Context, ns namespaceName, name string) error {
	src, err := d.c.getSource(ctx, ns, name)
	if err != nil {
		return fmt.Errorf("reading Pulsar source %s/%s: %w", ns, name, err)
	}
	srcMRN := d.componentMRN(connectorType, ns, name)
	metadata := connectorMetadata(componentSource, ns, src.Archive, src.ClassName, src.Parallelism, src.ProcessingGuarantees, src.Configs)
	setString(metadata, "topic", src.TopicName)
	d.addAsset(srcMRN, connectorType, name, metadata, nil, nil)

	for _, ds := range connectorDatasets(componentSource, src.Archive, src.ClassName, src.Configs, nil) {
		d.link(ds.MRN(), srcMRN, "FEEDS")
	}
	if src.TopicName != "" {
		if t, err := parseTopic(src.TopicName); err == nil {
			d.link(srcMRN, d.topicMRN(t), "PRODUCES")
		}
	}
	return nil
}

func (d *discovery) discoverSink(ctx context.Context, ns namespaceName, name string) error {
	sink, err := d.c.getSink(ctx, ns, name)
	if err != nil {
		return fmt.Errorf("reading Pulsar sink %s/%s: %w", ns, name, err)
	}
	inputs, pattern := inputTopics(sink.Inputs, sink.InputSpecs, sink.TopicsPattern)
	sinkMRN := d.componentMRN(connectorType, ns, name)
	metadata := connectorMetadata(componentSink, ns, sink.Archive, sink.ClassName, sink.Parallelism, sink.ProcessingGuarantees, sink.Configs)
	metadata["inputs"] = topicStrings(inputs)
	setString(metadata, "topics_pattern", pattern)
	setString(metadata, "subscription_name", sink.SourceSubscription)
	d.addAsset(sinkMRN, connectorType, name, metadata, nil, nil)

	for _, t := range inputs {
		d.link(d.topicMRN(t), sinkMRN, "FEEDS")
	}
	for _, ds := range connectorDatasets(componentSink, sink.Archive, sink.ClassName, sink.Configs, inputs) {
		d.link(sinkMRN, ds.MRN(), "PRODUCES")
	}
	return nil
}

func connectorMetadata(kind string, ns namespaceName, archive, className string, parallelism int, guarantees string, configs map[string]any) map[string]any {
	m := map[string]any{
		"connector_kind": kind,
		"namespace":      ns.String(),
		"parallelism":    parallelism,
	}
	setString(m, "archive", packageURL(archive))
	setString(m, "class_name", className)
	setString(m, "processing_guarantees", guarantees)
	if cfg := safeConfig(configs); len(cfg) > 0 {
		m["configs"] = cfg
	}
	return m
}

// inputTopics returns the topics a function or sink reads, named in its inputs or as keys of its input specs, and the regular expression it subscribes by, if any. Pattern inputs name no single topic, so they draw no lineage.
func inputTopics(inputs []string, specs map[string]consumerSpec, topicsPattern string) ([]topicName, string) {
	names := map[string]topicName{}
	patterns := []string{}
	if topicsPattern != "" {
		patterns = append(patterns, topicsPattern)
	}
	add := func(raw string) {
		t, err := parseTopic(raw)
		if err != nil {
			log.Debug().Str("input", raw).Msg("Input is not a topic name")
			return
		}
		names[t.parent().String()] = t.parent()
	}
	for _, in := range inputs {
		add(in)
	}
	for _, key := range sortedKeys(specs) {
		if specs[key].RegexPattern {
			if !slices.Contains(patterns, key) {
				patterns = append(patterns, key)
			}
			continue
		}
		add(key)
	}
	out := make([]topicName, 0, len(names))
	for _, key := range sortedKeys(names) {
		out = append(out, names[key])
	}
	return out, strings.Join(patterns, ",")
}

func topicStrings(topics []topicName) []string {
	out := make([]string, 0, len(topics))
	for _, t := range topics {
		out = append(out, t.String())
	}
	return out
}

// secretWords mark a config key whose value may be a credential.
var secretWords = []string{"password", "passwd", "secret", "token", "credential", "key", "auth", "jaas", "sasl", "private", "certificate", "uri", "url", "connection"}

// urlKeys may name a host the connector reaches, which lineage needs, but may also carry a password, so only their host is kept.
var urlKeys = map[string]bool{"jdbcUrl": true, "elasticSearchUrl": true, "mongoUri": true, "serviceUrl": true}

// safeConfig keeps the scalar settings of a user or connector config whose key does not suggest a credential. Pulsar keeps real secrets in a separate secrets map, which the plugin never reads, but configs often hold passwords too.
func safeConfig(cfg map[string]any) map[string]any {
	out := map[string]any{}
	for key, value := range cfg {
		if urlKeys[key] {
			if s, ok := value.(string); ok {
				if stripped := stripCredentials(s); stripped != "" {
					out[key] = stripped
				}
			}
			continue
		}
		lower := strings.ToLower(key)
		if slices.ContainsFunc(secretWords, func(w string) bool { return strings.Contains(lower, w) }) {
			continue
		}
		switch value.(type) {
		case string, bool, float64, int, int64:
			out[key] = value
		}
	}
	return out
}

// stripCredentials removes user information and query parameters from a URL, returning "" for anything that does not parse as one.
func stripCredentials(raw string) string {
	prefix := ""
	if rest, ok := strings.CutPrefix(raw, "jdbc:"); ok {
		prefix, raw = "jdbc:", rest
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" {
		return ""
	}
	u.User = nil
	u.RawQuery = ""
	u.Fragment = ""
	return prefix + u.String()
}

// packageURL is a function or connector package location without credentials: builtin://, function:// and file names stay as they are, and http URLs lose their user information and query.
func packageURL(raw string) string {
	if strings.HasPrefix(raw, "http://") || strings.HasPrefix(raw, "https://") {
		return stripCredentials(raw)
	}
	return raw
}

func tenantMetadata(tenant string, info *tenantInfo) map[string]any {
	admins := nonNil(slices.Clone(info.AdminRoles))
	clusters := nonNil(slices.Clone(info.AllowedClusters))
	sort.Strings(admins)
	sort.Strings(clusters)
	return map[string]any{"tenant": tenant, "admin_roles": admins, "allowed_clusters": clusters}
}

func namespaceMetadata(ns namespaceName, p *namespacePolicies) map[string]any {
	clusters := nonNil(slices.Clone(p.ReplicationClusters))
	sort.Strings(clusters)
	m := map[string]any{
		"namespace":                  ns.String(),
		"replication_clusters":       clusters,
		"encryption_required":        p.EncryptionRequired,
		"schema_validation_enforced": p.SchemaValidationEnforced,
	}
	if p.RetentionPolicies != nil {
		m["retention_time_minutes"] = p.RetentionPolicies.RetentionTimeInMinutes
		m["retention_size_mb"] = p.RetentionPolicies.RetentionSizeInMB
	}
	if p.MessageTTLInSeconds != nil {
		m["message_ttl_seconds"] = *p.MessageTTLInSeconds
	}
	if q, ok := p.BacklogQuotaMap["destination_storage"]; ok {
		m["backlog_quota_limit_bytes"] = q.LimitSize
		m["backlog_quota_limit_seconds"] = q.LimitTime
		setString(m, "backlog_quota_policy", q.Policy)
	}
	setString(m, "schema_compatibility_strategy", p.SchemaCompatibilityStrategy)
	if p.IsAllowAutoUpdateSchema != nil {
		m["allow_auto_update_schema"] = *p.IsAllowAutoUpdateSchema
	}
	if p.DeduplicationEnabled != nil {
		m["deduplication_enabled"] = *p.DeduplicationEnabled
	}
	return m
}

func (d *discovery) addAsset(mrnValue, assetType, name string, metadata map[string]any, rawSchema map[string]string, columns []column) {
	asset := pluginsdk.Asset{
		MRN:       &mrnValue,
		Name:      &name,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Tags:      pluginsdk.InterpolateTags(d.config.Tags, metadata),
	}
	if len(rawSchema) > 0 {
		asset.Schema = rawSchema
	}
	if len(columns) > 0 {
		if err := pluginsdk.SetColumns(&asset, columns); err != nil {
			// Only strings and bools go in.
			panic(fmt.Sprintf("encoding columns: %v", err))
		}
	}
	d.result.Assets = append(d.result.Assets, asset)
}

// link records an edge once.
func (d *discovery) link(source, target, edgeType string) {
	if source == "" || target == "" || source == target {
		return
	}
	key := source + "|" + target + "|" + edgeType
	if d.edges[key] {
		return
	}
	d.edges[key] = true
	d.result.Lineage = append(d.result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: edgeType})
}

func setString(m map[string]any, key, value string) {
	if value != "" {
		m[key] = value
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
