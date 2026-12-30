package gravitino

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/marmotdata/plugin-sdk/mrn/projection"
)

// Gravitino's metadata object types, as its owner, tag and policy endpoints name them.
const (
	objMetalake = "metalake"
	objCatalog  = "catalog"
	objSchema   = "schema"
	objTable    = "table"
	objView     = "view"
	objFileset  = "fileset"
	objTopic    = "topic"
	objModel    = "model"
)

// collector walks one Gravitino server and accumulates what the run sends.
type collector struct {
	cfg     *Config
	client  *client
	assets  []pluginsdk.Asset
	lineage []pluginsdk.LineageEdge
	terms   []pluginsdk.GlossaryTerm

	// domainsOf and termsOf hold, for the metalake being walked, the domains each object is a member of and the glossary terms it is implemented by, keyed by objectKey.
	domainsOf, termsOf map[string][]string
	// sentTerms are the names of the glossary terms already sent, from any metalake.
	sentTerms map[string]bool

	// noOwners, noTags, noPolicies, noGlossary and noDomains are set when the server answers that it does not offer the endpoint at all, such as owners with authorization off or a glossary before Gravitino 2.0, so the run stops asking.
	noOwners, noTags, noPolicies, noGlossary, noDomains bool
}

func newCollector(cfg *Config, c *client) *collector {
	return &collector{cfg: cfg, client: c, sentTerms: map[string]bool{}}
}

// object is one Gravitino object on its way to becoming an asset.
type object struct {
	metalake string
	cat      catalog
	objType  string
	// fullName is the object's name below the metalake, as catalog.schema.object.
	fullName    string
	name        string
	comment     string
	properties  map[string]string
	assetType   string
	providerStr string
	mrn         string
	metadata    map[string]any
}

func (c *collector) run(ctx context.Context) error {
	lakes, err := c.metalakes(ctx)
	if err != nil {
		return err
	}
	for _, ml := range lakes {
		if err := c.walkMetalake(ctx, ml); err != nil {
			return err
		}
	}
	return nil
}

// metalakes returns the configured metalakes, or every metalake the user can see.
func (c *collector) metalakes(ctx context.Context) ([]metalake, error) {
	if len(c.cfg.Metalakes) == 0 {
		lakes, err := c.client.listMetalakes(ctx)
		if err != nil {
			return nil, fmt.Errorf("listing metalakes: %w", err)
		}
		return lakes, nil
	}
	lakes := make([]metalake, 0, len(c.cfg.Metalakes))
	for _, name := range c.cfg.Metalakes {
		ml, err := c.client.getMetalake(ctx, name)
		if err != nil {
			return nil, fmt.Errorf("reading metalake %s: %w", name, err)
		}
		lakes = append(lakes, ml)
	}
	return lakes, nil
}

func (c *collector) walkMetalake(ctx context.Context, ml metalake) error {
	lake := &object{
		metalake: ml.Name, objType: objMetalake, fullName: ml.Name, name: ml.Name, comment: ml.Comment,
		properties: ml.Properties, assetType: "Metalake", providerStr: provider,
		mrn: c.cfg.AssetMRN("Metalake", provider, ml.Name),
	}
	if err := c.emit(ctx, lake, nil); err != nil {
		return err
	}
	if err := c.readDomains(ctx, ml.Name); err != nil {
		return err
	}
	if err := c.readGlossary(ctx, ml.Name); err != nil {
		return err
	}

	catalogs, err := c.client.listCatalogs(ctx, ml.Name)
	if err != nil {
		return fmt.Errorf("listing catalogs of metalake %s: %w", ml.Name, err)
	}
	sort.Slice(catalogs, func(i, j int) bool { return catalogs[i].Name < catalogs[j].Name })
	for _, cat := range catalogs {
		if !c.cfg.wantCatalog(cat.Name) {
			continue
		}
		if err := c.walkCatalog(ctx, ml.Name, cat, lake.mrn); err != nil {
			return err
		}
	}
	return nil
}

func (c *collector) walkCatalog(ctx context.Context, ml string, cat catalog, lakeMRN string) error {
	o := &object{
		metalake: ml, cat: cat, objType: objCatalog, fullName: cat.Name, name: cat.Name, comment: cat.Comment,
		properties: cat.Properties, assetType: "Catalog", providerStr: provider,
		mrn:      c.cfg.AssetMRN("Catalog", provider, ml, cat.Name),
		metadata: map[string]any{"catalog_type": cat.Type, "catalog_provider": cat.Provider},
	}
	if err := c.emit(ctx, o, nil); err != nil {
		return err
	}
	c.link(lakeMRN, o.mrn, "CONTAINS")

	schemas, err := c.client.listSchemas(ctx, ml, cat.Name)
	if err != nil {
		return fmt.Errorf("listing schemas of catalog %s.%s: %w", ml, cat.Name, err)
	}
	sort.Strings(schemas)
	for _, name := range schemas {
		if err := c.walkSchema(ctx, ml, cat, name, o.mrn); err != nil {
			return err
		}
	}
	return nil
}

// native reports the projection of a catalog's objects onto the native plugin of the system it reads, with the database level its MRNs need. It is false when the catalog's provider has no native plugin, or when the native MRN starts with a database the catalog does not name.
func native(cat catalog) (projection.Projection, string, bool) {
	p, ok := nativeProjection(cat.Provider)
	if !ok {
		return p, "", false
	}
	db := ""
	if p.Shape == projection.ShapeFull || p.Shape == projection.ShapeDatabaseName {
		if db = catalogDatabase(cat); db == "" {
			return p, "", false
		}
	}
	return p, db, true
}

// nativeMRN places an MRN of the system a catalog reads in that system's zone: the catalog_zones entry for metalake.catalog or else for the catalog name, or failing both a host hint Marmot resolves from the native plugin's binding.
func (c *collector) nativeMRN(ml string, cat catalog, m mrn.MRN) string {
	for _, key := range []string{ml + "." + cat.Name, cat.Name} {
		if zone := strings.TrimSpace(c.cfg.CatalogZones[key]); zone != "" {
			return m.WithZone(zone).String()
		}
	}
	return m.WithHost(catalogHost(cat)).String()
}

func (c *collector) walkSchema(ctx context.Context, ml string, cat catalog, name, catalogMRN string) error {
	sc, err := c.client.getSchema(ctx, ml, cat.Name, name)
	if err != nil {
		return fmt.Errorf("reading schema %s.%s.%s: %w", ml, cat.Name, name, err)
	}
	o := &object{
		metalake: ml, cat: cat, objType: objSchema, fullName: cat.Name + "." + name, name: name, comment: sc.Comment,
		properties: sc.Properties, assetType: "Schema", providerStr: provider,
		mrn: c.cfg.AssetMRN("Schema", provider, ml, cat.Name, name),
	}
	// Where the native plugin makes an asset for this level, such as a Hive or MySQL database or an Iceberg namespace, the schema is sent as that asset.
	if p, db, ok := native(cat); ok && p.Group == projection.GroupSchema {
		if path := p.GroupPath(db, name); len(path) > 0 {
			o.assetType, o.providerStr = p.GroupType, p.TableProvider
			o.mrn = c.nativeMRN(ml, cat, mrn.Asset(p.GroupType, p.TableProvider, path...))
		}
	}
	if err := c.emit(ctx, o, nil); err != nil {
		return err
	}
	c.link(catalogMRN, o.mrn, "CONTAINS")

	switch strings.ToLower(cat.Type) {
	case "relational":
		return c.walkRelational(ctx, ml, cat, name, o.mrn)
	case "fileset":
		return c.walkFilesets(ctx, ml, cat, name, o.mrn)
	case "messaging":
		return c.walkTopics(ctx, ml, cat, name, o.mrn)
	case "model":
		return c.walkModels(ctx, ml, cat, name, o.mrn)
	}
	return nil
}

// leaf builds the object for a table, view or topic: named as the native plugin names it when the catalog has one, and under Gravitino otherwise.
func (c *collector) leaf(ml string, cat catalog, sc, name, objType, nativeType string) *object {
	o := &object{
		metalake: ml, cat: cat, objType: objType, fullName: cat.Name + "." + sc + "." + name, name: name,
		assetType: nativeType, providerStr: provider,
		mrn: c.cfg.AssetMRN(nativeType, provider, ml, cat.Name, sc, name),
	}
	if objType == objTopic {
		// A topic is named by its bare name, so no database level is needed.
		if p, ok := nativeProjection(cat.Provider); ok {
			o.assetType, o.providerStr = p.TopicType, p.Provider
			o.mrn = c.nativeMRN(ml, cat, mrn.Asset(p.TopicType, p.Provider, name))
		}
		return o
	}
	p, db, ok := native(cat)
	if !ok {
		return o
	}
	o.providerStr = p.TableProvider
	if objType == objTable {
		o.assetType = p.TableType
	}
	o.mrn = c.nativeMRN(ml, cat, p.TableMRN(o.assetType, db, sc, name))
	return o
}

func (c *collector) walkRelational(ctx context.Context, ml string, cat catalog, sc, schemaMRN string) error {
	tables, err := c.client.listChildren(ctx, ml, cat.Name, sc, "tables")
	if err != nil {
		return fmt.Errorf("listing tables of %s.%s.%s: %w", ml, cat.Name, sc, err)
	}
	sort.Strings(tables)
	for _, name := range tables {
		t, err := c.client.getTable(ctx, ml, cat.Name, sc, name)
		if err != nil {
			return fmt.Errorf("reading table %s.%s.%s.%s: %w", ml, cat.Name, sc, name, err)
		}
		o := c.leaf(ml, cat, sc, name, objTable, "Table")
		o.comment, o.properties = t.Comment, t.Properties
		var cols []pluginsdk.Column
		if c.cfg.IncludeColumns {
			cols = columns(t.Columns, primaryKey(t.Indexes))
		}
		if err := c.emit(ctx, o, cols); err != nil {
			return err
		}
		c.link(schemaMRN, o.mrn, "CONTAINS")
	}

	if !c.cfg.IncludeViews {
		return nil
	}
	views, err := c.client.listChildren(ctx, ml, cat.Name, sc, "views")
	if unsupported(err) {
		// Most catalogs, the JDBC ones among them, have no views in Gravitino.
		return nil
	}
	if err != nil {
		return fmt.Errorf("listing views of %s.%s.%s: %w", ml, cat.Name, sc, err)
	}
	sort.Strings(views)
	for _, name := range views {
		v, err := c.client.getView(ctx, ml, cat.Name, sc, name)
		if err != nil {
			return fmt.Errorf("reading view %s.%s.%s.%s: %w", ml, cat.Name, sc, name, err)
		}
		o := c.leaf(ml, cat, sc, name, objView, "View")
		o.comment, o.properties = v.Comment, v.Properties
		var cols []pluginsdk.Column
		if c.cfg.IncludeColumns {
			cols = columns(v.Columns, nil)
		}
		if err := c.emit(ctx, o, cols); err != nil {
			return err
		}
		c.link(schemaMRN, o.mrn, "CONTAINS")
	}
	return nil
}

func (c *collector) walkFilesets(ctx context.Context, ml string, cat catalog, sc, schemaMRN string) error {
	names, err := c.client.listChildren(ctx, ml, cat.Name, sc, "filesets")
	if err != nil {
		return fmt.Errorf("listing filesets of %s.%s.%s: %w", ml, cat.Name, sc, err)
	}
	sort.Strings(names)
	for _, name := range names {
		f, err := c.client.getFileset(ctx, ml, cat.Name, sc, name)
		if err != nil {
			return fmt.Errorf("reading fileset %s.%s.%s.%s: %w", ml, cat.Name, sc, name, err)
		}
		locations := filesetLocations(f)
		o := &object{
			metalake: ml, cat: cat, objType: objFileset, fullName: cat.Name + "." + sc + "." + name, name: name,
			comment: f.Comment, properties: f.Properties, assetType: "Fileset", providerStr: provider,
			mrn:      c.cfg.AssetMRN("Fileset", provider, ml, cat.Name, sc, name),
			metadata: map[string]any{"fileset_type": strings.ToLower(f.Type), "storage_locations": storedLocations(locations)},
		}
		if err := c.emit(ctx, o, nil); err != nil {
			return err
		}
		c.link(schemaMRN, o.mrn, "CONTAINS")
		var targets []string
		for _, loc := range locations {
			if m, ok := storageTarget(loc); ok {
				t := c.nativeMRN(ml, cat, m)
				if !slices.Contains(targets, t) {
					targets = append(targets, t)
					c.link(o.mrn, t, "REFERENCES")
				}
			}
		}
	}
	return nil
}

// storedLocations are the locations fit to store, without a user or a secret.
func storedLocations(locations []string) []string {
	out := make([]string, 0, len(locations))
	for _, loc := range locations {
		if loc = addressName(loc); loc != "" {
			out = append(out, loc)
		}
	}
	return out
}

// filesetLocations returns every location of a fileset, sorted, from its named locations and its default one.
func filesetLocations(f fileset) []string {
	var out []string
	add := func(loc string) {
		if loc = strings.TrimSpace(loc); loc != "" && !slices.Contains(out, loc) {
			out = append(out, loc)
		}
	}
	add(f.StorageLocation)
	for _, loc := range f.StorageLocations {
		add(loc)
	}
	sort.Strings(out)
	return out
}

func (c *collector) walkTopics(ctx context.Context, ml string, cat catalog, sc, schemaMRN string) error {
	names, err := c.client.listChildren(ctx, ml, cat.Name, sc, "topics")
	if err != nil {
		return fmt.Errorf("listing topics of %s.%s.%s: %w", ml, cat.Name, sc, err)
	}
	sort.Strings(names)
	for _, name := range names {
		t, err := c.client.getTopic(ctx, ml, cat.Name, sc, name)
		if err != nil {
			return fmt.Errorf("reading topic %s.%s.%s.%s: %w", ml, cat.Name, sc, name, err)
		}
		o := c.leaf(ml, cat, sc, name, objTopic, "Topic")
		o.comment, o.properties = t.Comment, t.Properties
		if err := c.emit(ctx, o, nil); err != nil {
			return err
		}
		c.link(schemaMRN, o.mrn, "CONTAINS")
	}
	return nil
}

func (c *collector) walkModels(ctx context.Context, ml string, cat catalog, sc, schemaMRN string) error {
	names, err := c.client.listChildren(ctx, ml, cat.Name, sc, "models")
	if err != nil {
		return fmt.Errorf("listing models of %s.%s.%s: %w", ml, cat.Name, sc, err)
	}
	sort.Strings(names)
	for _, name := range names {
		m, err := c.client.getModel(ctx, ml, cat.Name, sc, name)
		if err != nil {
			return fmt.Errorf("reading model %s.%s.%s.%s: %w", ml, cat.Name, sc, name, err)
		}
		o := &object{
			metalake: ml, cat: cat, objType: objModel, fullName: cat.Name + "." + sc + "." + name, name: name,
			comment: m.Comment, properties: m.Properties, assetType: "Model", providerStr: provider,
			mrn:      c.cfg.AssetMRN("Model", provider, ml, cat.Name, sc, name),
			metadata: map[string]any{"latest_version": m.LatestVersion},
		}
		if err := c.emit(ctx, o, nil); err != nil {
			return err
		}
		c.link(schemaMRN, o.mrn, "CONTAINS")
	}
	return nil
}

func (c *collector) link(source, target, edgeType string) {
	c.lineage = append(c.lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: edgeType})
}

// emit reads an object's tags, policies and owner and adds its asset with the domains and glossary terms read for its metalake.
func (c *collector) emit(ctx context.Context, o *object, cols []pluginsdk.Column) error {
	metadata := o.metadata
	if metadata == nil {
		metadata = map[string]any{}
	}
	prov := map[string]any{"metalake": o.metalake}
	if o.objType != objMetalake {
		prov["catalog"] = o.cat.Name
		prov["catalog_provider"] = o.cat.Provider
		prov["full_name"] = o.fullName
	}
	if props := safeProperties(o.properties); len(props) > 0 {
		prov["properties"] = props
	}
	metadata["gravitino"] = prov

	var tags []string
	// Gravitino attaches tags and policies to catalogs and what they hold, not to a metalake.
	if o.objType != objMetalake {
		var err error
		if tags, err = c.tags(ctx, o); err != nil {
			return err
		}
		policies, err := c.policies(ctx, o)
		if err != nil {
			return err
		}
		if len(policies) > 0 {
			metadata["policies"] = policies
		}
	}
	owners, err := c.owners(ctx, o)
	if err != nil {
		return err
	}
	if len(owners) > 0 {
		metadata["owners"] = owners
	}
	key := objectKey(o.objType, o.fullName)
	if domains := c.domainsOf[key]; len(domains) > 0 {
		metadata["domains"] = domains
	}

	name, id := o.name, o.mrn
	asset := pluginsdk.Asset{
		Name:      &name,
		MRN:       &id,
		Type:      o.assetType,
		Providers: []string{o.providerStr},
		Metadata:  metadata,
		Tags:      tags,
		Terms:     c.termsOf[key],
	}
	if comment := strings.TrimSpace(o.comment); comment != "" {
		asset.Description = &comment
	}
	if len(cols) > 0 {
		if err := pluginsdk.SetColumns(&asset, cols); err != nil {
			return err
		}
	}
	c.assets = append(c.assets, asset)
	return nil
}

// tags returns the tags assigned to the object itself, not those it inherits from its catalog or schema, which stay on the asset they were assigned to. A tag with values becomes one name:value tag per value.
func (c *collector) tags(ctx context.Context, o *object) ([]string, error) {
	if !c.cfg.IncludeTags || c.noTags {
		return nil, nil
	}
	list, err := c.client.objectTags(ctx, o.metalake, o.objType, o.fullName)
	if unsupported(err) {
		c.noTags = true
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading tags of %s %s: %w", o.objType, o.fullName, err)
	}
	var out []string
	for _, t := range list {
		if t.Inherited != nil && *t.Inherited {
			continue
		}
		if len(t.AssignmentValues) == 0 {
			out = append(out, t.Name)
			continue
		}
		for _, v := range t.AssignmentValues {
			out = append(out, t.Name+":"+v)
		}
	}
	sort.Strings(out)
	return slices.Compact(out), nil
}

// policies returns the names of the enabled policies applied to the object through its own tags.
func (c *collector) policies(ctx context.Context, o *object) ([]string, error) {
	if !c.cfg.IncludePolicies || c.noPolicies {
		return nil, nil
	}
	list, err := c.client.objectPolicies(ctx, o.metalake, o.objType, o.fullName)
	if unsupported(err) {
		c.noPolicies = true
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading policies of %s %s: %w", o.objType, o.fullName, err)
	}
	var out []string
	for _, p := range list {
		if !p.Enabled || (p.Inherited != nil && *p.Inherited) {
			continue
		}
		out = append(out, p.Name)
	}
	sort.Strings(out)
	return slices.Compact(out), nil
}

// owners returns the name of the object's owner, which is a Gravitino user or group name and nothing more.
func (c *collector) owners(ctx context.Context, o *object) ([]string, error) {
	if !c.cfg.IncludeOwners || c.noOwners {
		return nil, nil
	}
	own, err := c.client.objectOwner(ctx, o.metalake, o.objType, o.fullName)
	if unsupported(err) {
		c.noOwners = true
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("reading owner of %s %s: %w", o.objType, o.fullName, err)
	}
	if own == nil || strings.TrimSpace(own.Name) == "" {
		return nil, nil
	}
	return []string{own.Name}, nil
}

// secretMarkers are the parts of a property name that suggest its value is a credential. Such properties are left out of metadata, even though Gravitino masks the ones it knows about.
var secretMarkers = []string{"password", "secret", "token", "credential", "access-key", "accesskey", "access_key", "private-key", "private_key"}

// driftingProperties are statistics engines keep in table properties. They change without the table changing, so they are left out to keep runs idempotent.
var driftingProperties = map[string]bool{
	"numrows": true, "numfiles": true, "totalsize": true, "rawdatasize": true, "numfileserasurecoded": true,
	"transient_lastddltime": true, "last_modified_time": true, "last_modified_by": true,
	"column_stats_accurate": true, "in-use": true,
}

// safeProperties returns the properties worth recording: none whose name marks a credential, whose value embeds one, or that drift between runs.
func safeProperties(props map[string]string) map[string]string {
	out := make(map[string]string, len(props))
	for k, v := range props {
		lk := strings.ToLower(k)
		if driftingProperties[lk] || containsAny(lk, secretMarkers) || embedsSecret(v) {
			continue
		}
		if v = cleanAddressesIn(v); v != "" || props[k] == "" {
			out[k] = v
		}
	}
	return out
}

func containsAny(s string, parts []string) bool {
	for _, p := range parts {
		if strings.Contains(s, p) {
			return true
		}
	}
	return false
}

// embedsSecret reports whether a value carries a credential, as a URL with a password in it or a query parameter named like one.
func embedsSecret(v string) bool {
	lv := strings.ToLower(v)
	for _, p := range []string{"password=", "secret=", "token=", "credential=", "accesskey=", "access_key="} {
		if strings.Contains(lv, p) {
			return true
		}
	}
	if i := strings.Index(lv, "://"); i >= 0 {
		rest := lv[i+3:]
		if at := strings.Index(rest, "@"); at >= 0 {
			userinfo := rest[:at]
			if !strings.ContainsAny(userinfo, "/?#") && strings.Contains(userinfo, ":") {
				return true
			}
		}
	}
	return false
}

// primaryKey returns the columns of a table's primary key index.
func primaryKey(indexes []index) map[string]bool {
	pk := map[string]bool{}
	for _, idx := range indexes {
		if !strings.EqualFold(idx.IndexType, "PRIMARY_KEY") {
			continue
		}
		for _, field := range idx.FieldNames {
			if len(field) > 0 {
				pk[strings.Join(field, ".")] = true
			}
		}
	}
	return pk
}

func columns(in []column, pk map[string]bool) []pluginsdk.Column {
	out := make([]pluginsdk.Column, 0, len(in))
	for _, col := range in {
		nullable := true
		if col.Nullable != nil {
			nullable = *col.Nullable
		}
		out = append(out, pluginsdk.Column{
			Name:        col.Name,
			DataType:    typeString(col.Type),
			Nullable:    nullable,
			PrimaryKey:  pk[col.Name],
			Description: strings.TrimSpace(col.Comment),
		})
	}
	return out
}

// typeString renders a Gravitino column type. Simple types arrive as strings such as integer or varchar(255); complex ones as objects, rendered in Gravitino's own notation, for example struct<id: integer, tags: list<string>>.
func typeString(raw json.RawMessage) string {
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return s
	}
	var t struct {
		Type          string          `json:"type"`
		ElementType   json.RawMessage `json:"elementType"`
		KeyType       json.RawMessage `json:"keyType"`
		ValueType     json.RawMessage `json:"valueType"`
		Types         []json.RawMessage
		UnparsedType  string `json:"unparsedType"`
		CatalogString string `json:"catalogString"`
		Fields        []struct {
			Name string          `json:"name"`
			Type json.RawMessage `json:"type"`
		} `json:"fields"`
	}
	if err := json.Unmarshal(raw, &t); err != nil {
		return string(raw)
	}
	switch t.Type {
	case "struct":
		parts := make([]string, 0, len(t.Fields))
		for _, f := range t.Fields {
			parts = append(parts, f.Name+": "+typeString(f.Type))
		}
		return "struct<" + strings.Join(parts, ", ") + ">"
	case "list":
		return "list<" + typeString(t.ElementType) + ">"
	case "map":
		return "map<" + typeString(t.KeyType) + ", " + typeString(t.ValueType) + ">"
	case "union":
		parts := make([]string, 0, len(t.Types))
		for _, u := range t.Types {
			parts = append(parts, typeString(u))
		}
		return "union<" + strings.Join(parts, ", ") + ">"
	case "unparsed":
		return t.UnparsedType
	case "external":
		return t.CatalogString
	}
	return t.Type
}
