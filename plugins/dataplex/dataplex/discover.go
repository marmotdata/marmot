package dataplex

import (
	"context"
	"fmt"
	"html"
	"regexp"
	"slices"
	"sort"
	"strings"

	"cloud.google.com/go/dataplex/apiv1/dataplexpb"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/structpb"
)

// collector reads the configured projects and locations and accumulates what the run sends.
type collector struct {
	cfg    *Config
	client api

	// entries are the entries read, in the order they were read, and byName the asset MRN each was sent as, keyed by entry name.
	entries []scopedEntry
	byName  map[string]string
	// byFQN is the asset MRN of each imported entry by its fully qualified name, which lineage refers to entries by.
	byFQN map[string]string
	sent  map[string]bool

	// termNames is the Marmot name of every glossary term read, by its project-free resource name, pending the terms whose links are still to be read, and resolved the asset MRN of each entry outside the run a term links to.
	termNames map[string]string
	pending   []pendingTerm
	resolved  map[string]string

	assets  []pluginsdk.Asset
	lineage []pluginsdk.LineageEdge
	terms   []pluginsdk.GlossaryTerm
}

// scopedEntry is an entry with where it was read from.
type scopedEntry struct {
	entry             *dataplexpb.Entry
	project, location string
	group, id         string
}

func newCollector(cfg *Config, cl api) *collector {
	return &collector{
		cfg: cfg, client: cl,
		byName: map[string]string{}, byFQN: map[string]string{}, sent: map[string]bool{},
		termNames: map[string]string{}, resolved: map[string]string{},
	}
}

func (c *collector) run(ctx context.Context) error {
	for _, project := range c.cfg.ProjectIDs {
		for _, location := range c.cfg.Locations {
			if err := c.readLocation(ctx, project, location); err != nil {
				return err
			}
		}
	}
	c.linkParents()
	if c.cfg.IncludeLineage {
		if err := c.buildLineage(ctx); err != nil {
			return err
		}
	}
	if c.cfg.IncludeGlossary {
		for _, project := range c.cfg.ProjectIDs {
			for _, location := range c.cfg.Locations {
				if err := c.buildGlossaries(ctx, project, location); err != nil {
					return err
				}
			}
		}
		if err := c.finishTerms(ctx); err != nil {
			return err
		}
	}
	return nil
}

// dataplexGroup is the system entry group that holds glossaries, terms and lakes, which the plugin reads through the glossary API instead.
const dataplexGroup = "@dataplex"

// readLocation reads the entry groups of one project and location and the entries in them.
func (c *collector) readLocation(ctx context.Context, project, location string) error {
	parent := fmt.Sprintf("projects/%s/locations/%s", project, location)
	groups, err := c.client.listEntryGroups(ctx, parent)
	if err != nil {
		return fmt.Errorf("listing entry groups in %s: %w", parent, err)
	}
	listed := map[string]*dataplexpb.EntryGroup{}
	var ids []string
	for _, g := range groups {
		id := lastSegment(g.GetName())
		if id == "" || listed[id] != nil {
			continue
		}
		listed[id] = g
		if len(c.cfg.EntryGroups) == 0 && id != dataplexGroup {
			ids = append(ids, id)
		}
	}
	explicit := len(c.cfg.EntryGroups) > 0
	if explicit {
		ids = c.cfg.EntryGroups
	}
	sort.Strings(ids)

	for _, id := range ids {
		groupName := parent + "/entryGroups/" + id
		if g := listed[id]; g != nil {
			groupName = g.GetName()
		}
		entries, err := c.client.listEntries(ctx, groupName)
		if explicit && listed[id] == nil && strings.HasPrefix(id, "@") && status.Code(err) == codes.NotFound {
			// Dataplex makes a system entry group only in the locations where the system has resources.
			continue
		}
		if err != nil {
			return fmt.Errorf("listing entries of %s: %w", groupName, err)
		}
		var groupMRN string
		if !strings.HasPrefix(id, "@") {
			groupMRN = c.entryGroupAsset(listed[id], project, location, id, groupName)
		}
		sort.Slice(entries, func(i, j int) bool { return entries[i].GetName() < entries[j].GetName() })
		for _, e := range entries {
			full, err := c.client.getEntry(ctx, e.GetName())
			if err != nil {
				return fmt.Errorf("reading entry %s: %w", e.GetName(), err)
			}
			se := scopedEntry{entry: full, project: project, location: location, group: id, id: entryID(full.GetName())}
			assetMRN := c.entryAsset(se)
			if assetMRN != "" && groupMRN != "" {
				c.link(groupMRN, assetMRN, "CONTAINS")
			}
		}
	}
	return nil
}

// entryGroupAsset sends the asset of a custom entry group and returns its MRN.
func (c *collector) entryGroupAsset(g *dataplexpb.EntryGroup, project, location, id, name string) string {
	m := c.cfg.AssetMRN("EntryGroup", providerDataplex, project, location, id)
	if c.sent[m] {
		return m
	}
	display := firstNonEmpty(g.GetDisplayName(), id)
	prov := map[string]any{"entry_name": name, "entry_group": id, "project": project, "location": location}
	if labels := safeStrings(g.GetLabels()); len(labels) > 0 {
		prov["labels"] = labels
	}
	asset := pluginsdk.Asset{Name: &display, MRN: &m, Type: "EntryGroup", Providers: []string{providerDataplex}, Metadata: map[string]any{"dataplex": prov}}
	if d := strings.TrimSpace(g.GetDescription()); d != "" {
		asset.Description = &d
	}
	c.assets = append(c.assets, asset)
	c.sent[m] = true
	return m
}

// entryAsset sends the asset of an entry and returns its MRN, or "" when the entry was already sent under the same MRN.
func (c *collector) entryAsset(se scopedEntry) string {
	e := se.entry
	fqn := e.GetFullyQualifiedName()
	var (
		m         string
		assetType string
		provider  string
		native    bool
	)
	if p, ok := place(fqn, e.GetEntryType(), false); ok {
		m, assetType, provider, native = c.nativeMRN(p), p.assetType, p.provider, true
	} else {
		assetType = assetTypeOf(firstNonEmpty(genericType(e), entryTypeID(e.GetEntryType())))
		provider = providerDataplex
		m = c.cfg.AssetMRN(assetType, providerDataplex, se.project, se.location, se.group, se.id)
	}
	c.byName[nameKey(e.GetName())] = m
	if fqn != "" {
		c.byFQN[fqn] = m
	}
	c.entries = append(c.entries, se)
	if c.sent[m] {
		return ""
	}

	name := firstNonEmpty(e.GetEntrySource().GetDisplayName(), lastFQNSegment(fqn), se.id)
	prov := map[string]any{
		"entry_name":  e.GetName(),
		"entry_type":  e.GetEntryType(),
		"entry_group": se.group,
		"project":     se.project,
		"location":    se.location,
	}
	if fqn != "" {
		prov["fully_qualified_name"] = fqn
	}
	src := e.GetEntrySource()
	for k, v := range map[string]string{"system": src.GetSystem(), "platform": src.GetPlatform(), "resource": src.GetResource()} {
		if v = strings.TrimSpace(v); v != "" {
			prov[k] = v
		}
	}
	if labels := safeStrings(src.GetLabels()); len(labels) > 0 {
		prov["labels"] = labels
	}
	if custom := customAspects(e); len(custom) > 0 {
		prov["aspects"] = custom
	}
	metadata := map[string]any{"dataplex": prov}
	if owners := contactNames(e); len(owners) > 0 {
		metadata["owners"] = owners
	}

	asset := pluginsdk.Asset{Name: &name, MRN: &m, Type: assetType, Providers: []string{provider}, Metadata: metadata}
	if native && c.cfg.AttachOnly {
		asset.AttachOnly = true
	}
	if d := description(e); d != "" {
		asset.Description = &d
	}
	if cols := columns(e); len(cols) > 0 {
		_ = pluginsdk.SetColumns(&asset, cols)
	}
	c.assets = append(c.assets, asset)
	c.sent[m] = true
	return m
}

// linkParents draws CONTAINS from each entry's parent entry, such as a BigQuery dataset, to the entry, when both were imported.
func (c *collector) linkParents() {
	for _, se := range c.entries {
		parent := se.entry.GetParentEntry()
		if parent == "" {
			continue
		}
		pm, ok := c.byName[nameKey(parent)]
		m := c.byName[nameKey(se.entry.GetName())]
		if ok && pm != m {
			c.link(pm, m, "CONTAINS")
		}
	}
}

// nativeMRN puts a native placement in its zone: the one system_zones gives its project, else its system; else a system outside Google Cloud carries its address as a host hint, which Marmot resolves through the native plugin's zone binding; with neither it takes no zone.
func (c *collector) nativeMRN(p placement) string {
	for _, key := range []string{p.project, p.system} {
		if key == "" {
			continue
		}
		if zone := strings.TrimSpace(c.cfg.SystemZones[key]); zone != "" {
			return p.mrn.WithZone(zone).String()
		}
	}
	return p.mrn.WithHost(p.host).String()
}

func (c *collector) link(source, target, edgeType string) {
	for _, l := range c.lineage {
		if l.Source == source && l.Target == target && l.Type == edgeType {
			return
		}
	}
	c.lineage = append(c.lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: edgeType})
}

// Dataplex's system aspect types, which live in the dataplex-types project.
const (
	aspectSchema       = "schema"
	aspectOverview     = "overview"
	aspectContacts     = "contacts"
	aspectDescriptions = "descriptions"
	aspectGeneric      = "generic"
	dataplexTypes      = "dataplex-types"
)

// aspectKey splits an aspect map key, project.location.aspectType[@path], into its project and aspect type ID.
func aspectKey(key string) (project, typeID string, onPath bool) {
	if i := strings.Index(key, "@"); i >= 0 {
		key, onPath = key[:i], true
	}
	parts := strings.Split(key, ".")
	if len(parts) < 3 {
		return "", key, onPath
	}
	return strings.Join(parts[:len(parts)-2], "."), parts[len(parts)-1], onPath
}

// systemAspectTypes are the aspect types Dataplex itself defines and attaches. They are read into fields of their own or left out: storage, usage and the scan results change as data is written, so recording them would change the asset on every run.
var systemAspectTypes = map[string]bool{
	aspectSchema: true, aspectOverview: true, aspectContacts: true, aspectDescriptions: true, aspectGeneric: true,
	"storage": true, "usage": true, "data-quality-scorecard": true, "data-profile": true, "data-quality": true,
}

// isSystemAspect reports whether an aspect is one of Dataplex's own: its type lives in the dataplex-types project, which a response may also name by number.
func isSystemAspect(key string, a *dataplexpb.Aspect) bool {
	project, typeID, _ := aspectKey(key)
	if project == dataplexTypes || strings.HasPrefix(a.GetAspectType(), "projects/"+dataplexTypes+"/") {
		return true
	}
	return isNumber(project) && systemAspectTypes[typeID]
}

// systemAspect returns the entry's own (not column-level) aspect of a Dataplex system type.
func systemAspect(e *dataplexpb.Entry, typeID string) *structpb.Struct {
	keys := make([]string, 0, len(e.GetAspects()))
	for k := range e.GetAspects() {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		a := e.GetAspects()[k]
		_, id, onPath := aspectKey(k)
		if id == typeID && !onPath && a.GetPath() == "" && isSystemAspect(k, a) {
			return a.GetData()
		}
	}
	return nil
}

func genericType(e *dataplexpb.Entry) string {
	return str(systemAspect(e, aspectGeneric), "type")
}

// customAspects returns the entry's custom aspects by aspect type ID, without fields that suggest a credential. Column-level aspects are left out.
func customAspects(e *dataplexpb.Entry) map[string]any {
	out := map[string]any{}
	for k, a := range e.GetAspects() {
		_, id, onPath := aspectKey(k)
		if onPath || a.GetPath() != "" || isSystemAspect(k, a) {
			continue
		}
		if containsAny(strings.ToLower(id), secretMarkers) {
			continue
		}
		if v, ok := scrub(a.GetData().AsMap()).(map[string]any); ok && len(v) > 0 {
			out[id] = v
		}
	}
	return out
}

// scrub drops every map key that suggests a credential and every string that embeds one.
func scrub(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := map[string]any{}
		for k, val := range x {
			if containsAny(strings.ToLower(k), secretMarkers) {
				continue
			}
			if s := scrub(val); s != nil {
				out[k] = s
			}
		}
		return out
	case []any:
		var out []any
		for _, val := range x {
			if s := scrub(val); s != nil {
				out = append(out, s)
			}
		}
		return out
	case string:
		if embedsSecret(x) {
			return nil
		}
		return x
	default:
		return v
	}
}

// description prefers the overview a person wrote in Dataplex, then the descriptions aspect, then the description the source system gave.
func description(e *dataplexpb.Entry) string {
	if ov := systemAspect(e, aspectOverview); ov != nil {
		content := str(ov, "content")
		if !strings.EqualFold(str(ov, "contentType"), "MARKDOWN") {
			content = htmlToText(content)
		}
		if content = strings.TrimSpace(content); content != "" {
			return content
		}
	}
	if d := strings.TrimSpace(str(systemAspect(e, aspectDescriptions), "description")); d != "" {
		return d
	}
	return strings.TrimSpace(e.GetEntrySource().GetDescription())
}

var (
	breakTags = regexp.MustCompile(`(?i)<\s*(br|/p|/div|/li|/h[1-6])\s*/?>`)
	anyTag    = regexp.MustCompile(`<[^>]*>`)
	blankRuns = regexp.MustCompile(`\n{3,}`)
)

// htmlToText turns the rich text of an overview aspect into plain text.
func htmlToText(s string) string {
	s = breakTags.ReplaceAllString(s, "\n")
	s = anyTag.ReplaceAllString(s, "")
	s = html.UnescapeString(s)
	lines := strings.Split(s, "\n")
	for i := range lines {
		lines[i] = strings.Join(strings.Fields(lines[i]), " ")
	}
	return strings.TrimSpace(blankRuns.ReplaceAllString(strings.Join(lines, "\n"), "\n\n"))
}

// columns reads the schema aspect, with nested fields named parent.child, and fills descriptions the schema lacks from the descriptions aspect.
func columns(e *dataplexpb.Entry) []pluginsdk.Column {
	schema := systemAspect(e, aspectSchema)
	if schema == nil {
		return nil
	}
	descs := map[string]string{}
	var readDescs func(list []any, prefix string)
	readDescs = func(list []any, prefix string) {
		for _, f := range list {
			m, _ := f.(map[string]any)
			name, _ := m["name"].(string)
			if name == "" {
				continue
			}
			if d, _ := m["description"].(string); strings.TrimSpace(d) != "" {
				descs[prefix+name] = strings.TrimSpace(d)
			}
			sub, _ := m["fields"].([]any)
			readDescs(sub, prefix+name+".")
		}
	}
	if d := systemAspect(e, aspectDescriptions); d != nil {
		list, _ := d.AsMap()["fields"].([]any)
		readDescs(list, "")
	}

	var out []pluginsdk.Column
	var read func(list []any, prefix string)
	read = func(list []any, prefix string) {
		for _, f := range list {
			m, _ := f.(map[string]any)
			name, _ := m["name"].(string)
			if name == "" {
				continue
			}
			full := prefix + name
			dataType, _ := m["dataType"].(string)
			mode, _ := m["mode"].(string)
			desc, _ := m["description"].(string)
			out = append(out, pluginsdk.Column{
				Name:        full,
				DataType:    dataType,
				Nullable:    !strings.EqualFold(mode, "REQUIRED"),
				Description: firstNonEmpty(desc, descs[full]),
			})
			sub, _ := m["fields"].([]any)
			read(sub, full+".")
		}
	}
	list, _ := schema.AsMap()["fields"].([]any)
	read(list, "")
	return out
}

var (
	emailPattern  = regexp.MustCompile(`[^@\s<>]+@[^@\s<>]+\.[^@\s<>]+`)
	bracketedPart = regexp.MustCompile(`<[^>]*>|\([^)]*@[^)]*\)`)
)

// contactNames returns the names in the contacts aspect. An identity's id, usually an email address, is never read, and an address written into a name is cut out: the plugin records people by name only.
func contactNames(e *dataplexpb.Entry) []string {
	ct := systemAspect(e, aspectContacts)
	if ct == nil {
		return nil
	}
	list, _ := ct.AsMap()["identities"].([]any)
	var out []string
	for _, i := range list {
		m, _ := i.(map[string]any)
		name, _ := m["name"].(string)
		name = bracketedPart.ReplaceAllString(name, "")
		name = strings.Join(strings.Fields(emailPattern.ReplaceAllString(name, "")), " ")
		if name == "" || strings.Contains(name, "@") {
			continue
		}
		out = append(out, name)
	}
	sort.Strings(out)
	return slices.Compact(out)
}

func str(s *structpb.Struct, key string) string {
	if s == nil {
		return ""
	}
	if v, ok := s.GetFields()[key]; ok {
		return v.GetStringValue()
	}
	return ""
}

// entryID returns the entry ID from an entry's resource name, everything after /entries/, which may itself hold slashes.
func entryID(name string) string {
	if _, id, ok := strings.Cut(name, "/entries/"); ok {
		return id
	}
	return lastSegment(name)
}

func lastSegment(name string) string {
	return name[strings.LastIndex(name, "/")+1:]
}

func lastFQNSegment(fqn string) string {
	if _, _, seg, ok := splitFQN(fqn); ok {
		return seg[len(seg)-1]
	}
	return ""
}

// locationOf returns projects/p/locations/l from any resource name under it.
func locationOf(name string) string {
	parts := strings.Split(name, "/")
	if len(parts) >= 4 && parts[0] == "projects" && parts[2] == "locations" {
		return strings.Join(parts[:4], "/")
	}
	return ""
}

func isNumber(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}

// secretMarkers are the parts of a field or label name that suggest its value is a credential.
var secretMarkers = []string{"password", "passwd", "secret", "token", "credential", "apikey", "api_key", "api-key", "access-key", "accesskey", "access_key", "private-key", "private_key", "privatekey", "connectionstring", "connection_string"}

// safeStrings returns the entries whose name does not mark a credential and whose value does not embed one.
func safeStrings(in map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range in {
		if containsAny(strings.ToLower(k), secretMarkers) || embedsSecret(v) {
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
