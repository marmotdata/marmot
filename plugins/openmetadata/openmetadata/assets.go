package openmetadata

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/mrn"
)

// sourceName is what OpenMetadata-sourced properties are recorded under
// on an asset. It stays distinct from the provider so that an asset
// discovered by both this plugin and the technology's native plugin
// shows both contributions.
const sourceName = "OpenMetadata"

// collector accumulates everything one discovery run produces. It also
// remembers the MRN of every asset by its OpenMetadata id, which is how
// lineage edges (which reference entities by id) are resolved.
type collector struct {
	config     *Config
	now        time.Time
	assets     []pluginsdk.Asset
	lineage    []pluginsdk.LineageEdge
	runHistory []pluginsdk.AssetRunHistory
	terms      []pluginsdk.GlossaryTerm

	// mrnByID resolves an OpenMetadata entity id to the MRN of the asset
	// it produced. Lineage edges reference entities by id.
	mrnByID map[string]string
	// lineageKinds holds the OpenMetadata entity kind of every entity
	// worth asking for lineage.
	lineageKinds map[string]string
	// deferred holds work that can only run once every asset exists,
	// such as linking a model to the tables its features came from.
	deferred []func()
	// entityByMRN and collisions track OpenMetadata entities that share
	// one Marmot MRN, so a run can report what it merged.
	entityByMRN map[string]map[string]interface{}
	collisions  []collision
	// skipped counts entities left out by configuration, per service type.
	skipped map[string]int
	// serviceHosts is the address OpenMetadata holds for each service by name, as host:port. A reference to it carries the address so Marmot can resolve it to a zone.
	serviceHosts map[string]string
}

// collision is two OpenMetadata entities that produced the same MRN.
type collision struct {
	MRN    string
	First  map[string]interface{}
	Second map[string]interface{}
}

func newCollector(config *Config) *collector {
	return &collector{
		config:       config,
		now:          time.Now(),
		mrnByID:      make(map[string]string),
		lineageKinds: make(map[string]string),
		entityByMRN:  make(map[string]map[string]interface{}),
		skipped:      make(map[string]int),
		serviceHosts: make(map[string]string),
	}
}

// add records an asset and the id it came from, so lineage can find it.
//
// Two OpenMetadata entities can land on one MRN when two services of the same technology hold the same object and neither is mapped to a zone in service_map. Marmot merges them into one asset, so the collision is counted and reported rather than treated as an error.
func (c *collector) add(id string, asset pluginsdk.Asset) {
	if asset.MRN != nil {
		if first, seen := c.entityByMRN[*asset.MRN]; seen {
			c.collisions = append(c.collisions, collision{MRN: *asset.MRN, First: first, Second: asset.Metadata})
		} else {
			c.entityByMRN[*asset.MRN] = asset.Metadata
		}
	}

	c.assets = append(c.assets, asset)
	if id != "" && asset.MRN != nil {
		c.mrnByID[id] = *asset.MRN
	}
}

// link records a lineage edge between two MRNs.
func (c *collector) link(source, target, edgeType string) {
	c.lineage = append(c.lineage, pluginsdk.LineageEdge{
		Source: source,
		Target: target,
		Type:   edgeType,
	})
}

// identity is what names one asset: its own name, the levels its MRN is built from and the name earlier releases gave it.
type identity struct {
	Name string
	// Path is the asset's place in the system that owns it, outermost level first, following the naming table of the technology's own plugin.
	Path []string
	// Legacy is the single string earlier releases built the MRN from, kept to list the old MRN of an asset whose MRN has changed.
	Legacy string
}

// flatIdent names an asset by a single level, for entities such as drive files whose name already holds their whole location.
func flatIdent(name string) identity {
	return identity{Name: name, Path: []string{name}, Legacy: name}
}

// ident names an asset by its path below the OpenMetadata service, which is the native hierarchy for services with no table-like levels such as topics, dashboards and pipelines. name is both its own name and its legacy name.
func (c *collector) ident(name, fqn string) identity {
	path := fqnBelowService(fqn)
	if len(path) == 0 {
		path = []string{name}
	}
	return identity{Name: name, Path: path, Legacy: name}
}

// assetMRN builds the MRN of an asset in the system an OpenMetadata service describes. It follows the Marmot zone of the system an OpenMetadata service describes. An explicit service_map entry wins; otherwise the service's own address is passed on as a host hint, and with neither no zone is used.
func (c *collector) assetMRN(base entityBase, assetType, provider string, path []string) string {
	m := mrn.Asset(assetType, provider, path...)
	if zone, ok := c.config.ServiceMap[base.Service.Name]; ok && zone != "" {
		return m.WithZone(zone).String()
	}
	return m.WithHost(c.serviceHosts[base.Service.Name]).String()
}

// newAsset builds the asset shared by every entity kind: identity,
// description, the OpenMetadata provenance metadata, tags, and links
// back to OpenMetadata and to the system the entity lives in. provider
// is the projection's TableProvider for tables, views, routines and
// their container, and its Provider for everything else.
func (c *collector) newAsset(base entityBase, kind, assetType, provider string, id identity, metadata map[string]interface{}) pluginsdk.Asset {
	name := id.Name
	mrnValue := c.assetMRN(base, assetType, provider, id.Path)

	if metadata == nil {
		metadata = make(map[string]interface{})
	}
	c.stampProvenance(base, metadata)
	c.trackForLineage(kind, base.ID)

	asset := pluginsdk.Asset{
		Name:          &name,
		MRN:           &mrnValue,
		Type:          assetType,
		Providers:     []string{provider},
		Metadata:      metadata,
		Schema:        make(map[string]string),
		Tags:          c.tagsFor(base, metadata),
		Terms:         c.termsFor(base),
		ExternalLinks: c.linksFor(base, kind),
		Sources: []pluginsdk.AssetSource{{
			Name:       sourceName,
			LastSyncAt: c.now,
			Properties: metadata,
			Priority:   c.config.SourcePriority,
		}},
	}

	asset.PreviousMRNs = c.previousMRNs(base, assetType, provider, id, mrnValue)

	if description := strings.TrimSpace(base.Description); description != "" {
		asset.Description = &description
	}

	return asset
}

// previousMRNs lists the MRNs earlier releases gave the asset when they differ from the current one: the single-string name of native mode, and the full path including the service of the opt-in qualified mode. For a service type whose provider has since changed to match the technology's own plugin, it also lists the MRN the last release gave the asset under the earlier provider, and those names under it. A release's own guess of Type, Provider and Name needs no listing because the server tries it anyway.
func (c *collector) previousMRNs(base entityBase, assetType, provider string, id identity, current string) []string {
	var candidates []string
	providers := []string{provider}
	if earlier := earlierProvider(base.ServiceType); earlier != "" && earlier != provider {
		providers = append(providers, earlier)
		candidates = append(candidates, c.assetMRN(base, assetType, earlier, id.Path))
		// The server never stores a host hint: it resolves the hint to a zone, or keeps no zone when no zone claims the host.
		if m, err := mrn.ParseMRN(candidates[0]); err == nil {
			if _, hinted := m.HostHint(); hinted {
				candidates = append(candidates, m.WithZone("").String())
			}
		}
	}
	for _, prov := range providers {
		for _, name := range []string{id.Legacy, strings.Join(splitFQN(base.FullyQualifiedName), ".")} {
			if name != "" {
				candidates = append(candidates, mrn.New(assetType, prov, name))
			}
		}
	}
	var previous []string
	for _, old := range candidates {
		if old != current && !slices.Contains(previous, old) {
			previous = append(previous, old)
		}
	}
	return previous
}

// stampProvenance records where in OpenMetadata an asset came from, plus
// the curation OpenMetadata holds that Marmot cannot model as first
// class objects yet: owners, domains and data products.
func (c *collector) stampProvenance(base entityBase, metadata map[string]interface{}) {
	om := map[string]interface{}{}
	putIf(om, "id", base.ID)
	putIf(om, "fqn", base.FullyQualifiedName)
	putIf(om, "service", base.Service.Name)
	putIf(om, "service_type", base.ServiceType)
	if base.UpdatedAt > 0 {
		om["updated_at"] = time.UnixMilli(base.UpdatedAt).UTC().Format(time.RFC3339)
	}
	if url := c.entityURL(base, ""); url != "" {
		om["url"] = url
	}
	metadata["openmetadata"] = om

	if owners := refNames(base.Owners); len(owners) > 0 {
		metadata["owners"] = owners
	}
	if domains := refNames(base.Domains); len(domains) > 0 {
		metadata["domains"] = domains
	}
	if products := refNames(base.DataProducts); len(products) > 0 {
		metadata["data_products"] = products
	}
	if terms := glossaryTerms(base.Tags); len(terms) > 0 {
		metadata["glossary_terms"] = terms
	}
}

// tagsFor turns OpenMetadata's classification tags into Marmot tags,
// then appends the run's configured tags. An assigned glossary term is
// a term rather than a tag, and only appears here when the run asks for
// a copy of it on the tags as well.
func (c *collector) tagsFor(base entityBase, metadata map[string]interface{}) []string {
	var tags []string

	for _, tag := range base.Tags {
		if tag.State == "Suggested" {
			continue
		}
		if tag.Source == "Glossary" && !c.config.GlossaryTermsAsTags {
			continue
		}
		if tag.Source != "Glossary" && !c.config.TagsFromOpenMetadata {
			continue
		}
		tags = append(tags, tag.TagFQN)
	}

	return append(tags, pluginsdk.InterpolateTags(c.config.Tags, metadata)...)
}

// linksFor builds the external links on an asset: one back to the
// entity in OpenMetadata, and one to the entity in the system it
// actually lives in when OpenMetadata knows that URL.
func (c *collector) linksFor(base entityBase, kind string) []pluginsdk.AssetExternalLink {
	var links []pluginsdk.AssetExternalLink

	if url := c.entityURL(base, kind); url != "" {
		links = append(links, pluginsdk.AssetExternalLink{
			Name: "OpenMetadata",
			Icon: "mdi:database-search",
			URL:  url,
		})
	}

	if sourceURL := webLink(base.SourceURL); sourceURL != "" {
		links = append(links, pluginsdk.AssetExternalLink{
			Name: "Open in " + projectionFor(base.ServiceType).Provider,
			Icon: "mdi:open-in-new",
			URL:  sourceURL,
		})
	}

	for _, link := range c.config.ExternalLinks {
		links = append(links, pluginsdk.AssetExternalLink{Name: link.Name, Icon: link.Icon, URL: link.URL})
	}

	return links
}

// entityURL is the OpenMetadata UI address of an entity. OpenMetadata
// routes entities by kind and fully qualified name.
func (c *collector) entityURL(base entityBase, kind string) string {
	if kind == "" || base.FullyQualifiedName == "" || !c.config.LinkToOpenMetadata {
		return ""
	}

	// The host may have been given as the API root; the UI lives above it.
	host := strings.TrimSuffix(strings.TrimRight(strings.TrimSpace(c.config.Host), "/"), "/api")

	return fmt.Sprintf("%s/%s/%s", host, kind, base.FullyQualifiedName)
}

// setColumns attaches column information in the shape Marmot's database
// plugins use: a JSON array under the schema's "columns" key.
func setColumns(asset *pluginsdk.Asset, columns []column) {
	if len(columns) == 0 {
		return
	}

	flat := make([]map[string]interface{}, 0, len(columns))
	for _, col := range columns {
		flat = append(flat, columnFields(col))
	}

	encoded, err := json.Marshal(flat)
	if err != nil {
		return
	}
	asset.Schema["columns"] = string(encoded)
}

// columnFields flattens one column, and any nested struct or array
// children, into the field shape Marmot renders.
func columnFields(col column) map[string]interface{} {
	fields := map[string]interface{}{
		"column_name": col.Name,
		"data_type":   col.DataType,
	}
	if col.DataTypeDisplay != "" {
		fields["data_type_display"] = col.DataTypeDisplay
	}
	if col.Description != "" {
		fields["comment"] = col.Description
	}
	if col.Constraint != "" {
		fields["constraint"] = col.Constraint
		fields["is_nullable"] = col.Constraint != "NOT_NULL" && col.Constraint != "PRIMARY_KEY"
		fields["is_primary_key"] = col.Constraint == "PRIMARY_KEY"
	}
	if col.OrdinalPosition > 0 {
		fields["ordinal_position"] = col.OrdinalPosition
	}
	if tags := tagNames(col.Tags); len(tags) > 0 {
		fields["tags"] = tags
	}
	if len(col.Children) > 0 {
		children := make([]map[string]interface{}, 0, len(col.Children))
		for _, child := range col.Children {
			children = append(children, columnFields(child))
		}
		fields["children"] = children
	}
	return fields
}

func refNames(refs []entityRef) []string {
	names := make([]string, 0, len(refs))
	for _, ref := range refs {
		if name := ref.DisplayName; name != "" {
			names = append(names, name)
			continue
		}
		if ref.Name != "" {
			names = append(names, ref.Name)
		}
	}
	if len(names) == 0 {
		return nil
	}
	return names
}

func tagNames(tags []tagLabel) []string {
	names := make([]string, 0, len(tags))
	for _, tag := range tags {
		names = append(names, tag.TagFQN)
	}
	if len(names) == 0 {
		return nil
	}
	return names
}

// termsFor is the glossary terms curated onto an entity. OpenMetadata
// records an assignment as a tag label sourced from the glossary; in
// Marmot the term is an object of its own, so the assignment travels as
// a term. A run that leaves the glossary behind assigns nothing, because
// the terms it would point at were never imported.
func (c *collector) termsFor(base entityBase) []string {
	if !c.config.IncludeGlossary {
		return nil
	}
	return glossaryTerms(base.Tags)
}

// glossaryTerms is the fully qualified names of the glossary terms
// assigned to an entity. A suggestion nobody accepted is not an
// assignment, the same rule tagsFor applies to tags.
func glossaryTerms(tags []tagLabel) []string {
	var terms []string
	for _, tag := range tags {
		if tag.Source != "Glossary" || tag.State == "Suggested" {
			continue
		}
		terms = append(terms, tag.TagFQN)
	}
	return terms
}

// putIf writes a metadata key only when the value carries information,
// keeping empty strings and zero counts out of the catalog.
func putIf(metadata map[string]interface{}, key string, value interface{}) {
	switch v := value.(type) {
	case string:
		if v == "" {
			return
		}
	case int:
		if v == 0 {
			return
		}
	case float64:
		if v == 0 {
			return
		}
	case []string:
		if len(v) == 0 {
			return
		}
	case nil:
		return
	}
	metadata[key] = value
}
