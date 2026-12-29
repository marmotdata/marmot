// Package servicenow catalogues the CMDB of a ServiceNow instance: business applications, application services, service offerings, database instances and catalogs, servers and clusters, with CMDB relationships as lineage, assignment groups as owners and published knowledge articles as documents. Its tools read incidents and change requests and change incidents on the CIs a runner allows, and its trigger reports high-priority incidents on watched CIs.
package servicenow

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	provider = "ServiceNow"

	businessAppType     = "Business Application"
	appServiceType      = "Application Service"
	offeringType        = "Service Offering"
	dbInstanceType      = "Database Instance"
	dbCatalogType       = "Database Catalog"
	serverType          = "Server"
	clusterType         = "Cluster"
	documentType        = "Document"
	retiredInstallState = "7"
	// maxExcerpt bounds the part of a knowledge article's body kept as its description.
	maxExcerpt = 500
	// relChunk is how many CIs one relationship read names, keeping the URL well inside what instances accept.
	relChunk = 100
)

// sysIDPattern is the shape of a ServiceNow sys_id: 32 lower-case hex characters.
var sysIDPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)

// Config for the ServiceNow plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	InstanceURL string `json:"instance_url" label:"Instance URL" description:"Address of the ServiceNow instance, such as https://example.service-now.com." validate:"required"`
	Username    string `json:"username,omitempty" label:"Username" description:"User to sign in as with basic authentication. Leave empty to sign in with an OAuth client. Everyone who can view assets in Marmot can see what is read with it, so use an account that sees only what everyone may."`
	Password    string `json:"password,omitempty" label:"Password" description:"Password of the user." sensitive:"true"`

	ClientID     string `json:"client_id,omitempty" group:"Authentication" label:"OAuth client ID" description:"Client ID of an OAuth application registered in the instance with the client credentials grant, used in place of a username and password. Everyone who can view assets in Marmot can see what is read with it, so use an account that sees only what everyone may."`
	ClientSecret string `json:"client_secret,omitempty" group:"Authentication" label:"OAuth client secret" description:"Client secret of the OAuth application." sensitive:"true"`

	IncludeBusinessApplications bool     `json:"include_business_applications" group:"Discovery" label:"Business applications" description:"Catalog business applications, from cmdb_ci_business_app." default:"true"`
	IncludeApplicationServices  bool     `json:"include_application_services" group:"Discovery" label:"Application services" description:"Catalog application services, from cmdb_ci_service_auto and the classes under it." default:"true"`
	IncludeServiceOfferings     bool     `json:"include_service_offerings" group:"Discovery" label:"Service offerings" description:"Catalog service offerings, from service_offering, each under the service it offers." default:"true"`
	IncludeDatabases            bool     `json:"include_databases" group:"Discovery" label:"Databases" description:"Catalog database instances and the databases they contain, from cmdb_ci_db_instance and cmdb_ci_db_catalog." default:"true"`
	IncludeServers              bool     `json:"include_servers" group:"Discovery" label:"Servers" description:"Catalog servers, from cmdb_ci_server." default:"true"`
	IncludeClusters             bool     `json:"include_clusters" group:"Discovery" label:"Clusters" description:"Catalog clusters, from cmdb_ci_cluster." default:"true"`
	IncludeRelationships        bool     `json:"include_relationships" group:"Discovery" label:"Relationships" description:"Read CMDB relationships from cmdb_rel_ci as lineage. A relationship is sent only when both CIs are in the run." default:"true"`
	IncludeDatabaseLineage      bool     `json:"include_database_lineage" group:"Discovery" label:"Database lineage" description:"Link database CIs to the databases other pipelines catalog, when the CMDB names the server and the database." default:"true"`
	IncludeRetired              bool     `json:"include_retired" group:"Discovery" label:"Retired CIs" description:"Catalog CIs whose install status is Retired." default:"false"`
	IncludeKnowledge            bool     `json:"include_knowledge" group:"Discovery" label:"Knowledge articles" description:"Catalog published, active knowledge articles as documents, each described by the first 500 bytes of its body as plain text." default:"true"`
	KnowledgeBases              []string `json:"knowledge_bases,omitempty" group:"Discovery" label:"Knowledge bases" description:"sys_ids of the knowledge bases to read articles from. Empty reads every knowledge base the user can see."`
	CIQuery                     string   `json:"ci_query,omitempty" group:"Advanced" label:"CI filter" description:"Encoded query added to every CI read, such as operational_status=1, to narrow what is catalogued."`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on the changes tools may make. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// Example configuration for the plugin
var _ = `
instance_url: "https://example.service-now.com"
username: "marmot.integration"
password: "${SERVICENOW_PASSWORD}"
tags:
  - "servicenow"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "servicenow",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "ServiceNow",
		Description:   "Discover business applications, services, databases, servers, clusters and knowledge articles from the ServiceNow CMDB, with CI relationships as lineage",
		Icon:          "servicenow",
		Category:      "communication",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(BusinessApplicationFields{}, businessAppType, "ServiceNow business application metadata fields"),
			pluginsdk.AssetSchemaOf(ApplicationServiceFields{}, appServiceType, "ServiceNow application service metadata fields"),
			pluginsdk.AssetSchemaOf(ServiceOfferingFields{}, offeringType, "ServiceNow service offering metadata fields"),
			pluginsdk.AssetSchemaOf(DatabaseFields{}, dbInstanceType, "ServiceNow database instance metadata fields"),
			pluginsdk.AssetSchemaOf(DatabaseFields{}, dbCatalogType, "ServiceNow database catalog metadata fields"),
			pluginsdk.AssetSchemaOf(ServerFields{}, serverType, "ServiceNow server metadata fields"),
			pluginsdk.AssetSchemaOf(CIFields{}, clusterType, "ServiceNow cluster metadata fields"),
			pluginsdk.AssetSchemaOf(DocumentFields{}, documentType, "ServiceNow knowledge article metadata fields"),
		},
	}
}

// Source implements the ServiceNow plugin.
type Source struct {
	// now is the clock; nil is the real one. Tests set it.
	now func() time.Time
	// httpClient, when set, replaces the SDK's client, for tests against a TLS fake.
	httpClient *http.Client
	// sleep, when set, replaces waiting between retries. Tests set it.
	sleep func(context.Context, time.Duration) error
}

var _ pluginsdk.Source = (*Source)(nil)

func (s *Source) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// loadConfig decodes, defaults and checks a raw config without calling ServiceNow. Discovery, tools and triggers share it, since the host starts a fresh process for each call.
func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, *url.URL, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	// These default to true, which a bool's zero value cannot say, so an absent key is what turns each on.
	for key, field := range map[string]*bool{
		"include_business_applications": &config.IncludeBusinessApplications,
		"include_application_services":  &config.IncludeApplicationServices,
		"include_service_offerings":     &config.IncludeServiceOfferings,
		"include_databases":             &config.IncludeDatabases,
		"include_servers":               &config.IncludeServers,
		"include_clusters":              &config.IncludeClusters,
		"include_relationships":         &config.IncludeRelationships,
		"include_database_lineage":      &config.IncludeDatabaseLineage,
		"include_knowledge":             &config.IncludeKnowledge,
	} {
		if _, ok := rawConfig[key]; !ok {
			*field = true
		}
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, nil, err
	}
	base, err := parseInstanceURL(config.InstanceURL)
	if err != nil {
		return nil, nil, err
	}
	if _, err := config.credentials(); err != nil {
		return nil, nil, err
	}
	for _, id := range config.KnowledgeBases {
		if !sysIDPattern.MatchString(id) {
			return nil, nil, fmt.Errorf("knowledge_bases: %q is not a sys_id", id)
		}
	}
	if strings.ContainsAny(config.CIQuery, "\r\n") {
		return nil, nil, errors.New("ci_query: an encoded query is one line")
	}
	if err := config.Tools.Validate(); err != nil {
		return nil, nil, err
	}
	return config, base, nil
}

// parseInstanceURL accepts only the HTTPS address of an instance, so a credential is never sent in the clear or to a path the plugin did not choose.
func parseInstanceURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(raw), "/"))
	if err != nil || u.Scheme != "https" || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
		return nil, fmt.Errorf("instance_url: %q is not the HTTPS address of an instance, such as https://example.service-now.com", raw)
	}
	return &url.URL{Scheme: "https", Host: strings.ToLower(u.Host)}, nil
}

// credentials returns how to sign in: an OAuth client when one is set, else a username and password.
func (c *Config) credentials() (credentials, error) {
	switch {
	case c.ClientID != "" || c.ClientSecret != "":
		if c.ClientID == "" || c.ClientSecret == "" {
			return credentials{}, errors.New("set both client_id and client_secret to sign in with an OAuth client")
		}
		if c.Username != "" || c.Password != "" {
			return credentials{}, errors.New("set either a username and password or an OAuth client, not both")
		}
		return credentials{clientID: c.ClientID, clientSecret: c.ClientSecret}, nil
	case c.Username != "" && c.Password != "":
		return credentials{username: c.Username, password: c.Password}, nil
	}
	return credentials{}, errors.New("no ServiceNow credentials: set a username and password, or an OAuth client ID and secret")
}

func (s *Source) newAPIClient(ctx context.Context, config *Config, base *url.URL, userAgent string) (*client, error) {
	creds, err := config.credentials()
	if err != nil {
		return nil, err
	}
	c := newClient(ctx, base, creds, userAgent)
	if s.httpClient != nil {
		h := *s.httpClient
		h.Timeout = requestTimeout
		h.CheckRedirect = c.http.CheckRedirect
		c.http = &h
	}
	if s.sleep != nil {
		c.sleep = s.sleep
	}
	return c, nil
}

// Validate validates the plugin configuration without calling ServiceNow.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

// ciKind is one kind of CI the plugin reads: its table, the asset type it becomes and the fields beyond the common ones.
type ciKind struct {
	table     string
	assetType string
	fields    []string
	// metadata adds the kind's own fields.
	metadata func(r row, m map[string]any)
}

var commonFields = []string{"sys_id", "name", "short_description", "sys_class_name", "support_group.name", "managed_by_group.name"}

func hostFields(r row, m map[string]any) {
	putIf(m, "fqdn", strings.ToLower(r.s("fqdn")))
	putIf(m, "ip_address", r.s("ip_address"))
}

func (c *Config) kinds() []ciKind {
	var kinds []ciKind
	if c.IncludeBusinessApplications {
		kinds = append(kinds, ciKind{table: "cmdb_ci_business_app", assetType: businessAppType, fields: []string{"number", "business_criticality", "architecture_type"}, metadata: func(r row, m map[string]any) {
			putIf(m, "number", r.s("number"))
			putIf(m, "business_criticality", r.s("business_criticality"))
			putIf(m, "architecture_type", r.s("architecture_type"))
		}})
	}
	if c.IncludeApplicationServices {
		// The field is spelt busines_criticality on service classes.
		kinds = append(kinds, ciKind{table: "cmdb_ci_service_auto", assetType: appServiceType, fields: []string{"busines_criticality", "environment", "version"}, metadata: func(r row, m map[string]any) {
			putIf(m, "business_criticality", r.s("busines_criticality"))
			putIf(m, "environment", r.s("environment"))
			putIf(m, "version", r.s("version"))
		}})
	}
	if c.IncludeServiceOfferings {
		kinds = append(kinds, ciKind{table: "service_offering", assetType: offeringType, fields: []string{"number", "parent", "parent.name", "busines_criticality"}, metadata: func(r row, m map[string]any) {
			putIf(m, "number", r.s("number"))
			putIf(m, "parent_service", r.s("parent.name"))
			putIf(m, "business_criticality", r.s("busines_criticality"))
		}})
	}
	if c.IncludeDatabases {
		dbFields := []string{"version", "tcp_port", "fqdn", "ip_address"}
		dbMeta := func(r row, m map[string]any) {
			putIf(m, "version", r.s("version"))
			putIf(m, "tcp_port", r.s("tcp_port"))
			hostFields(r, m)
		}
		kinds = append(kinds,
			ciKind{table: "cmdb_ci_db_instance", assetType: dbInstanceType, fields: dbFields, metadata: dbMeta},
			ciKind{table: "cmdb_ci_db_catalog", assetType: dbCatalogType, fields: dbFields, metadata: dbMeta},
		)
	}
	if c.IncludeServers {
		kinds = append(kinds, ciKind{table: "cmdb_ci_server", assetType: serverType, fields: []string{"os", "os_version", "fqdn", "ip_address"}, metadata: func(r row, m map[string]any) {
			putIf(m, "os", r.s("os"))
			putIf(m, "os_version", r.s("os_version"))
			hostFields(r, m)
		}})
	}
	if c.IncludeClusters {
		kinds = append(kinds, ciKind{table: "cmdb_ci_cluster", assetType: clusterType, metadata: func(row, map[string]any) {}})
	}
	return kinds
}

// ciQuery is the encoded query of every CI read: retired CIs left out unless asked for, the user's own filter, and a stable order so pages never shift.
func (c *Config) ciQuery() string {
	var parts []string
	if !c.IncludeRetired {
		parts = append(parts, "install_status!="+retiredInstallState)
	}
	if q := strings.TrimSpace(c.CIQuery); q != "" {
		parts = append(parts, q)
	}
	parts = append(parts, "ORDERBYsys_id")
	return strings.Join(parts, "^")
}

// Discover catalogues the CMDB. Any read that fails fails the run, so a denied or broken call never sends CIs with fields missing or reads as their removal.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, base, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c, err := s.newAPIClient(ctx, config, base, "marmot-plugin-servicenow")
	if err != nil {
		return nil, err
	}
	b := newBuilder(config, base)

	for _, k := range config.kinds() {
		fields := append(slices.Clone(commonFields), k.fields...)
		err := c.list(ctx, k.table, tableQuery(config.ciQuery(), fields), func(r row) error {
			b.addCI(k, r)
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("listing ServiceNow %s: %w", k.table, err)
		}
	}
	b.linkOfferings()

	if config.IncludeRelationships && len(b.ciOrder) > 0 {
		if err := b.readRelationships(ctx, c); err != nil {
			return nil, fmt.Errorf("listing ServiceNow CI relationships: %w", err)
		}
		if config.IncludeDatabaseLineage {
			b.linkDatabases()
		}
	}

	if config.IncludeKnowledge {
		query := "workflow_state=published^active=true"
		if len(config.KnowledgeBases) > 0 {
			query += "^kb_knowledge_baseIN" + strings.Join(config.KnowledgeBases, ",")
		}
		query += "^ORDERBYsys_id"
		fields := []string{"sys_id", "number", "short_description", "text", "kb_knowledge_base", "kb_knowledge_base.title", "kb_category.label", "cmdb_ci.name"}
		if err := c.list(ctx, "kb_knowledge", tableQuery(query, fields), func(r row) error {
			b.addArticle(r)
			return nil
		}); err != nil {
			return nil, fmt.Errorf("listing ServiceNow knowledge articles: %w", err)
		}
	}

	log.Info().
		Int("assets", len(b.result.Assets)).
		Int("lineage", len(b.result.Lineage)).
		Msg("ServiceNow discovery completed")
	return b.result, nil
}

// ci is what the builder keeps of a catalogued CI for relationships and database lineage.
type ci struct {
	mrn    string
	class  string
	name   string
	host   string
	port   string
	parent string
}

// builder turns what was read into assets and edges.
type builder struct {
	config *Config
	base   *url.URL
	result *pluginsdk.DiscoveryResult
	cis    map[string]*ci
	// ciOrder keeps CIs in the order read, so relationship reads are the same on every run.
	ciOrder []string
	// containers maps a database catalog CI to the instances that contain it.
	containers map[string][]string
	seen       map[string]bool
	edges      map[string]bool
}

func newBuilder(config *Config, base *url.URL) *builder {
	return &builder{
		config:     config,
		base:       base,
		result:     &pluginsdk.DiscoveryResult{},
		cis:        map[string]*ci{},
		containers: map[string][]string{},
		seen:       map[string]bool{},
		edges:      map[string]bool{},
	}
}

// recordURL is the record's form in the instance.
func (b *builder) recordURL(table, sysID string) string {
	u := *b.base
	u.Path = "/" + table + ".do"
	u.RawQuery = url.Values{"sys_id": {sysID}}.Encode()
	return u.String()
}

func (b *builder) addCI(k ciKind, r row) {
	id := r.s("sys_id")
	if !sysIDPattern.MatchString(id) || b.cis[id] != nil {
		return
	}
	class := r.s("sys_class_name")
	if class == "" {
		class = k.table
	}
	assetType := k.assetType
	// A database class is told apart by what it is, whichever table returned it: some catalog classes extend the instance table.
	if assetType == dbInstanceType || assetType == dbCatalogType {
		assetType = dbInstanceType
		if isCatalogClass(class) {
			assetType = dbCatalogType
		}
	}
	name := r.s("name")
	if name == "" {
		name = id
	}
	mrn := b.config.AssetMRN(assetType, provider, id)
	link := b.recordURL(class, id)
	metadata := map[string]any{"sys_id": id, "class": class, "url": link}
	k.metadata(r, metadata)
	b.groups(metadata, r)
	b.cis[id] = &ci{mrn: mrn, class: class, name: name, host: firstNonEmpty(strings.ToLower(r.s("fqdn")), r.s("ip_address")), port: r.s("tcp_port"), parent: r.s("parent")}
	b.ciOrder = append(b.ciOrder, id)
	b.add(assetType, name, mrn, r.s("short_description"), link, metadata)
}

// groups records a CI's support and managing groups, ServiceNow's assignment groups, as its owners.
func (b *builder) groups(m map[string]any, r row) {
	support, managed := r.s("support_group.name"), r.s("managed_by_group.name")
	putIf(m, "support_group", support)
	putIf(m, "managed_by_group", managed)
	var owners []string
	for _, g := range []string{support, managed} {
		if g != "" && !slices.Contains(owners, g) {
			owners = append(owners, g)
		}
	}
	if len(owners) > 0 {
		m["owner"] = owners[0]
		m["owners"] = owners
	}
}

// linkOfferings hangs each service offering under the service it offers, when that service is catalogued.
func (b *builder) linkOfferings() {
	for _, id := range b.ciOrder {
		c := b.cis[id]
		if p, ok := b.cis[c.parent]; ok && c.parent != "" {
			b.edge(p.mrn, c.mrn, "CONTAINS")
		}
	}
}

// relMapping is how one CMDB relationship type becomes an edge: its edge type and whether the edge runs from the relationship's child to its parent.
type relMapping struct {
	edge          string
	childToParent bool
}

// relTypes maps CMDB relationship types, named "parent descriptor::child descriptor", to lineage. Dependencies point from what is depended on to what depends on it, and hosting from the host to what runs on it, so impact follows the edges. Types not listed are not sent.
var relTypes = map[string]relMapping{
	"Depends on::Used by":               {edge: "DEPENDS_ON", childToParent: true},
	"Uses::Used by":                     {edge: "DEPENDS_ON", childToParent: true},
	"Connects to::Connected by":         {edge: "DEPENDS_ON", childToParent: true},
	"Runs on::Runs":                     {edge: "CONTAINS", childToParent: true},
	"Hosted on::Hosts":                  {edge: "CONTAINS", childToParent: true},
	"Contains::Contained by":            {edge: "CONTAINS"},
	"Members::Member of":                {edge: "CONTAINS"},
	"Sends data to::Receives data from": {edge: "FEEDS"},
}

// readRelationships reads the relationships whose parent is a catalogued CI, a chunk of parents at a time, and sends those whose child is catalogued too, so a CI outside the run never becomes a dangling edge.
func (b *builder) readRelationships(ctx context.Context, c *client) error {
	fields := []string{"sys_id", "parent", "child", "type.name"}
	for start := 0; start < len(b.ciOrder); start += relChunk {
		chunk := b.ciOrder[start:min(start+relChunk, len(b.ciOrder))]
		query := "parentIN" + strings.Join(chunk, ",") + "^ORDERBYsys_id"
		err := c.list(ctx, "cmdb_rel_ci", tableQuery(query, fields), func(r row) error {
			parent, ok1 := b.cis[r.s("parent")]
			child, ok2 := b.cis[r.s("child")]
			m, ok3 := relTypes[r.s("type.name")]
			if !ok1 || !ok2 || !ok3 {
				return nil
			}
			if r.s("type.name") == "Contains::Contained by" && isCatalogClass(child.class) {
				b.containers[r.s("child")] = append(b.containers[r.s("child")], r.s("parent"))
			}
			if m.childToParent {
				b.edge(child.mrn, parent.mrn, m.edge)
			} else {
				b.edge(parent.mrn, child.mrn, m.edge)
			}
			return nil
		})
		if err != nil {
			return err
		}
	}
	return nil
}

// linkDatabases links each database catalog CI to the database another plugin catalogues, when exactly one instance contains it and that instance names its server.
func (b *builder) linkDatabases() {
	for _, id := range b.ciOrder {
		cat := b.cis[id]
		instances := b.containers[id]
		if len(instances) != 1 {
			continue
		}
		inst := b.cis[instances[0]]
		if target, ok := databaseMRN(cat.class, cat.name, inst.class, inst.host, inst.port); ok {
			b.edge(target, cat.mrn, "DEPENDS_ON")
		}
	}
}

var (
	dropElements = regexp.MustCompile(`(?is)<(script|style)\b.*?</(script|style)\s*>`)
	tags         = regexp.MustCompile(`(?s)<[^>]*>`)
)

// excerpt turns an article's HTML body into plain text, capped at maxExcerpt bytes on a word boundary.
func excerpt(body string) string {
	text := dropElements.ReplaceAllString(body, " ")
	text = tags.ReplaceAllString(text, " ")
	text = oneLine(html.UnescapeString(text))
	if len(text) <= maxExcerpt {
		return text
	}
	cut := capText(text, maxExcerpt)
	if i := strings.LastIndex(cut, " "); i > maxExcerpt/2 {
		cut = cut[:i]
	}
	return cut + "…"
}

func (b *builder) addArticle(r row) {
	id := r.s("sys_id")
	if !sysIDPattern.MatchString(id) {
		return
	}
	number := r.s("number")
	name := r.s("short_description")
	if name == "" {
		name = firstNonEmpty(number, id)
	}
	mrn := b.config.AssetMRN(documentType, provider, id)
	u := *b.base
	u.Path = "/kb_view.do"
	u.RawQuery = url.Values{"sysparm_article": {number}}.Encode()
	link := u.String()
	if number == "" {
		link = b.recordURL("kb_knowledge", id)
	}
	metadata := map[string]any{"sys_id": id, "url": link}
	putIf(metadata, "number", number)
	putIf(metadata, "knowledge_base", r.s("kb_knowledge_base.title"))
	putIf(metadata, "knowledge_base_id", r.s("kb_knowledge_base"))
	putIf(metadata, "category", r.s("kb_category.label"))
	putIf(metadata, "configuration_item", r.s("cmdb_ci.name"))
	b.add(documentType, name, mrn, excerpt(r.raw("text")), link, metadata)
}

func (b *builder) edge(source, target, kind string) {
	key := source + " " + kind + " " + target
	if source == target || b.edges[key] {
		return
	}
	b.edges[key] = true
	b.result.Lineage = append(b.result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: kind})
}

func (b *builder) add(assetType, name, mrn, description, link string, metadata map[string]any) {
	if b.seen[mrn] {
		return
	}
	b.seen[mrn] = true
	asset := pluginsdk.Asset{
		Name:      &name,
		MRN:       &mrn,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Tags:      pluginsdk.InterpolateTags(b.config.Tags, metadata),
		Sources: []pluginsdk.AssetSource{{
			Name:       provider,
			LastSyncAt: time.Now(),
			Properties: metadata,
			Priority:   1,
		}},
		ExternalLinks: []pluginsdk.AssetExternalLink{{Name: "ServiceNow", Icon: "servicenow", URL: link}},
	}
	if d := oneLine(description); d != "" {
		asset.Description = &d
	}
	b.result.Assets = append(b.result.Assets, asset)
}

func putIf(m map[string]any, key, value string) {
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
