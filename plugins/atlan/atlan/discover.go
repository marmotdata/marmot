package atlan

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/mrn"
)

// excludedTypes never become assets of their own: columns come with their table, processes are read through the assets they connect, and connections are read on their own.
var excludedTypes = []string{typeColumn, typeProcess, typeColumnProcess, typeBIProcess, typeConnection}

// assetAttributes are the attributes read for every connection, asset and process, before custom metadata.
var assetAttributes = []string{
	"name", "qualifiedName", "connectorName", "connectionQualifiedName", "category",
	"description", "userDescription", "certificateStatus", "certificateStatusMessage",
	"ownerUsers", "ownerGroups", "meanings", "host", "port",
	"inputToProcesses", "outputFromProcesses", "inputs", "outputs", "columnProcesses", "process",
}

var columnAttributes = []string{"name", "qualifiedName", "dataType", "order", "isNullable", "isPrimary", "description", "userDescription"}

// customMetadataSet is one custom metadata definition: its display name and those of its live attributes, by Atlan's internal IDs.
type customMetadataSet struct {
	name  string
	attrs map[string]string
}

// collector reads one Atlan tenant and accumulates what the run sends.
type collector struct {
	cfg    *Config
	client *client

	tagNames map[string]string
	cmSets   map[string]customMetadataSet

	connections map[string]*entity // by qualified name
	hosts       map[string]string  // connection qualified name -> host:port
	entities    map[string]*entity // assets in scope, by GUID
	byQN        map[string]*entity // assets in scope, by qualified name
	columns     map[string][]*entity
	processes   map[string]*entity // processes and column processes read, by GUID

	assetByGUID map[string]string
	mrnByQN     map[string]string
	sent        map[string]bool
	columnOf    map[string]columnRef // column GUID or qualified name -> its table and name

	assets  []pluginsdk.Asset
	lineage []pluginsdk.LineageEdge
	terms   []pluginsdk.GlossaryTerm
}

type columnRef struct{ table, name string }

func newCollector(cfg *Config, cl *client) *collector {
	return &collector{
		cfg: cfg, client: cl,
		tagNames: map[string]string{}, cmSets: map[string]customMetadataSet{},
		connections: map[string]*entity{}, hosts: map[string]string{},
		entities: map[string]*entity{}, byQN: map[string]*entity{}, columns: map[string][]*entity{}, processes: map[string]*entity{},
		assetByGUID: map[string]string{}, mrnByQN: map[string]string{}, sent: map[string]bool{}, columnOf: map[string]columnRef{},
	}
}

func (c *collector) run(ctx context.Context) error {
	if err := c.readTypedefs(ctx); err != nil {
		return err
	}
	attrs := c.attributes()

	conns, err := c.client.search(ctx, c.connectionQuery(), attrs)
	if err != nil {
		return fmt.Errorf("searching connections: %w", err)
	}
	for i := range conns {
		e := &conns[i]
		if e.deleted() || e.str("qualifiedName") == "" {
			continue
		}
		qn := e.str("qualifiedName")
		c.connections[qn] = e
		if host := strings.ToLower(e.str("host")); host != "" {
			if port, ok := e.number("port"); ok && port > 0 {
				c.hosts[qn] = net.JoinHostPort(host, strconv.Itoa(int(port)))
			}
		}
	}

	found, err := c.client.search(ctx, c.assetQuery(), attrs)
	if err != nil {
		return fmt.Errorf("searching assets: %w", err)
	}
	for i := range found {
		e := &found[i]
		if e.deleted() || e.GUID == "" || e.str("qualifiedName") == "" || slices.Contains(excludedTypes, e.TypeName) {
			continue
		}
		c.entities[e.GUID] = e
		c.byQN[e.str("qualifiedName")] = e
	}

	if c.cfg.IncludeColumns {
		cols, err := c.client.search(ctx, c.scoped(termQuery("__typeName.keyword", typeColumn)), columnAttributes)
		if err != nil {
			return fmt.Errorf("searching columns: %w", err)
		}
		for i := range cols {
			col := &cols[i]
			qn := col.str("qualifiedName")
			if col.deleted() || qn == "" {
				continue
			}
			if parent := parentQN(qn); c.byQN[parent] != nil {
				c.columns[parent] = append(c.columns[parent], col)
			}
		}
	}

	if c.cfg.IncludeLineage {
		if err := c.readProcesses(ctx, attrs); err != nil {
			return err
		}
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

// readTypedefs reads the Atlan tag and custom metadata definitions, which give the display names of the internal IDs assets carry.
func (c *collector) readTypedefs(ctx context.Context) error {
	tags, err := c.client.typedefs(ctx, "CLASSIFICATION")
	if err != nil {
		return fmt.Errorf("reading Atlan tag definitions: %w", err)
	}
	for _, d := range tags.ClassificationDefs {
		if d.Name != "" {
			c.tagNames[d.Name] = firstNonEmpty(d.DisplayName, d.Name)
		}
	}
	cms, err := c.client.typedefs(ctx, "BUSINESS_METADATA")
	if err != nil {
		return fmt.Errorf("reading custom metadata definitions: %w", err)
	}
	for _, d := range cms.BusinessMetadataDefs {
		set := customMetadataSet{name: firstNonEmpty(d.DisplayName, d.Name), attrs: map[string]string{}}
		for _, a := range d.AttributeDefs {
			if a.Name != "" && !a.archived() {
				set.attrs[a.Name] = firstNonEmpty(a.DisplayName, a.Name)
			}
		}
		if d.Name != "" && len(set.attrs) > 0 {
			c.cmSets[d.Name] = set
		}
	}
	return nil
}

// attributes are the asset attributes with every live custom metadata attribute, which a search returns only when asked for by set and attribute ID.
func (c *collector) attributes() []string {
	out := slices.Clone(assetAttributes)
	var cm []string
	for setID, set := range c.cmSets {
		for attrID := range set.attrs {
			cm = append(cm, setID+"."+attrID)
		}
	}
	sort.Strings(cm)
	return append(out, cm...)
}

func termQuery(field, value string) map[string]any {
	return map[string]any{"term": map[string]any{field: value}}
}

func termsQuery(field string, values []string) map[string]any {
	return map[string]any{"terms": map[string]any{field: values}}
}

var activeOnly = termQuery("__state", "ACTIVE")

// scoped returns a query for active assets matching the given filters, within the configured connections.
func (c *collector) scoped(filters ...map[string]any) map[string]any {
	all := append([]any{activeOnly}, toAny(filters)...)
	if len(c.cfg.Connections) > 0 {
		all = append(all, termsQuery("connectionQualifiedName", c.cfg.Connections))
	}
	return map[string]any{"bool": map[string]any{"filter": all}}
}

func toAny(in []map[string]any) []any {
	out := make([]any, len(in))
	for i, m := range in {
		out[i] = m
	}
	return out
}

func (c *collector) connectionQuery() map[string]any {
	filters := []any{activeOnly, termQuery("__typeName.keyword", typeConnection)}
	if len(c.cfg.Connections) > 0 {
		filters = append(filters, termsQuery("qualifiedName", c.cfg.Connections))
	}
	return map[string]any{"bool": map[string]any{"filter": filters}}
}

// assetQuery finds the assets in scope: every active asset that belongs to a connection, of the configured types, also matching the configured query.
func (c *collector) assetQuery() map[string]any {
	filters := []map[string]any{{"exists": map[string]any{"field": "connectionQualifiedName"}}}
	if len(c.cfg.TypeNames) > 0 {
		filters = append(filters, termsQuery("__typeName.keyword", c.cfg.TypeNames))
	}
	q := c.scoped(filters...)
	b := q["bool"].(map[string]any)
	b["must_not"] = []any{termsQuery("__typeName.keyword", excludedTypes)}
	if c.cfg.DSLQuery != "" {
		var user map[string]any
		_ = json.Unmarshal([]byte(c.cfg.DSLQuery), &user) // checked in parseConfig
		b["must"] = []any{user}
	}
	return q
}

// byGUID reads the active assets with the given GUIDs, in batches.
func (c *collector) byGUID(ctx context.Context, guids []string, attrs []string) ([]entity, error) {
	sort.Strings(guids)
	guids = slices.Compact(guids)
	var out []entity
	for start := 0; start < len(guids); start += guidBatch {
		batch := guids[start:min(start+guidBatch, len(guids))]
		q := map[string]any{"bool": map[string]any{"filter": []any{activeOnly, termsQuery("__guid", batch)}}}
		found, err := c.client.search(ctx, q, attrs)
		if err != nil {
			return nil, err
		}
		out = append(out, found...)
	}
	return out, nil
}

// readProcesses reads the processes that read or write the assets in scope, then the column processes of those processes.
func (c *collector) readProcesses(ctx context.Context, attrs []string) error {
	var guids []string
	for _, g := range c.sortedScope() {
		e := c.entities[g]
		for _, r := range append(e.refs("inputToProcesses"), e.refs("outputFromProcesses")...) {
			if r.GUID != "" {
				guids = append(guids, r.GUID)
			}
		}
	}
	procs, err := c.byGUID(ctx, guids, attrs)
	if err != nil {
		return fmt.Errorf("reading processes: %w", err)
	}
	var columnProcs []string
	for i := range procs {
		p := &procs[i]
		if p.deleted() || p.GUID == "" {
			continue
		}
		c.processes[p.GUID] = p
		for _, r := range p.refs("columnProcesses") {
			if r.GUID != "" {
				columnProcs = append(columnProcs, r.GUID)
			}
		}
	}
	if len(columnProcs) == 0 {
		return nil
	}
	cps, err := c.byGUID(ctx, columnProcs, attrs)
	if err != nil {
		return fmt.Errorf("reading column processes: %w", err)
	}
	for i := range cps {
		if cp := &cps[i]; !cp.deleted() && cp.GUID != "" {
			c.processes[cp.GUID] = cp
		}
	}
	return nil
}

// sortedScope returns the GUIDs of the assets in scope in a fixed order.
func (c *collector) sortedScope() []string {
	out := make([]string, 0, len(c.entities))
	for g := range c.entities {
		out = append(out, g)
	}
	sort.Strings(out)
	return out
}

// parentQN is the qualified name of what contains an asset: the table of a column, the schema of a table, the connection of a database.
func parentQN(qn string) string {
	i := strings.LastIndex(qn, "/")
	if i <= 0 {
		return ""
	}
	return qn[:i]
}

func (c *collector) placeEntity(e *entity) (placement, string) {
	p := place(e.TypeName, e.str("qualifiedName"), e.str("name"))
	return p, c.finalMRN(p)
}

// placeRef maps a reference to the MRN its asset has or would have: the asset it was sent as, or else its type and qualified name.
func (c *collector) placeRef(r ref) (string, bool) {
	if m, ok := c.assetByGUID[r.GUID]; ok {
		return m, true
	}
	qn := r.qualifiedName()
	if m, ok := c.mrnByQN[qn]; ok {
		return m, true
	}
	if qn == "" || r.TypeName == "" {
		return "", false
	}
	return c.finalMRN(place(r.TypeName, qn, r.name())), true
}

// finalMRN puts a placement in its zone. A native MRN goes in the zone connection_zones gives its connection, by qualified name or name, or else carries the connection's host and port as a host hint, which Marmot resolves through the native plugin's zone binding; with neither it takes no zone. Atlan's own assets take the pipeline's zone.
func (c *collector) finalMRN(p placement) string {
	if !p.native {
		return p.mrn.WithZone(c.cfg.Zone).String()
	}
	return c.nativeZone(p.connection, p.mrn)
}

func (c *collector) nativeZone(connection string, m mrn.MRN) string {
	keys := []string{connection}
	if conn := c.connections[connection]; conn != nil && conn.str("name") != "" {
		keys = append(keys, conn.str("name"))
	}
	for _, k := range keys {
		if zone := strings.TrimSpace(c.cfg.ConnectionZones[k]); k != "" && zone != "" {
			return m.WithZone(zone).String()
		}
	}
	return m.WithHost(c.hosts[connection]).String()
}

// buildAssets sends an asset for every connection and every asset in scope, then draws CONTAINS from each asset to what its qualified name says it holds.
func (c *collector) buildAssets() {
	var list []*entity
	if len(c.cfg.TypeNames) == 0 || slices.Contains(c.cfg.TypeNames, typeConnection) {
		qns := make([]string, 0, len(c.connections))
		for qn := range c.connections {
			qns = append(qns, qn)
		}
		sort.Strings(qns)
		for _, qn := range qns {
			list = append(list, c.connections[qn])
		}
	}
	for _, g := range c.sortedScope() {
		list = append(list, c.entities[g])
	}

	var children []*entity
	for _, e := range list {
		p, id := c.placeEntity(e)
		qn := e.str("qualifiedName")
		if c.sent[id] {
			// Two Atlan assets naming one object, such as a table catalogued by two connections mapped to one zone, are sent once.
			c.assetByGUID[e.GUID] = id
			c.mrnByQN[qn] = id
			continue
		}
		asset := c.newAsset(e, p, id)
		if c.cfg.AttachOnly && p.native {
			asset.AttachOnly = true
		}
		if cols := c.columnsOf(qn, id); len(cols) > 0 {
			_ = pluginsdk.SetColumns(&asset, cols)
		}
		c.assets = append(c.assets, asset)
		c.assetByGUID[e.GUID] = id
		c.mrnByQN[qn] = id
		c.sent[id] = true
		children = append(children, e)
	}
	for _, e := range children {
		child := c.mrnByQN[e.str("qualifiedName")]
		if parent, ok := c.mrnByQN[parentQN(e.str("qualifiedName"))]; ok && parent != child {
			c.link(parent, child, "CONTAINS")
		}
	}
}

// newAsset builds the asset of an Atlan asset: its name, description, tags, owners and the Atlan metadata.
func (c *collector) newAsset(e *entity, p placement, id string) pluginsdk.Asset {
	qn := e.str("qualifiedName")
	name := firstNonEmpty(e.str("name"), qn)
	_, connector, _ := splitQN(qn)

	prov := map[string]any{"type_name": e.TypeName, "qualified_name": qn, "guid": e.GUID}
	if v := firstNonEmpty(e.str("connectorName"), connector); v != "" {
		prov["connector_name"] = v
	}
	if v := firstNonEmpty(e.str("connectionQualifiedName"), p.connection); v != "" && v != qn {
		prov["connection_qualified_name"] = v
	}
	if e.TypeName == typeConnection && e.str("category") != "" {
		prov["connection_category"] = e.str("category")
	}
	if v := e.str("certificateStatus"); v != "" {
		prov["certificate_status"] = v
		if m := e.str("certificateStatusMessage"); m != "" {
			prov["certificate_message"] = m
		}
	}
	if cm := c.customMetadata(e); len(cm) > 0 {
		prov["custom_metadata"] = cm
	}
	if e.TypeName == typeProcess || e.TypeName == typeBIProcess {
		prov["input_count"] = len(e.refs("inputs"))
		prov["output_count"] = len(e.refs("outputs"))
	}
	metadata := map[string]any{"atlan": prov}
	if owners := people(e.strings("ownerUsers")); len(owners) > 0 {
		metadata["owners"] = owners
	}
	if groups := people(e.strings("ownerGroups")); len(groups) > 0 {
		metadata["owner_groups"] = groups
	}

	asset := pluginsdk.Asset{
		Name:      &name,
		MRN:       &id,
		Type:      p.assetType,
		Providers: []string{p.provider},
		Metadata:  metadata,
		Tags:      c.tags(e),
	}
	if d := description(e); d != "" {
		asset.Description = &d
	}
	return asset
}

// description prefers the description a person wrote in Atlan over the one crawled from the source.
func description(e *entity) string {
	return firstNonEmpty(e.str("userDescription"), e.str("description"))
}

// tags are the display names of the Atlan tags assigned to the asset itself. A tag Atlan propagated from another asset stays on the asset it was assigned to, and a tag whose definition the token cannot read is left out rather than shown by its internal ID.
func (c *collector) tags(e *entity) []string {
	var out []string
	for _, cl := range e.Classifications {
		if cl.EntityGUID != "" && cl.EntityGUID != e.GUID {
			continue
		}
		if n, ok := c.tagNames[cl.TypeName]; ok {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return slices.Compact(out)
}

var uuidPattern = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// people keeps user and group names, leaving out email addresses and IDs: the plugin records people by name only.
func people(in []string) []string {
	var out []string
	for _, p := range in {
		p = strings.TrimSpace(p)
		if p == "" || strings.Contains(p, "@") || uuidPattern.MatchString(p) {
			continue
		}
		out = append(out, p)
	}
	sort.Strings(out)
	return slices.Compact(out)
}

// customMetadata returns the asset's custom metadata by set and attribute display name, without unknown or archived attributes or any whose name or value suggests a credential.
func (c *collector) customMetadata(e *entity) map[string]map[string]any {
	out := map[string]map[string]any{}
	for setID, values := range e.BusinessAttributes {
		set, ok := c.cmSets[setID]
		if !ok || containsAny(strings.ToLower(set.name), secretMarkers) {
			continue
		}
		kept := map[string]any{}
		for attrID, v := range values {
			name, ok := set.attrs[attrID]
			if !ok || v == nil || containsAny(strings.ToLower(name), secretMarkers) {
				continue
			}
			if s, ok := v.(string); ok && embedsSecret(s) {
				continue
			}
			kept[name] = v
		}
		if len(kept) > 0 {
			out[set.name] = kept
		}
	}
	return out
}

// columnsOf returns the columns of the asset with a qualified name, in Atlan's order, and records where each column lives for column lineage.
func (c *collector) columnsOf(qn, tableMRN string) []pluginsdk.Column {
	cols := c.columns[qn]
	sort.SliceStable(cols, func(i, j int) bool {
		a, aok := cols[i].number("order")
		b, bok := cols[j].number("order")
		if aok && bok && a != b {
			return a < b
		}
		if aok != bok {
			return aok
		}
		return cols[i].str("name") < cols[j].str("name")
	})
	var out []pluginsdk.Column
	seen := map[string]bool{}
	for _, col := range cols {
		name := col.str("name")
		if name == "" || seen[name] {
			continue
		}
		seen[name] = true
		ref := columnRef{tableMRN, name}
		c.columnOf[col.GUID] = ref
		c.columnOf[col.str("qualifiedName")] = ref
		nullable := true
		if b, ok := col.boolean("isNullable"); ok {
			nullable = b
		}
		pk, _ := col.boolean("isPrimary")
		out = append(out, pluginsdk.Column{
			Name:        name,
			DataType:    col.str("dataType"),
			Nullable:    nullable,
			PrimaryKey:  pk,
			Description: description(col),
		})
	}
	return out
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

// secretMarkers are the parts of an attribute name that suggest its value is a credential.
var secretMarkers = []string{"password", "passwd", "secret", "token", "credential", "apikey", "api key", "api_key", "api-key", "access key", "access-key", "accesskey", "access_key", "private key", "private-key", "private_key", "connectionstring", "connection string", "connection_string"}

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
