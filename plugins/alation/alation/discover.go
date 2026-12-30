package alation

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/mrn"
)

const (
	// maxDescription caps an asset's description and a term's definition.
	maxDescription = 4000
	// maxFieldText caps one custom field's text.
	maxFieldText = 2000
	// maxDocumentation caps a document's body sent as documentation.
	maxDocumentation = 64 << 10
	// maxQuery caps a dataflow's transformation code.
	maxQuery = 64 << 10
)

// collector reads one Alation instance and accumulates what the run sends.
type collector struct {
	cfg    *Config
	client *client

	sources []source
	// flags are the trust flag types set on each object, keyed by objectKey.String().
	flags map[string][]string
	// names are the display names of the users and groups in Steward fields, keyed by objectKey.String(); a name left out is "".
	names map[string]string

	relational map[int]*dsObjects
	documents  []document
	folders    map[int]folder
	glossaries map[int]glossaryInfo
	termList   []term
	biServers  []biServer
	biReports  map[int][]biReport
	flows      []dataflow
	paths      [][][]lineageObject

	// objMRN is the MRN each catalog object was sent as, keyed by objectKey.String(); a column maps to its table.
	objMRN map[string]string
	// tableByKey maps an Alation table key, lower case, to its MRN.
	tableByKey map[string]string
	// biByKey maps a lineage key <server_id>.bi_report.<external_id> to the report's MRN.
	biByKey map[string]string
	// termLinks are the assets whose object set fields name a term, by term ID.
	termLinks map[int][]string

	sent    map[string]bool
	assets  []pluginsdk.Asset
	lineage []pluginsdk.LineageEdge
	terms   []pluginsdk.GlossaryTerm
	docs    []pluginsdk.Documentation
}

type dsObjects struct {
	schemas []schemaObject
	tables  []tableObject
	columns []columnObject
}

type glossaryInfo struct{ title, text string }

func newCollector(cfg *Config, cl *client) *collector {
	return &collector{
		cfg: cfg, client: cl,
		flags: map[string][]string{}, names: map[string]string{},
		relational: map[int]*dsObjects{}, folders: map[int]folder{}, glossaries: map[int]glossaryInfo{}, biReports: map[int][]biReport{},
		objMRN: map[string]string{}, tableByKey: map[string]string{}, biByKey: map[string]string{}, termLinks: map[int][]string{},
		sent: map[string]bool{},
	}
}

func (c *collector) run(ctx context.Context) error {
	if err := c.read(ctx); err != nil {
		return err
	}
	if err := c.resolvePeople(ctx); err != nil {
		return err
	}
	for _, s := range c.sources {
		c.buildRelational(s)
	}
	if c.cfg.IncludeDocuments {
		c.buildDocuments()
	}
	if c.cfg.IncludeBI {
		c.buildBI()
	}
	if c.cfg.IncludeGlossary {
		c.buildGlossary()
	}
	if c.cfg.IncludeLineage {
		c.buildLineage()
	}
	return nil
}

// read fetches everything in scope before any asset is built, so object set fields can point at objects read later.
func (c *collector) read(ctx context.Context) error {
	flags, err := c.client.flags(ctx)
	if err != nil {
		return fmt.Errorf("listing trust flags: %w", err)
	}
	for _, f := range flags {
		if f.IsPropagated || f.Subject.IsDeleted {
			continue
		}
		id, ok := rawID(f.Subject.ID)
		if !ok || f.Subject.OType == "" {
			continue
		}
		k := objectKey{OType: f.Subject.OType, OID: id}.String()
		if t := strings.ToUpper(strings.TrimSpace(f.FlagType)); t != "" && !slices.Contains(c.flags[k], t) {
			c.flags[k] = append(c.flags[k], t)
			sort.Strings(c.flags[k])
		}
	}

	dss, err := c.client.datasources(ctx)
	if err != nil {
		return err
	}
	sort.Slice(dss, func(i, j int) bool { return dss[i].ID < dss[j].ID })
	for _, ds := range dss {
		if ds.Deleted || ds.IsGone {
			continue
		}
		if len(c.cfg.DatasourceIDs) > 0 && !slices.Contains(c.cfg.DatasourceIDs, ds.ID) {
			continue
		}
		objs := &dsObjects{}
		if objs.schemas, err = c.client.schemas(ctx, ds.ID); err != nil {
			return fmt.Errorf("listing the schemas of data source %d: %w", ds.ID, err)
		}
		if objs.tables, err = c.client.tables(ctx, ds.ID); err != nil {
			return fmt.Errorf("listing the tables of data source %d: %w", ds.ID, err)
		}
		if c.cfg.IncludeColumns {
			if objs.columns, err = c.client.columns(ctx, ds.ID); err != nil {
				return fmt.Errorf("listing the columns of data source %d: %w", ds.ID, err)
			}
		}
		c.sources = append(c.sources, resolveSource(ds))
		c.relational[ds.ID] = objs
	}

	if c.cfg.IncludeDocuments {
		if c.documents, err = c.client.documents(ctx); err != nil {
			return fmt.Errorf("listing documents: %w", err)
		}
		folders, err := c.client.folders(ctx)
		if err != nil {
			return fmt.Errorf("listing folders: %w", err)
		}
		for _, f := range folders {
			c.folders[f.ID] = f
		}
	}
	if c.cfg.IncludeGlossary {
		if c.glossaries, err = c.client.glossaries(ctx); err != nil {
			return err
		}
		if c.termList, err = c.client.terms(ctx); err != nil {
			return fmt.Errorf("listing terms: %w", err)
		}
	}
	if c.cfg.IncludeBI {
		if c.biServers, err = c.client.biServers(ctx); err != nil {
			return fmt.Errorf("listing BI servers: %w", err)
		}
		for _, s := range c.biServers {
			reports, err := c.client.biReports(ctx, s.ID)
			if err != nil {
				return fmt.Errorf("listing the reports of BI server %d: %w", s.ID, err)
			}
			c.biReports[s.ID] = reports
		}
	}
	if c.cfg.IncludeLineage {
		if c.flows, c.paths, err = c.client.dataflows(ctx); err != nil {
			return err
		}
	}
	return nil
}

func rawID(raw json.RawMessage) (int, bool) {
	var n int
	if json.Unmarshal(raw, &n) == nil {
		return n, true
	}
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return 0, false
	}
	n, err := strconv.Atoi(strings.TrimSpace(s))
	return n, err == nil
}

// isSteward reports whether a people set field is the Steward field, the one whose people become owners.
func isSteward(fieldName string) bool {
	n := strings.ToLower(strings.TrimSpace(fieldName))
	return n == "steward" || n == "stewards"
}

func isPerson(k objectKey) bool {
	t := strings.ToLower(k.OType)
	return t == "user" || t == "groupprofile"
}

// resolvePeople looks up the display names of the users and groups named in Steward fields, and nothing else about them.
func (c *collector) resolvePeople(ctx context.Context) error {
	users, groups := map[int]bool{}, map[int]bool{}
	visit := func(fields []customField) {
		for _, f := range fields {
			if !isSteward(f.FieldName) {
				continue
			}
			objs, _ := f.objects()
			for _, o := range objs {
				switch strings.ToLower(o.OType) {
				case "user":
					users[o.OID] = true
				case "groupprofile":
					groups[o.OID] = true
				}
			}
		}
	}
	for _, objs := range c.relational {
		for _, s := range objs.schemas {
			visit(s.CustomFields)
		}
		for _, t := range objs.tables {
			visit(t.CustomFields)
		}
	}
	for _, d := range c.documents {
		visit(d.CustomFields)
	}
	for otype, ids := range map[string]map[int]bool{"user": users, "groupprofile": groups} {
		if len(ids) == 0 {
			continue
		}
		list := make([]int, 0, len(ids))
		for id := range ids {
			list = append(list, id)
		}
		sort.Ints(list)
		path := "/integration/v2/user/"
		if otype == "groupprofile" {
			path = "/integration/v1/group/"
		}
		found, err := c.client.people(ctx, path, list)
		if err != nil {
			return fmt.Errorf("looking up the stewards' display names: %w", err)
		}
		for _, p := range found {
			if !ids[p.ID] {
				continue
			}
			name := oneLine(p.DisplayName)
			if strings.Contains(name, "@") {
				// A display name that is an email address is left out.
				name = ""
			}
			c.names[objectKey{OType: otype, OID: p.ID}.String()] = name
		}
	}
	return nil
}

// curation is what an object's custom fields add to its asset.
type curation struct {
	owners []string
	custom map[string]any
	refs   []objectKey
}

// curate reads an object's custom fields: Steward people become owners by display name, other people fields are left out, object set and reference values become refs, and text, date and picker values become custom field metadata without anything that suggests a credential.
func (c *collector) curate(fields []customField) curation {
	out := curation{custom: map[string]any{}}
	for _, f := range fields {
		if f.SourceTagAppliedState == "not_applied" || len(f.Value) == 0 || string(f.Value) == "null" {
			continue
		}
		name := oneLine(f.FieldName)
		if objs, ok := f.objects(); ok {
			for _, o := range objs {
				if isPerson(o) {
					if isSteward(name) {
						if n := c.names[o.String()]; n != "" {
							out.owners = append(out.owners, n)
						}
					}
					continue
				}
				out.refs = append(out.refs, o)
			}
			continue
		}
		lname := strings.ToLower(name)
		if name == "" || lname == "title" || lname == "description" || containsAny(lname, secretMarkers) {
			continue
		}
		if s, ok := f.text(); ok {
			if embedsSecret(s) {
				continue
			}
			if t := plainText(s, maxFieldText); t != "" {
				out.custom[name] = t
			}
			continue
		}
		if list, ok := f.strings(); ok {
			var kept []string
			for _, v := range list {
				if v = oneLine(v); v != "" && !embedsSecret(v) {
					kept = append(kept, v)
				}
			}
			if len(kept) > 0 {
				out.custom[name] = kept
			}
		}
	}
	sort.Strings(out.owners)
	out.owners = slices.Compact(out.owners)
	return out
}

// trust returns the trust flags on an object and the tags they become.
func (c *collector) trust(k objectKey) ([]string, []string) {
	flags := c.flags[k.String()]
	var tags []string
	for _, f := range flags {
		switch f {
		case "ENDORSEMENT":
			tags = append(tags, "endorsed")
		case "WARNING":
			tags = append(tags, "warning")
		case "DEPRECATION":
			tags = append(tags, "deprecated")
		}
	}
	sort.Strings(tags)
	return flags, tags
}

// zoned puts a placement in its zone. A native MRN goes in the zone system_zones gives its data source's host or ID, or else carries the host as a hint, which Marmot resolves through the native plugin's zone binding; with neither it takes no zone. Alation's own assets take the pipeline's zone.
func (c *collector) zoned(m mrn.MRN, native bool, s source) string {
	if !native {
		return m.WithZone(c.cfg.Zone).String()
	}
	for _, key := range []string{s.host, strconv.Itoa(s.ds.ID)} {
		if key == "" {
			continue
		}
		for k, zone := range c.cfg.SystemZones {
			if strings.EqualFold(strings.TrimSpace(k), key) && strings.TrimSpace(zone) != "" {
				return m.WithZone(strings.TrimSpace(zone)).String()
			}
		}
	}
	return m.WithHost(s.hostHint()).String()
}

func (c *collector) link(source, target, edgeType string) {
	c.lineage = append(c.lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: edgeType})
}

// add sends an asset unless one with its MRN was sent already, and reports whether it did.
func (c *collector) add(a pluginsdk.Asset) bool {
	if c.sent[*a.MRN] {
		return false
	}
	c.sent[*a.MRN] = true
	c.assets = append(c.assets, a)
	return true
}

func newAsset(name, id, assetType, provider string, metadata map[string]any) pluginsdk.Asset {
	return pluginsdk.Asset{Name: &name, MRN: &id, Type: assetType, Providers: []string{provider}, Metadata: metadata}
}

func setDescription(a *pluginsdk.Asset, values ...string) {
	for _, v := range values {
		if d := plainText(v, maxDescription); d != "" {
			a.Description = &d
			return
		}
	}
}

// fields is the alation metadata of an object, without empty values.
func fields(pairs ...any) map[string]any {
	out := map[string]any{}
	for i := 0; i+1 < len(pairs); i += 2 {
		k := pairs[i].(string)
		switch v := pairs[i+1].(type) {
		case string:
			if v != "" {
				out[k] = v
			}
		case int:
			if v != 0 {
				out[k] = v
			}
		case []string:
			if len(v) > 0 {
				out[k] = v
			}
		case map[string]any:
			if len(v) > 0 {
				out[k] = v
			}
		}
	}
	return out
}

func title(t, name string) string {
	t = oneLine(t)
	if t == oneLine(name) {
		return ""
	}
	return t
}

// buildRelational sends the databases, schemas and tables of one data source, with the columns of each table, and CONTAINS from each container to what it holds.
func (c *collector) buildRelational(s source) {
	objs := c.relational[s.ds.ID]
	dsFields := []any{"datasource_id", s.ds.ID, "datasource", oneLine(s.ds.Title), "technology", strings.ToLower(s.technology)}
	type contained struct{ group, child string }
	var contains []contained

	// Databases, for technologies that group tables by database, from the schema names.
	var schemaNames []string
	for _, sc := range objs.schemas {
		schemaNames = append(schemaNames, sc.Name)
	}
	for _, t := range objs.tables {
		schemaNames = append(schemaNames, t.SchemaName)
	}
	for _, name := range schemaNames {
		p, ok := s.databasePlacement(name)
		if !ok {
			continue
		}
		id := c.zoned(p.mrn, true, s)
		if c.sent[id] {
			continue
		}
		db, _ := splitSchema(name, s.dbname)
		a := newAsset(db, id, p.assetType, p.provider, map[string]any{"alation": fields(dsFields...)})
		a.AttachOnly = c.cfg.AttachOnly
		if s.dbname != "" && strings.EqualFold(s.dbname, db) {
			setDescription(&a, s.ds.Description)
		}
		c.add(a)
	}

	for _, sc := range objs.schemas {
		p, ok := s.schemaPlacement(sc)
		if !ok {
			continue
		}
		id := c.zoned(p.mrn, p.native, s)
		key := objectKey{OType: "schema", OID: sc.ID}
		c.objMRN[key.String()] = id
		if c.sent[id] {
			continue
		}
		cur := c.curate(sc.CustomFields)
		flags, tags := c.trust(key)
		meta := map[string]any{"alation": fields(append([]any{"id", sc.ID, "otype", "schema", "key", sc.Key, "url", sc.URL, "title", title(sc.Title, sc.Name), "trust_flags", flags, "custom_fields", cur.custom}, dsFields...)...)}
		if len(cur.owners) > 0 {
			meta["owners"] = cur.owners
		}
		name := sc.Name
		if _, schema := splitSchema(sc.Name, s.dbname); p.native && schema != "" {
			name = schema
		}
		a := newAsset(name, id, p.assetType, p.provider, meta)
		a.Tags = tags
		a.AttachOnly = c.cfg.AttachOnly && p.native
		setDescription(&a, sc.Description, sc.DBComment)
		c.add(a)
		c.noteTermRefs(cur.refs, id)
		if !p.group.IsZero() {
			contains = append(contains, contained{c.zoned(p.group, true, s), id})
		}
	}

	byTable := map[int][]columnObject{}
	for _, col := range objs.columns {
		byTable[col.TableID] = append(byTable[col.TableID], col)
	}
	for _, t := range objs.tables {
		p := s.tablePlacement(t)
		id := c.zoned(p.mrn, p.native, s)
		key := objectKey{OType: "table", OID: t.ID}
		c.objMRN[key.String()] = id
		if t.Key != "" {
			c.tableByKey[strings.ToLower(t.Key)] = id
		}
		for _, col := range byTable[t.ID] {
			c.objMRN[objectKey{OType: "attribute", OID: col.ID}.String()] = id
		}
		if c.sent[id] {
			continue
		}
		cur := c.curate(t.CustomFields)
		flags, tags := c.trust(key)
		meta := map[string]any{"alation": fields(append([]any{"id", t.ID, "otype", "table", "key", t.Key, "url", t.URL, "title", title(t.Title, t.Name), "table_type", t.TableType, "trust_flags", flags, "custom_fields", cur.custom}, dsFields...)...)}
		if len(cur.owners) > 0 {
			meta["owners"] = cur.owners
		}
		a := newAsset(t.Name, id, p.assetType, p.provider, meta)
		a.Tags = tags
		a.AttachOnly = c.cfg.AttachOnly && p.native
		setDescription(&a, t.Description, t.TableComment)
		if cols := columns(byTable[t.ID]); len(cols) > 0 {
			_ = pluginsdk.SetColumns(&a, cols)
		}
		c.add(a)
		c.noteTermRefs(cur.refs, id)
		group := mrn.MRN{}
		switch {
		case !p.group.IsZero():
			group = p.group
		case !p.native && t.SchemaName != "":
			group = mrn.Asset("Schema", providerAlation, strconv.Itoa(t.DSID)+"."+t.SchemaName)
		}
		if !group.IsZero() {
			contains = append(contains, contained{c.zoned(group, p.native, s), id})
		}
	}

	for _, ct := range contains {
		if c.sent[ct.group] {
			c.link(ct.group, ct.child, "CONTAINS")
		}
	}
}

// columns returns a table's columns in Alation's position order, by ID where no position is recorded.
func columns(in []columnObject) []pluginsdk.Column {
	cols := slices.Clone(in)
	sort.SliceStable(cols, func(i, j int) bool {
		a, b := cols[i], cols[j]
		if a.Position != nil && b.Position != nil && *a.Position != *b.Position {
			return *a.Position < *b.Position
		}
		if (a.Position == nil) != (b.Position == nil) {
			return a.Position != nil
		}
		return a.ID < b.ID
	})
	out := make([]pluginsdk.Column, 0, len(cols))
	seen := map[string]bool{}
	for _, col := range cols {
		if col.Name == "" || seen[col.Name] {
			continue
		}
		seen[col.Name] = true
		nullable := true
		if col.Nullable != nil {
			nullable = *col.Nullable
		}
		c := pluginsdk.Column{
			Name:        col.Name,
			DataType:    col.ColumnType,
			Nullable:    nullable,
			Description: firstNonEmpty(plainText(col.Description, maxDescription), plainText(col.ColumnComment, maxDescription)),
		}
		if col.Index != nil {
			c.PrimaryKey, c.ForeignKey = col.Index.IsPrimaryKey, col.Index.IsForeignKey
		}
		out = append(out, c)
	}
	return out
}

// noteTermRefs records that an asset's object set fields name glossary terms, so the terms link to it.
func (c *collector) noteTermRefs(refs []objectKey, id string) {
	for _, r := range refs {
		if strings.EqualFold(r.OType, "glossary_term") {
			c.termLinks[r.OID] = append(c.termLinks[r.OID], id)
		}
	}
}

func documentMRN(cfg *Config, id int) string {
	return cfg.AssetMRN("Document", providerAlation, strconv.Itoa(id))
}

// buildDocuments sends a Document asset for each document in the hubs in scope, with its body as documentation and CONTAINS from a parent document to its subdocuments.
func (c *collector) buildDocuments() {
	docs := slices.Clone(c.documents)
	sort.Slice(docs, func(i, j int) bool { return docs[i].ID < docs[j].ID })
	inScope := map[int]bool{}
	for _, d := range docs {
		if d.Deleted || len(c.cfg.DocumentHubIDs) > 0 && !slices.Contains(c.cfg.DocumentHubIDs, d.DocumentHubID) {
			continue
		}
		inScope[d.ID] = true
		id := documentMRN(c.cfg, d.ID)
		key := objectKey{OType: "document", OID: d.ID}
		c.objMRN[key.String()] = id
		cur := c.curate(d.CustomFields)
		flags, tags := c.trust(key)
		folderTitle := ""
		if d.ParentFolderID != nil {
			if f, ok := c.folders[*d.ParentFolderID]; ok && !f.Deleted {
				folderTitle = oneLine(f.Title)
			}
		}
		meta := map[string]any{"alation": fields("id", d.ID, "otype", "document", "document_hub_id", d.DocumentHubID, "folder", folderTitle, "trust_flags", flags, "custom_fields", cur.custom)}
		if len(cur.owners) > 0 {
			meta["owners"] = cur.owners
		}
		name := firstNonEmpty(oneLine(d.Title), "Document "+strconv.Itoa(d.ID))
		a := newAsset(name, id, "Document", providerAlation, meta)
		a.Tags = tags
		body := parseHTML(d.Description)
		if first := body.firstParagraph(); first != "" && c.cfg.IncludeLimited {
			a.Description = &first
		}
		if !c.add(a) {
			continue
		}
		if md := body.markdown(); md != "" {
			c.docs = append(c.docs, pluginsdk.Documentation{MRN: id, Content: capText(md, maxDocumentation), Source: providerAlation})
		}
		c.noteTermRefs(cur.refs, id)
	}
	for _, d := range docs {
		if inScope[d.ID] && d.ParentDocumentID != nil && inScope[*d.ParentDocumentID] {
			c.link(documentMRN(c.cfg, *d.ParentDocumentID), documentMRN(c.cfg, d.ID), "CONTAINS")
		}
	}
}

// buildBI sends the reports of each BI server under Alation, named by the server's ID and the report's external ID: the BI servers' own plugins name reports by project and workbook or by GUID, which Alation does not carry reliably, so they are not merged.
func (c *collector) buildBI() {
	servers := slices.Clone(c.biServers)
	sort.Slice(servers, func(i, j int) bool { return servers[i].ID < servers[j].ID })
	for _, s := range servers {
		reports := slices.Clone(c.biReports[s.ID])
		sort.Slice(reports, func(i, j int) bool { return reports[i].ExternalID < reports[j].ExternalID })
		for _, r := range reports {
			if r.ExternalID == "" {
				continue
			}
			assetType := "Report"
			if strings.EqualFold(r.ReportType, "DASHBOARD") {
				assetType = "Dashboard"
			}
			id := c.cfg.AssetMRN(assetType, providerAlation, strconv.Itoa(s.ID), r.ExternalID)
			c.biByKey[strconv.Itoa(s.ID)+".bi_report."+r.ExternalID] = id
			c.objMRN[objectKey{OType: "bi_report", OID: r.ID}.String()] = id
			flags, tags := c.trust(objectKey{OType: "bi_report", OID: r.ID})
			meta := map[string]any{"alation": fields("id", r.ID, "otype", "bi_report", "external_id", r.ExternalID, "bi_server", oneLine(s.Title), "bi_object_type", r.BIObjectType, "report_type", r.ReportType, "source_url", r.SourceURL, "trust_flags", flags)}
			a := newAsset(firstNonEmpty(oneLine(r.Name), r.ExternalID), id, assetType, providerAlation, meta)
			a.Tags = tags
			setDescription(&a, r.DescriptionAtSource)
			c.add(a)
		}
	}
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v = strings.TrimSpace(v); v != "" {
			return v
		}
	}
	return ""
}

// secretMarkers are the parts of a field name that suggest its value is a credential.
var secretMarkers = []string{"password", "passwd", "secret", "token", "credential", "apikey", "api_key", "api key", "api-key", "access key", "access-key", "accesskey", "access_key", "private key", "private-key", "private_key", "connectionstring", "connection string", "connection_string"}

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
