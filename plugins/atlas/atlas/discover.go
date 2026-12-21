package atlas

import (
	"context"
	"encoding/json"
	"regexp"
	"slices"
	"sort"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/mrn"
)

// collector reads one Atlas server or Purview account and accumulates what the run sends.
type collector struct {
	cfg    *Config
	client *client

	// entities holds every entity read, by GUID: those the search found, the entities they own, such as columns, and those read to follow lineage or relationships.
	entities map[string]*entity
	// inScope are the GUIDs the search found, which become assets.
	inScope map[string]bool

	// assetByGUID is the MRN each imported entity was sent under, and sent the MRNs of every asset in the run.
	assetByGUID map[string]string
	sent        map[string]bool
	// columnOf is the table MRN and column name of each column read with a table.
	columnOf map[string]columnRef

	assets  []pluginsdk.Asset
	lineage []pluginsdk.LineageEdge
	terms   []pluginsdk.GlossaryTerm
}

type columnRef struct{ table, name string }

func newCollector(cfg *Config, cl *client) *collector {
	return &collector{
		cfg: cfg, client: cl,
		entities: map[string]*entity{}, inScope: map[string]bool{},
		assetByGUID: map[string]string{}, sent: map[string]bool{}, columnOf: map[string]columnRef{},
	}
}

func (c *collector) run(ctx context.Context) error {
	found, err := c.search(ctx)
	if err != nil {
		return err
	}
	var guids []string
	for _, h := range found {
		if h.Deleted || skipType(h.TypeName) {
			continue
		}
		if !c.inScope[h.GUID] {
			c.inScope[h.GUID] = true
			guids = append(guids, h.GUID)
		}
	}
	if err := c.ensure(ctx, guids); err != nil {
		return err
	}
	if err := c.ensureRelated(ctx); err != nil {
		return err
	}

	c.buildAssets()
	if c.cfg.IncludeLineage {
		c.buildLineage()
	}
	if c.cfg.IncludeGlossary {
		if err := c.buildGlossary(ctx); err != nil {
			return err
		}
	}
	return nil
}

// search finds the entities in scope.
func (c *collector) search(ctx context.Context) ([]searchHeader, error) {
	query := strings.TrimSpace(c.cfg.SearchQuery)
	if c.cfg.Flavor == flavorPurview {
		return c.client.searchPurview(ctx, c.cfg.TypeNames, c.cfg.Collections, query)
	}
	types := c.cfg.TypeNames
	if len(types) == 0 {
		types = []string{defaultAtlasSearchType}
	}
	var out []searchHeader
	for _, t := range types {
		if t = strings.TrimSpace(t); t == "" {
			continue
		}
		found, err := c.client.searchAtlas(ctx, t, query)
		if err != nil {
			return nil, err
		}
		out = append(out, found...)
	}
	return out, nil
}

// ensure reads the entities among guids not read yet, with the entities they own.
func (c *collector) ensure(ctx context.Context, guids []string) error {
	var missing []string
	seen := map[string]bool{}
	for _, g := range guids {
		if g != "" && c.entities[g] == nil && !seen[g] {
			seen[g] = true
			missing = append(missing, g)
		}
	}
	for start := 0; start < len(missing); start += bulkSize {
		batch := missing[start:min(start+bulkSize, len(missing))]
		resp, err := c.client.bulk(ctx, batch)
		if err != nil {
			return err
		}
		for i := range resp.Entities {
			e := resp.Entities[i]
			c.entities[e.GUID] = &e
		}
		for guid, e := range resp.ReferredEntities {
			if c.entities[guid] == nil {
				e := e
				if e.GUID == "" {
					e.GUID = guid
				}
				c.entities[guid] = &e
			}
		}
	}
	return nil
}

// ensureRelated reads what the entities in scope point at and the run needs: columns missing from the bulk answer, the processes that read and write them and the column lineage of those processes, and the database and instance an rdbms table is named from.
func (c *collector) ensureRelated(ctx context.Context) error {
	var columns, processes, rdbms []string
	for _, g := range c.sortedScope() {
		e := c.entities[g]
		if e == nil {
			continue
		}
		if c.cfg.IncludeColumns {
			for _, r := range append(e.refs("columns"), e.refs("partitionKeys")...) {
				columns = append(columns, r.GUID)
			}
		}
		if c.cfg.IncludeLineage {
			for _, r := range append(e.refs("inputToProcesses"), e.refs("outputFromProcesses")...) {
				processes = append(processes, r.GUID)
			}
		}
		switch strings.ToLower(e.TypeName) {
		case "rdbms_table":
			for _, r := range e.refs("db") {
				rdbms = append(rdbms, r.GUID)
			}
		case "rdbms_db":
			for _, r := range e.refs("instance") {
				rdbms = append(rdbms, r.GUID)
			}
		}
	}
	if err := c.ensure(ctx, append(append(columns, processes...), rdbms...)); err != nil {
		return err
	}

	// Second hop: the instance of each rdbms database just read, and the column lineage of every process.
	var next []string
	for _, g := range rdbms {
		if e := c.entities[g]; e != nil && strings.EqualFold(e.TypeName, "rdbms_db") {
			for _, r := range e.refs("instance") {
				next = append(next, r.GUID)
			}
		}
	}
	if c.cfg.IncludeLineage {
		for _, e := range c.entities {
			if e.isProcess() && !e.deleted() {
				for _, r := range e.refs("columnLineages") {
					next = append(next, r.GUID)
				}
			}
		}
	}
	sort.Strings(next)
	return c.ensure(ctx, next)
}

func (c *collector) lookup(guid string) *entity { return c.entities[guid] }

// sortedScope returns the GUIDs in scope in a fixed order.
func (c *collector) sortedScope() []string {
	out := make([]string, 0, len(c.inScope))
	for g := range c.inScope {
		out = append(out, g)
	}
	sort.Strings(out)
	return out
}

// placeEntity maps an entity to its placement and final MRN string.
func (c *collector) placeEntity(e *entity) (placement, string) {
	p := place(c.cfg.Flavor, e.TypeName, e.str("qualifiedName"), e, c.lookup)
	return p, c.finalMRN(p)
}

// placeRef maps a reference to the MRN its entity has or would have: the asset it was sent as, the entity when it was read, or else its type and qualifiedName.
func (c *collector) placeRef(r objectID) (string, bool) {
	if m, ok := c.assetByGUID[r.GUID]; ok {
		return m, true
	}
	if e := c.entities[r.GUID]; e != nil && e.str("qualifiedName") != "" {
		_, m := c.placeEntity(e)
		return m, true
	}
	if qn := r.qualifiedName(); qn != "" && r.TypeName != "" {
		return c.finalMRN(place(c.cfg.Flavor, r.TypeName, qn, nil, nil)), true
	}
	return "", false
}

// finalMRN puts a placement in its zone. A native MRN goes in the zone system_zones gives its cluster or server, or else carries the server's address as a host hint, which Marmot resolves through the native plugin's zone binding; with neither it takes no zone. The catalog's own assets take the pipeline's zone.
func (c *collector) finalMRN(p placement) string {
	if !p.native {
		return p.mrn.WithZone(c.cfg.Zone).String()
	}
	return c.nativeZone(p, p.mrn)
}

func (c *collector) nativeZone(p placement, m mrn.MRN) string {
	if p.zoneKey != "" {
		if zone := strings.TrimSpace(c.cfg.SystemZones[p.zoneKey]); zone != "" {
			return m.WithZone(zone).String()
		}
		for k, zone := range c.cfg.SystemZones {
			if strings.EqualFold(k, p.zoneKey) && strings.TrimSpace(zone) != "" {
				return m.WithZone(strings.TrimSpace(zone)).String()
			}
		}
	}
	return m.WithHost(p.host).String()
}

// buildAssets sends an asset for every entity in scope that is not a process, then draws CONTAINS from each native container to what it holds.
func (c *collector) buildAssets() {
	type contained struct{ group, child string }
	var contains []contained
	for _, g := range c.sortedScope() {
		e := c.entities[g]
		if e == nil || e.deleted() || e.isProcess() || skipType(e.TypeName) {
			continue
		}
		qn := e.str("qualifiedName")
		if qn == "" {
			continue
		}
		p, id := c.placeEntity(e)
		if c.sent[id] {
			// Two entities naming one object, such as a table catalogued under two clusters mapped to one zone, are sent once.
			c.assetByGUID[e.GUID] = id
			continue
		}
		asset := c.newAsset(e, p, id)
		if c.cfg.AttachOnly && p.native {
			asset.AttachOnly = true
		}
		if c.cfg.IncludeColumns {
			if cols := c.columns(e, id); len(cols) > 0 {
				_ = pluginsdk.SetColumns(&asset, cols)
			}
		}
		c.assets = append(c.assets, asset)
		c.assetByGUID[e.GUID] = id
		c.sent[id] = true
		if !p.group.IsZero() {
			contains = append(contains, contained{c.nativeZone(p, p.group), id})
		}
	}
	for _, ct := range contains {
		if c.sent[ct.group] {
			c.link(ct.group, ct.child, "CONTAINS")
		}
	}
}

// newAsset builds the asset of an entity: its name, description, tags, owners and the Atlas metadata.
func (c *collector) newAsset(e *entity, p placement, id string) pluginsdk.Asset {
	qn := e.str("qualifiedName")
	name := firstNonEmpty(e.str("name"), e.str("displayName"), qn)

	prov := map[string]any{"type_name": e.TypeName, "qualified_name": qn, "guid": e.GUID}
	// A Hive process's qualifiedName runs on past the cluster, as db.table@cluster:timestamp.
	if _, cluster := splitCluster(qn); cluster != "" && !strings.Contains(qn, "://") {
		cluster, _, _ = strings.Cut(cluster, ":")
		prov["cluster"] = cluster
	}
	if e.CollectionID != "" {
		prov["collection"] = e.CollectionID
	}
	if tt := e.str("tableType"); tt != "" {
		prov["table_type"] = tt
	}
	if params := safeStrings(e.stringMap("parameters")); len(params) > 0 {
		prov["parameters"] = params
	}
	if bm := c.businessMetadata(e); len(bm) > 0 {
		prov["business_metadata"] = bm
	}
	if ca := safeStrings(e.CustomAttributes); len(ca) > 0 {
		prov["custom_attributes"] = ca
	}
	if e.isProcess() {
		prov["input_count"] = len(e.refs("inputs"))
		prov["output_count"] = len(e.refs("outputs"))
	}
	metadata := map[string]any{"atlas": prov}
	if owners := owners(e.str("owner")); len(owners) > 0 {
		metadata["owners"] = owners
	}

	asset := pluginsdk.Asset{
		Name:      &name,
		MRN:       &id,
		Type:      p.assetType,
		Providers: []string{p.provider},
		Metadata:  metadata,
		Tags:      tags(e),
	}
	if d := description(e); d != "" {
		asset.Description = &d
	}
	return asset
}

// description prefers the description a person wrote in the catalog over the one its hook or scanner brought in.
func description(e *entity) string {
	return firstNonEmpty(e.str("userDescription"), e.str("description"), e.str("comment"))
}

// tags are the classifications assigned to the entity itself and its labels. A classification Atlas propagated along lineage stays on the entity it was assigned to.
func tags(e *entity) []string {
	var out []string
	for _, cl := range e.Classifications {
		if cl.TypeName == "" || cl.EntityGUID != "" && cl.EntityGUID != e.GUID {
			continue
		}
		out = append(out, cl.TypeName)
	}
	for _, l := range e.Labels {
		if l = strings.TrimSpace(l); l != "" {
			out = append(out, l)
		}
	}
	sort.Strings(out)
	return slices.Compact(out)
}

var (
	emailPattern = regexp.MustCompile(`^[^@\s]+@[^@\s]+\.[^@\s]+$`)
	uuidPattern  = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)
)

// owners splits an owner attribute into user names, leaving out email addresses and object IDs: the plugin records people by name only.
func owners(raw string) []string {
	var out []string
	for _, o := range strings.FieldsFunc(raw, func(r rune) bool { return r == ',' || r == ';' }) {
		o = strings.TrimSpace(o)
		if o == "" || emailPattern.MatchString(o) || uuidPattern.MatchString(o) || strings.Contains(o, "@") {
			continue
		}
		out = append(out, o)
	}
	sort.Strings(out)
	return slices.Compact(out)
}

// businessMetadata returns the entity's business metadata without attributes whose name or value suggests a credential.
func (c *collector) businessMetadata(e *entity) map[string]map[string]any {
	out := map[string]map[string]any{}
	for bmName, attrs := range e.BusinessAttributes {
		if containsAny(strings.ToLower(bmName), secretMarkers) {
			continue
		}
		kept := map[string]any{}
		for k, v := range attrs {
			if containsAny(strings.ToLower(k), secretMarkers) {
				continue
			}
			if s, ok := v.(string); ok && embedsSecret(s) {
				continue
			}
			kept[k] = v
		}
		if len(kept) > 0 {
			out[bmName] = kept
		}
	}
	return out
}

// columns returns a table's columns, ordered by position where the catalog records one, with partition keys last.
func (c *collector) columns(e *entity, tableMRN string) []pluginsdk.Column {
	type col struct {
		pos  float64
		hasP bool
		c    pluginsdk.Column
	}
	var regular, partition []col
	read := func(refs []objectID, into *[]col) {
		for _, r := range refs {
			ce := c.entities[r.GUID]
			if ce == nil || ce.deleted() {
				continue
			}
			name := firstNonEmpty(ce.str("name"), r.DisplayText)
			if name == "" {
				continue
			}
			c.columnOf[r.GUID] = columnRef{tableMRN, name}
			nullable := true
			for _, k := range []string{"isNullable", "nullable", "is_nullable"} {
				if b, ok := boolAttr(ce, k); ok {
					nullable = b
					break
				}
			}
			pk, _ := boolAttr(ce, "isPrimaryKey")
			pos, hasPos := numberAttr(ce, "position")
			*into = append(*into, col{pos: pos, hasP: hasPos, c: pluginsdk.Column{
				Name:        name,
				DataType:    firstNonEmpty(ce.str("type"), ce.str("data_type"), ce.str("dataType")),
				Nullable:    nullable,
				PrimaryKey:  pk,
				Description: description(ce),
			}})
		}
	}
	read(e.refs("columns"), &regular)
	read(e.refs("partitionKeys"), &partition)
	sort.SliceStable(regular, func(i, j int) bool {
		if regular[i].hasP && regular[j].hasP {
			return regular[i].pos < regular[j].pos
		}
		return false
	})
	out := make([]pluginsdk.Column, 0, len(regular)+len(partition))
	seen := map[string]bool{}
	for _, cl := range append(regular, partition...) {
		if !seen[cl.c.Name] {
			seen[cl.c.Name] = true
			out = append(out, cl.c)
		}
	}
	return out
}

func boolAttr(e *entity, key string) (bool, bool) {
	raw, ok := e.Attributes[key]
	if !ok {
		return false, false
	}
	var b bool
	if json.Unmarshal(raw, &b) != nil {
		return false, false
	}
	return b, true
}

func numberAttr(e *entity, key string) (float64, bool) {
	raw, ok := e.Attributes[key]
	if !ok {
		return 0, false
	}
	var n float64
	if json.Unmarshal(raw, &n) != nil {
		return 0, false
	}
	return n, true
}

func (c *collector) link(source, target, edgeType string) {
	c.lineage = append(c.lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: edgeType})
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}

// secretMarkers are the parts of an attribute or parameter name that suggest its value is a credential.
var secretMarkers = []string{"password", "passwd", "secret", "token", "credential", "apikey", "api_key", "api-key", "access-key", "accesskey", "access_key", "private-key", "private_key", "connectionstring", "connection_string"}

// driftingParameters are statistics Hive keeps in table parameters. They change as data is written, without the table changing, so they are left out to keep runs idempotent.
var driftingParameters = map[string]bool{
	"numrows": true, "numfiles": true, "totalsize": true, "rawdatasize": true, "numfileserasurecoded": true,
	"transient_lastddltime": true, "last_modified_time": true, "last_modified_by": true, "column_stats_accurate": true,
}

// safeStrings returns the entries worth recording: none whose name marks a credential, whose value embeds one, or that drift between runs.
func safeStrings(in map[string]string) map[string]string {
	out := make(map[string]string, len(in))
	for k, v := range in {
		lk := strings.ToLower(k)
		if driftingParameters[lk] || containsAny(lk, secretMarkers) || embedsSecret(v) {
			continue
		}
		out[k] = v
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

// embedsSecret reports whether a value carries a credential: a URL with a password in it, or a key=value pair named like one.
func embedsSecret(v string) bool {
	lv := strings.ToLower(v)
	for _, p := range []string{"password=", "pwd=", "secret=", "token=", "credential=", "accesskey=", "access_key=", "accountkey=", "sharedaccesssignature="} {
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
