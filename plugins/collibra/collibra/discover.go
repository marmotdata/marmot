package collibra

import (
	"context"
	"errors"
	"fmt"
	"html"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// Attribute type names the plugin reads into fields rather than into the attributes metadata. Collibra's built-in attribute types carry these names.
const (
	attrDescription = "Description"
	attrDefinition  = "Definition"
	attrDataType    = "Technical Data Type"
	attrDataType2   = "Data Type"
	attrNullable    = "Is Nullable"
	attrPrimaryKey  = "Is Primary Key"
	attrPosition    = "Column Position"
)

// item is one asset in scope with what the plugin read about it.
type item struct {
	a     asset
	kind  kind
	attrs []attribute
	tags  []string
	// pl and id are where it lands: id is the final MRN, empty when it is not sent.
	pl placement
	id string
	// table and column are set for a column folded into its table: the table's final MRN and the column's name.
	table, column string
}

// collector reads one Collibra tenant and accumulates what the run sends.
type collector struct {
	cfg    *Config
	client *client

	types       map[string]assetType
	kinds       map[string]kind
	communities map[string]community
	inScope     map[string]bool // community IDs in scope
	domains     []domain
	domainByID  map[string]domain

	items []*item
	byID  map[string]*item
	// byFullName finds an asset by domain ID and full name, to walk up from a column, table or schema.
	byFullName map[string]*item

	responsibilities map[string]map[string][]string
	sent             map[string]bool

	out     []pluginsdk.Asset
	lineage *edgeSet
	terms   []pluginsdk.GlossaryTerm
	notRead []pluginsdk.NotRead
}

func newCollector(cfg *Config, cl *client) *collector {
	return &collector{
		cfg: cfg, client: cl,
		types: map[string]assetType{}, kinds: map[string]kind{}, communities: map[string]community{}, inScope: map[string]bool{},
		domainByID: map[string]domain{}, byID: map[string]*item{}, byFullName: map[string]*item{},
		responsibilities: map[string]map[string][]string{}, sent: map[string]bool{},
		lineage: newEdgeSet(),
	}
}

func (c *collector) run(ctx context.Context) error {
	if err := c.readStructure(ctx); err != nil {
		return err
	}
	if err := c.readAssets(ctx); err != nil {
		return err
	}
	if err := c.readTags(ctx); err != nil {
		return err
	}
	if err := c.readResponsibilities(ctx); err != nil {
		return err
	}
	c.place()
	c.buildContainers()
	c.buildAssets()
	if c.cfg.IncludeLineage || c.cfg.IncludeGlossary {
		if err := c.readRelations(ctx); err != nil {
			return err
		}
	}
	return nil
}

// readStructure reads the asset types, communities and domains, and works out which communities and domains are in scope.
func (c *collector) readStructure(ctx context.Context) error {
	types, err := c.client.assetTypes(ctx)
	if err != nil {
		return fmt.Errorf("listing asset types: %w", err)
	}
	for _, t := range types {
		c.types[t.ID] = t
	}
	communities, err := c.client.communities(ctx)
	if err != nil {
		return fmt.Errorf("listing communities: %w", err)
	}
	for _, cm := range communities {
		c.communities[cm.ID] = cm
	}
	wanted := map[string]bool{}
	for _, n := range c.cfg.Communities {
		if n = strings.TrimSpace(n); n != "" {
			wanted[strings.ToLower(n)] = true
		}
	}
	for n := range wanted {
		if !slices.ContainsFunc(communities, func(cm community) bool { return strings.ToLower(cm.Name) == n }) {
			c.notRead = []pluginsdk.NotRead{{Type: "Community", Reason: "Some communities the pipeline names are not in Collibra, or the login may not view them. If one is gone, take it out of the pipeline."}}
		}
	}
	for _, cm := range communities {
		if len(wanted) == 0 {
			c.inScope[cm.ID] = true
			continue
		}
		for _, anc := range c.chain(cm.ID) {
			if wanted[strings.ToLower(anc.Name)] {
				c.inScope[cm.ID] = true
				break
			}
		}
	}
	domains, err := c.client.domains(ctx)
	if err != nil {
		return fmt.Errorf("listing domains: %w", err)
	}
	for _, d := range domains {
		if c.inScope[d.Community.ID] {
			c.domains = append(c.domains, d)
			c.domainByID[d.ID] = d
		}
	}
	sort.Slice(c.domains, func(i, j int) bool { return c.domains[i].ID < c.domains[j].ID })
	return nil
}

// chain returns a community and its parents, outermost first.
func (c *collector) chain(id string) []community {
	var out []community
	seen := map[string]bool{}
	for id != "" && !seen[id] {
		seen[id] = true
		cm, ok := c.communities[id]
		if !ok {
			break
		}
		out = append(out, cm)
		if cm.Parent == nil {
			break
		}
		id = cm.Parent.ID
	}
	slices.Reverse(out)
	return out
}

// communityPath returns the names of a community and its parents, outermost first.
func (c *collector) communityPath(id string) []string {
	var out []string
	for _, cm := range c.chain(id) {
		out = append(out, cm.Name)
	}
	return out
}

// domainPath returns the names of a domain's communities followed by the domain's own name.
func (c *collector) domainPath(d domain) []string {
	return append(c.communityPath(d.Community.ID), d.Name)
}

// kindOf finds the kind of an asset type from its public ID or the nearest parent type whose public ID the plugin knows.
func (c *collector) kindOf(typeID string) kind {
	if k, ok := c.kinds[typeID]; ok {
		return k
	}
	k := kindOther
	seen := map[string]bool{}
	for id := typeID; id != "" && !seen[id]; {
		seen[id] = true
		t, ok := c.types[id]
		if !ok {
			break
		}
		if known, ok := kindByPublicID[t.PublicID]; ok {
			k = known
			break
		}
		if t.Parent == nil {
			break
		}
		id = t.Parent.ID
	}
	c.kinds[typeID] = k
	return k
}

// readAssets lists the assets of every domain in scope and reads the attributes of those the run uses.
func (c *collector) readAssets(ctx context.Context) error {
	var types []string
	for _, t := range c.cfg.AssetTypes {
		if t = strings.TrimSpace(t); t != "" {
			types = append(types, t)
		}
	}
	for _, d := range c.domains {
		list, err := c.client.assets(ctx, d.ID, types)
		if err != nil {
			return fmt.Errorf("listing the assets of domain %s: %w", d.Name, err)
		}
		for _, a := range list {
			if c.byID[a.ID] != nil {
				continue
			}
			k := c.kindOf(a.Type.ID)
			if k == kindColumn && !c.cfg.IncludeColumns || k == kindBusinessTerm && !c.cfg.IncludeGlossary {
				continue
			}
			it := &item{a: a, kind: k}
			c.items = append(c.items, it)
			c.byID[a.ID] = it
			c.byFullName[a.Domain.ID+"\x00"+a.Name] = it
		}
	}
	sort.Slice(c.items, func(i, j int) bool { return c.items[i].a.ID < c.items[j].a.ID })
	for _, it := range c.items {
		attrs, err := c.client.attributes(ctx, it.a.ID)
		if err != nil {
			return fmt.Errorf("reading the attributes of asset %s: %w", it.a.Name, err)
		}
		sort.SliceStable(attrs, func(i, j int) bool { return attrs[i].ID < attrs[j].ID })
		it.attrs = attrs
	}
	return nil
}

// readTags reads every tag and the assets carrying it, which costs a request per tag rather than one per asset.
func (c *collector) readTags(ctx context.Context) error {
	tags, err := c.client.tags(ctx)
	if err != nil {
		return fmt.Errorf("listing tags: %w", err)
	}
	for _, t := range tags {
		name := strings.TrimSpace(t.Name)
		if name == "" {
			continue
		}
		tagged, err := c.client.taggedAssets(ctx, t.Name)
		if err != nil {
			return fmt.Errorf("listing the assets tagged %s: %w", t.Name, err)
		}
		for _, a := range tagged {
			if it := c.byID[a.ID]; it != nil && !slices.Contains(it.tags, name) {
				it.tags = append(it.tags, name)
			}
		}
	}
	for _, it := range c.items {
		sort.Strings(it.tags)
	}
	return nil
}

// readResponsibilities reads the responsibilities assigned directly to the communities, domains and assets the run sends, and the names of their users and groups. A user is recorded by full name only, and a user with no first or last name is left out rather than named by user name, which is often an email address.
func (c *collector) readResponsibilities(ctx context.Context) error {
	var ids []string
	for id := range c.inScope {
		ids = append(ids, id)
	}
	for _, d := range c.domains {
		ids = append(ids, d.ID)
	}
	for _, it := range c.items {
		if it.kind != kindColumn && it.kind != kindBusinessTerm {
			ids = append(ids, it.a.ID)
		}
	}
	sort.Strings(ids)
	names := map[string]string{}
	for start := 0; start < len(ids); start += batchSize {
		batch := ids[start:min(start+batchSize, len(ids))]
		list, err := c.client.responsibilities(ctx, batch)
		if err != nil {
			return fmt.Errorf("listing responsibilities: %w", err)
		}
		for _, r := range list {
			role := strings.TrimSpace(r.Role.Name)
			if role == "" || r.Owner.ID == "" || r.BaseResource.ID == "" {
				continue
			}
			name, ok := names[r.Owner.ID]
			if !ok {
				name, err = c.ownerName(ctx, r.Owner)
				if err != nil {
					return err
				}
				names[r.Owner.ID] = name
			}
			if name == "" {
				continue
			}
			byRole := c.responsibilities[r.BaseResource.ID]
			if byRole == nil {
				byRole = map[string][]string{}
				c.responsibilities[r.BaseResource.ID] = byRole
			}
			if !slices.Contains(byRole[role], name) {
				byRole[role] = append(byRole[role], name)
				sort.Strings(byRole[role])
			}
		}
	}
	return nil
}

// ownerName returns a user's full name or a group's name. A user or group that no longer exists has no name.
func (c *collector) ownerName(ctx context.Context, owner ref) (string, error) {
	var notFound *apiError
	switch owner.ResourceType {
	case "UserGroup":
		g, err := c.client.userGroup(ctx, owner.ID)
		if errors.As(err, &notFound) && notFound.Status == http.StatusNotFound {
			return "", nil
		}
		if err != nil {
			return "", fmt.Errorf("reading a user group: %w", err)
		}
		return strings.TrimSpace(g.Name), nil
	default:
		u, err := c.client.user(ctx, owner.ID)
		if errors.As(err, &notFound) && notFound.Status == http.StatusNotFound {
			return "", nil
		}
		if err != nil {
			return "", fmt.Errorf("reading a user: %w", err)
		}
		return safeName(u.fullName()), nil
	}
}

// safeName drops a name that is an email address or an ID, so a user whose name fields hold one is not recorded by it.
func safeName(n string) string {
	if n == "" || strings.Contains(n, "@") || uuidPattern.MatchString(n) {
		return ""
	}
	return n
}

var uuidPattern = regexp.MustCompile(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// lookupFold finds a key in a map ignoring case.
func lookupFold(m map[string]string, key string) string {
	if key == "" {
		return ""
	}
	if v, ok := m[key]; ok {
		return strings.TrimSpace(v)
	}
	for k, v := range m {
		if strings.EqualFold(strings.TrimSpace(k), key) {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// attr returns the text of the first attribute of the given type name.
func (it *item) attr(name string) string {
	for _, a := range it.attrs {
		if strings.EqualFold(a.Type.Name, name) {
			if t := strings.TrimSpace(a.text()); t != "" {
				return t
			}
		}
	}
	return ""
}

func (it *item) attrValue(name string) (attribute, bool) {
	for _, a := range it.attrs {
		if strings.EqualFold(a.Type.Name, name) {
			return a, true
		}
	}
	return attribute{}, false
}

// ancestor returns the asset in the same domain whose full name is this one's without its last n levels.
func (c *collector) ancestor(it *item, n int) *item {
	parts := splitFullName(it.a.Name)
	if len(parts) <= n {
		return nil
	}
	return c.byFullName[it.a.Domain.ID+"\x00"+strings.Join(parts[:len(parts)-n], ">")]
}

// technology works out the technology of a technical asset: from connection_technologies by its system, or else from the technology attribute of the asset, the database above it or the system asset.
func (c *collector) technology(it *item) string {
	system := systemOf(it.kind, it.a.Name)
	if t := lookupFold(c.cfg.ConnectionTechnologies, system); t != "" {
		return t
	}
	if t := it.attr(c.cfg.TechnologyAttribute); t != "" {
		return t
	}
	up := map[kind]int{kindSchema: 1, kindTable: 2, kindView: 2, kindColumn: 3}[it.kind]
	if up > 0 {
		if db := c.ancestor(it, up); db != nil {
			if t := db.attr(c.cfg.TechnologyAttribute); t != "" {
				return t
			}
		}
	}
	if system != "" {
		if sys := c.byFullName[it.a.Domain.ID+"\x00"+system]; sys != nil {
			return sys.attr(c.cfg.TechnologyAttribute)
		}
	}
	return ""
}

// place works out where every asset lands, and folds columns into their tables.
func (c *collector) place() {
	for _, it := range c.items {
		switch it.kind {
		case kindBusinessTerm, kindColumn:
			continue
		case kindDatabase, kindSchema, kindTable, kindView:
			if pl, ok := placeNative(it.kind, it.a.Name, c.technology(it)); ok {
				it.pl = pl
				if !pl.skip {
					zone := lookupFold(c.cfg.ConnectionZones, systemOf(it.kind, it.a.Name))
					it.id = pl.mrn.WithZone(zone).String()
				}
				continue
			}
		}
		c.placeOwn(it)
	}
	for _, it := range c.items {
		if it.kind != kindColumn {
			continue
		}
		parent := c.ancestor(it, 1)
		switch {
		case parent != nil && (parent.kind == kindTable || parent.kind == kindView):
			if parent.id != "" {
				it.table, it.column = parent.id, c.displayName(it)
			}
		default:
			c.placeOwn(it)
		}
	}
}

func (c *collector) placeOwn(it *item) {
	d := c.domainByID[it.a.Domain.ID]
	it.pl = placeOwn(it.a.Type.Name, c.domainPath(d), it.a.Name)
	it.id = it.pl.mrn.WithZone(c.cfg.Zone).String()
}

func (c *collector) displayName(it *item) string {
	if n := strings.TrimSpace(it.a.DisplayName); n != "" {
		return n
	}
	parts := splitFullName(it.a.Name)
	return parts[len(parts)-1]
}

// communityMRN and domainMRN name Collibra's own containers.
func (c *collector) communityMRN(id string) string {
	return mrnFor("Community", c.communityPath(id), c.cfg.Zone)
}

func (c *collector) domainMRN(d domain) string {
	return mrnFor("Domain", c.domainPath(d), c.cfg.Zone)
}

// buildContainers sends an asset for every community and domain in scope, with CONTAINS from each community to its sub-communities and domains.
func (c *collector) buildContainers() {
	var ids []string
	for id := range c.inScope {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		cm := c.communities[id]
		m := c.communityMRN(id)
		path := c.communityPath(id)
		meta := map[string]any{"id": cm.ID, "type": "Community"}
		if len(path) > 1 {
			meta["community"] = strings.Join(path[:len(path)-1], "/")
		}
		c.send(c.container(cm.Name, "Community", m, cm.Description, meta, cm.ID))
		if cm.Parent != nil && c.inScope[cm.Parent.ID] {
			c.lineage.add(c.communityMRN(cm.Parent.ID), m, "CONTAINS")
		}
	}
	for _, d := range c.domains {
		m := c.domainMRN(d)
		meta := map[string]any{"id": d.ID, "type": firstNonEmpty(d.Type.Name, "Domain"), "community": strings.Join(c.communityPath(d.Community.ID), "/")}
		c.send(c.container(d.Name, "Domain", m, d.Description, meta, d.ID))
		c.lineage.add(c.communityMRN(d.Community.ID), m, "CONTAINS")
	}
}

func (c *collector) container(name, assetType, id, description string, meta map[string]any, resourceID string) pluginsdk.Asset {
	if r := c.responsibilities[resourceID]; len(r) > 0 {
		meta["responsibilities"] = r
	}
	metadata := map[string]any{"collibra": meta}
	if o := owners(c.responsibilities[resourceID]); len(o) > 0 {
		metadata["owners"] = o
	}
	a := pluginsdk.Asset{Name: &name, MRN: &id, Type: assetType, Providers: []string{providerCollibra}, Metadata: metadata, Tags: []string{}}
	if d := plainText(description); d != "" {
		a.Description = &d
	}
	return a
}

func (c *collector) send(a pluginsdk.Asset) {
	if c.sent[*a.MRN] {
		return
	}
	c.sent[*a.MRN] = true
	c.out = append(c.out, a)
}

// buildAssets sends an asset for every database, schema, table, view and other asset in scope, with its columns, and draws CONTAINS to it from its native parent or, for an asset under Collibra, from its domain.
func (c *collector) buildAssets() {
	columns := map[string][]*item{}
	for _, it := range c.items {
		if it.kind == kindColumn && it.table != "" {
			columns[it.table] = append(columns[it.table], it)
		}
	}
	for _, it := range c.items {
		if it.id == "" || it.kind == kindBusinessTerm || c.sent[it.id] {
			continue
		}
		a := c.newAsset(it)
		if it.pl.native && c.cfg.AttachOnly {
			a.AttachOnly = true
		}
		if cols := c.columns(columns[it.id]); len(cols) > 0 {
			_ = pluginsdk.SetColumns(&a, cols)
		}
		c.send(a)
	}
	for _, it := range c.items {
		if it.id == "" || it.kind == kindBusinessTerm || it.kind == kindColumn && it.table != "" {
			continue
		}
		if !it.pl.native {
			c.lineage.add(c.domainMRN(c.domainByID[it.a.Domain.ID]), it.id, "CONTAINS")
			continue
		}
		for n := 1; n <= 3; n++ {
			if p := c.ancestor(it, n); p != nil && p.pl.native && p.id != "" && p.id != it.id {
				c.lineage.add(p.id, it.id, "CONTAINS")
				break
			}
		}
	}
}

// newAsset builds the asset of one Collibra asset: its name, description, tags, owners and the Collibra metadata.
func (c *collector) newAsset(it *item) pluginsdk.Asset {
	name := c.displayName(it)
	d := c.domainByID[it.a.Domain.ID]
	meta := map[string]any{"id": it.a.ID, "type": it.a.Type.Name, "full_name": it.a.Name, "domain": d.Name, "community": strings.Join(c.communityPath(d.Community.ID), "/")}
	if s := strings.TrimSpace(it.a.Status.Name); s != "" {
		meta["status"] = s
	}
	if attrs := c.attributes(it, attrDescription); len(attrs) > 0 {
		meta["attributes"] = attrs
	}
	if r := c.responsibilities[it.a.ID]; len(r) > 0 {
		meta["responsibilities"] = r
	}
	metadata := map[string]any{"collibra": meta}
	if o := owners(c.responsibilities[it.a.ID]); len(o) > 0 {
		metadata["owners"] = o
	}
	tags := it.tags
	if tags == nil {
		tags = []string{}
	}
	id := it.id
	a := pluginsdk.Asset{Name: &name, MRN: &id, Type: it.pl.assetType, Providers: []string{it.pl.provider}, Metadata: metadata, Tags: tags}
	if desc := plainText(firstNonEmpty(it.attr(attrDescription), it.attr(attrDefinition))); desc != "" {
		a.Description = &desc
	}
	return a
}

// attributes returns an asset's attributes by type name, without the ones given, which the plugin reads into fields, and without any whose name or value suggests a credential. A type set more than once becomes a list.
func (c *collector) attributes(it *item, skip ...string) map[string]any {
	out := map[string]any{}
	for _, a := range it.attrs {
		name := strings.TrimSpace(a.Type.Name)
		if name == "" || slices.ContainsFunc(skip, func(s string) bool { return strings.EqualFold(s, name) }) || containsAny(strings.ToLower(name), secretMarkers) {
			continue
		}
		v := a.value()
		if s, ok := v.(string); ok {
			if embedsSecret(s) {
				continue
			}
			v = plainText(s)
		}
		if v == nil {
			continue
		}
		switch prev := out[name].(type) {
		case nil:
			out[name] = v
		case []any:
			out[name] = append(prev, v)
		default:
			out[name] = []any{prev, v}
		}
	}
	return out
}

// columns turns the Column assets of a table into its columns, ordered by their position attribute and then by name.
func (c *collector) columns(items []*item) []pluginsdk.Column {
	type col struct {
		pos    float64
		hasPos bool
		c      pluginsdk.Column
	}
	var list []col
	for _, it := range items {
		nullable := true
		if a, ok := it.attrValue(attrNullable); ok {
			if b, ok := a.boolean(); ok {
				nullable = b
			}
		}
		var pk bool
		if a, ok := it.attrValue(attrPrimaryKey); ok {
			pk, _ = a.boolean()
		}
		var pos float64
		var hasPos bool
		if a, ok := it.attrValue(attrPosition); ok {
			pos, hasPos = a.number()
		}
		list = append(list, col{pos: pos, hasPos: hasPos, c: pluginsdk.Column{
			Name:        it.column,
			DataType:    firstNonEmpty(it.attr(attrDataType), it.attr(attrDataType2)),
			Nullable:    nullable,
			PrimaryKey:  pk,
			Description: plainText(it.attr(attrDescription)),
		}})
	}
	sort.SliceStable(list, func(i, j int) bool {
		a, b := list[i], list[j]
		if a.hasPos != b.hasPos {
			return a.hasPos
		}
		if a.hasPos && a.pos != b.pos {
			return a.pos < b.pos
		}
		return a.c.Name < b.c.Name
	})
	out := make([]pluginsdk.Column, 0, len(list))
	seen := map[string]bool{}
	for _, cl := range list {
		if cl.c.Name != "" && !seen[cl.c.Name] {
			seen[cl.c.Name] = true
			out = append(out, cl.c)
		}
	}
	return out
}

// owners are the names holding a role with owner in its name, such as Owner or Business Owner.
func owners(byRole map[string][]string) []string {
	var out []string
	for role, names := range byRole {
		if strings.Contains(strings.ToLower(role), "owner") {
			out = append(out, names...)
		}
	}
	sort.Strings(out)
	return slices.Compact(out)
}

var (
	tagPattern   = regexp.MustCompile(`<[^>]*>`)
	spacePattern = regexp.MustCompile(`\s+`)
)

// plainText turns Collibra's rich text, which is HTML, into plain text.
func plainText(s string) string {
	if strings.ContainsAny(s, "<&") {
		s = html.UnescapeString(tagPattern.ReplaceAllString(s, " "))
	}
	return strings.TrimSpace(spacePattern.ReplaceAllString(s, " "))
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
var secretMarkers = []string{"password", "passwd", "secret", "token", "credential", "apikey", "api key", "api_key", "api-key", "access key", "access-key", "accesskey", "access_key", "private key", "private-key", "private_key", "connection string", "connectionstring", "connection_string"}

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
