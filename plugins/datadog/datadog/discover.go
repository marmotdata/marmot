package datadog

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// entityTypes maps the Software Catalog kinds the plugin catalogues to asset types. Custom kinds are left out: nothing says what they are.
var entityTypes = map[string]string{
	"service":   "Service",
	"datastore": "Datastore",
	"queue":     "Queue",
	"system":    "System",
	"api":       "API",
}

// maxQuery bounds a monitor's query in metadata.
const maxQuery = 1024

// builder turns what was read into assets and edges.
type builder struct {
	config *Config
	app    string
	result *pluginsdk.DiscoveryResult
	// teams resolves a team handle, as a definition names its owner, to the team.
	teams map[string]*teamRef
	// entities resolves an entity reference, kind:namespace/name, to its MRN.
	entities map[string]string
	// services resolves a service name, as in a service tag, to the MRNs of the catalogued services of that name.
	services map[string][]string
	// monitors resolves a monitor ID to its MRN.
	monitors map[int64]string
	seen     map[string]bool
	edges    map[string]bool
}

type teamRef struct {
	name string
	mrn  string
}

func newBuilder(config *Config) *builder {
	return &builder{
		config:   config,
		app:      sites[config.Site].app,
		result:   &pluginsdk.DiscoveryResult{},
		teams:    map[string]*teamRef{},
		entities: map[string]string{},
		services: map[string][]string{},
		monitors: map[int64]string{},
		seen:     map[string]bool{},
		edges:    map[string]bool{},
	}
}

// --- Teams ---

type team struct {
	ID         string `json:"id"`
	Attributes struct {
		Name        string  `json:"name"`
		Handle      string  `json:"handle"`
		Description *string `json:"description"`
	} `json:"attributes"`
}

func (s *Source) readTeams(ctx context.Context, c *client, b *builder) error {
	return s.readAll(ctx, c, "/api/v2/team", nil, paging{sizeKey: "page[size]", posKey: "page[number]", byPage: true}, func(raw json.RawMessage) (int, error) {
		var page struct {
			Data []team `json:"data"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return 0, fmt.Errorf("decoding teams: %w", err)
		}
		for i := range page.Data {
			b.addTeam(&page.Data[i])
		}
		return len(page.Data), nil
	})
}

func (b *builder) addTeam(t *team) {
	if t.ID == "" {
		return
	}
	mrn := b.config.AssetMRN(teamType, provider, t.ID)
	name := oneLine(t.Attributes.Name)
	if name == "" {
		name = t.Attributes.Handle
	}
	if t.Attributes.Handle != "" {
		b.teams[t.Attributes.Handle] = &teamRef{name: name, mrn: mrn}
	}
	metadata := map[string]any{"team_id": t.ID}
	putIf(metadata, "handle", t.Attributes.Handle)
	description := ""
	if t.Attributes.Description != nil {
		description = *t.Attributes.Description
	}
	b.add(teamType, name, mrn, description, "", metadata)
}

// --- Software Catalog ---

type entity struct {
	ID         string `json:"id"`
	Attributes struct {
		Kind        string   `json:"kind"`
		Name        string   `json:"name"`
		Namespace   string   `json:"namespace"`
		DisplayName string   `json:"displayName"`
		Description string   `json:"description"`
		Owner       string   `json:"owner"`
		Tags        []string `json:"tags"`
	} `json:"attributes"`
	Relationships struct {
		Schema struct {
			Data *struct {
				ID string `json:"id"`
			} `json:"data"`
		} `json:"schema"`
	} `json:"relationships"`
}

// entityV3 is the part of an entity definition the plugin reads, shared by every kind it catalogues.
type entityV3 struct {
	Kind     string `json:"kind"`
	Metadata struct {
		Name             string `json:"name"`
		Namespace        string `json:"namespace"`
		DisplayName      string `json:"displayName"`
		Description      string `json:"description"`
		Owner            string `json:"owner"`
		AdditionalOwners []struct {
			Name string `json:"name"`
		} `json:"additionalOwners"`
		Links []struct {
			Name string `json:"name"`
			Type string `json:"type"`
			URL  string `json:"url"`
		} `json:"links"`
		Contacts []struct {
			Name    string `json:"name"`
			Type    string `json:"type"`
			Contact string `json:"contact"`
		} `json:"contacts"`
		Tags []string `json:"tags"`
	} `json:"metadata"`
	Spec struct {
		Type      string   `json:"type"`
		Tier      string   `json:"tier"`
		Lifecycle string   `json:"lifecycle"`
		Languages []string `json:"languages"`
	} `json:"spec"`
	Integrations struct {
		PagerDuty *struct {
			ServiceURL string `json:"serviceURL"`
		} `json:"pagerduty"`
	} `json:"integrations"`
}

type included struct {
	ID         string `json:"id"`
	Type       string `json:"type"`
	Attributes struct {
		Schema *entityV3 `json:"schema"`
	} `json:"attributes"`
}

func (s *Source) readEntities(ctx context.Context, c *client, b *builder) error {
	q := url.Values{"include": {"schema"}}
	if b.config.IncludeDiscovered {
		q.Set("includeDiscovered", "true")
	}
	return s.readAll(ctx, c, "/api/v2/catalog/entity", q, paging{sizeKey: "page[limit]", posKey: "page[offset]"}, func(raw json.RawMessage) (int, error) {
		var page struct {
			Data     []entity   `json:"data"`
			Included []included `json:"included"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return 0, fmt.Errorf("decoding entities: %w", err)
		}
		schemas := map[string]*entityV3{}
		for _, inc := range page.Included {
			if inc.Type == "schema" && inc.Attributes.Schema != nil {
				schemas[inc.ID] = inc.Attributes.Schema
			}
		}
		for i := range page.Data {
			e := &page.Data[i]
			var def *entityV3
			if d := e.Relationships.Schema.Data; d != nil {
				def = schemas[d.ID]
			}
			b.addEntity(e, def)
		}
		return len(page.Data), nil
	})
}

// entityRef is the canonical reference of an entity, kind:namespace/name, with the default namespace filled in.
func entityRef(kind, namespace, name string) string {
	if namespace == "" {
		namespace = "default"
	}
	return strings.ToLower(kind) + ":" + namespace + "/" + name
}

func (b *builder) addEntity(e *entity, def *entityV3) {
	a := e.Attributes
	assetType, ok := entityTypes[strings.ToLower(a.Kind)]
	if !ok || a.Name == "" {
		return
	}
	namespace := a.Namespace
	if namespace == "" {
		namespace = "default"
	}
	mrn := b.config.AssetMRN(assetType, provider, namespace, a.Name)
	ref := entityRef(a.Kind, namespace, a.Name)
	b.entities[ref] = mrn
	kind := strings.ToLower(a.Kind)
	if kind == "service" {
		b.services[a.Name] = append(b.services[a.Name], mrn)
	}

	metadata := map[string]any{"entity_ref": ref, "kind": kind, "namespace": namespace}
	description := a.Description
	displayName := a.DisplayName
	owner := a.Owner
	tags := a.Tags
	var additional []string
	var links []pluginsdk.AssetExternalLink
	if def != nil {
		m := def.Metadata
		description = firstNonEmpty(m.Description, description)
		displayName = firstNonEmpty(m.DisplayName, displayName)
		owner = firstNonEmpty(m.Owner, owner)
		if len(m.Tags) > 0 {
			tags = m.Tags
		}
		for _, o := range m.AdditionalOwners {
			additional = append(additional, o.Name)
		}
		putIf(metadata, "component_type", oneLine(def.Spec.Type))
		putIf(metadata, "tier", oneLine(def.Spec.Tier))
		putIf(metadata, "lifecycle", oneLine(def.Spec.Lifecycle))
		putList(metadata, "languages", cleanList(def.Spec.Languages))
		var contacts []string
		for _, ct := range m.Contacts {
			if v := oneLine(ct.Contact); v != "" {
				contacts = append(contacts, oneLine(ct.Type)+": "+v)
			}
		}
		putList(metadata, "contacts", contacts)
		if pd := def.Integrations.PagerDuty; pd != nil {
			putIf(metadata, "pagerduty_service", pd.ServiceURL)
		}
		for _, l := range m.Links {
			if u, err := url.Parse(l.URL); err == nil && u.Scheme == "https" && u.Host != "" {
				name := firstNonEmpty(oneLine(l.Name), oneLine(l.Type), "Link")
				links = append(links, pluginsdk.AssetExternalLink{Name: capText(name, 100), URL: l.URL})
			}
		}
	}
	if d := oneLine(displayName); d != "" && d != a.Name {
		metadata["display_name"] = d
	}
	putList(metadata, "datadog_tags", cleanList(tags))

	var ownerHandles []string
	if owner != "" {
		ownerHandles = append(ownerHandles, owner)
	}
	for _, h := range additional {
		if h != "" && !slices.Contains(ownerHandles, h) {
			ownerHandles = append(ownerHandles, h)
		}
	}
	var owners []string
	for _, h := range ownerHandles {
		name := oneLine(h)
		if t, ok := b.teams[h]; ok {
			name = t.name
		}
		if name != "" && !slices.Contains(owners, name) {
			owners = append(owners, name)
		}
	}
	if len(owners) > 0 {
		metadata["owner"] = owners[0]
		metadata["owners"] = owners
	}

	if !b.add(assetType, a.Name, mrn, description, "", metadata) {
		return
	}
	if len(links) > 0 {
		last := &b.result.Assets[len(b.result.Assets)-1]
		last.ExternalLinks = append(last.ExternalLinks, links...)
	}
	for _, h := range ownerHandles {
		if t, ok := b.teams[h]; ok {
			b.edge(t.mrn, mrn, "CONTAINS")
		}
	}
}

type relationEnd struct {
	Kind      string `json:"kind"`
	Name      string `json:"name"`
	Namespace string `json:"namespace"`
}

type relation struct {
	Attributes struct {
		From relationEnd `json:"from"`
		To   relationEnd `json:"to"`
		Type string      `json:"type"`
	} `json:"attributes"`
}

func (s *Source) readRelations(ctx context.Context, c *client, b *builder) error {
	var q url.Values
	if b.config.IncludeDiscovered {
		q = url.Values{"includeDiscovered": {"true"}}
	}
	return s.readAll(ctx, c, "/api/v2/catalog/relation", q, paging{sizeKey: "page[limit]", posKey: "page[offset]"}, func(raw json.RawMessage) (int, error) {
		var page struct {
			Data []relation `json:"data"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return 0, fmt.Errorf("decoding relations: %w", err)
		}
		for i := range page.Data {
			b.addRelation(&page.Data[i])
		}
		return len(page.Data), nil
	})
}

// addRelation turns a dependency or a part-of relation into an edge between two catalogued entities. DEPENDS_ON runs from what is depended on to what depends on it, as lineage runs upstream to downstream; CONTAINS runs from a system to its parts. Ownership relations are left out, as owners come from each definition.
func (b *builder) addRelation(r *relation) {
	a := r.Attributes
	from, ok1 := b.entities[entityRef(a.From.Kind, a.From.Namespace, a.From.Name)]
	to, ok2 := b.entities[entityRef(a.To.Kind, a.To.Namespace, a.To.Name)]
	if !ok1 || !ok2 {
		return
	}
	switch a.Type {
	case "RelationTypeDependsOn":
		b.edge(to, from, "DEPENDS_ON")
	case "RelationTypeDependencyOf":
		b.edge(from, to, "DEPENDS_ON")
	case "RelationTypePartsOf":
		b.edge(to, from, "CONTAINS")
	case "RelationTypeHasPart":
		b.edge(from, to, "CONTAINS")
	}
}

// --- Monitors ---

type creator struct {
	Name   *string `json:"name"`
	Handle string  `json:"handle"`
}

func (c *creator) display() string {
	if c == nil {
		return ""
	}
	if c.Name != nil && oneLine(*c.Name) != "" {
		return oneLine(*c.Name)
	}
	return c.Handle
}

type monitor struct {
	ID       int64    `json:"id"`
	Name     string   `json:"name"`
	Type     string   `json:"type"`
	Query    string   `json:"query"`
	Message  string   `json:"message"`
	Tags     []string `json:"tags"`
	Priority *int64   `json:"priority"`
	Created  string   `json:"created"`
	Modified string   `json:"modified"`
	Creator  *creator `json:"creator"`
	// OverallState and OverallStateModified are read by tools and the trigger, never catalogued.
	OverallState         string `json:"overall_state"`
	OverallStateModified string `json:"overall_state_modified"`
}

func (s *Source) readMonitors(ctx context.Context, c *client, b *builder) error {
	return s.readAll(ctx, c, "/api/v1/monitor", nil, paging{sizeKey: "page_size", posKey: "page", byPage: true}, func(raw json.RawMessage) (int, error) {
		var page []monitor
		if err := json.Unmarshal(raw, &page); err != nil {
			return 0, fmt.Errorf("decoding monitors: %w", err)
		}
		for i := range page {
			b.addMonitor(&page[i])
		}
		return len(page), nil
	})
}

func (b *builder) addMonitor(m *monitor) {
	if m.ID <= 0 {
		return
	}
	id := strconv.FormatInt(m.ID, 10)
	mrn := b.config.AssetMRN(monitorType, provider, id)
	b.monitors[m.ID] = mrn
	link := b.app + "/monitors/" + id
	metadata := map[string]any{"monitor_id": m.ID, "url": link}
	putIf(metadata, "monitor_type", m.Type)
	putIf(metadata, "query", capText(oneLine(m.Query), maxQuery))
	if m.Priority != nil {
		metadata["priority"] = *m.Priority
	}
	tags := cleanList(m.Tags)
	putList(metadata, "datadog_tags", tags)
	services := serviceTags(tags)
	putList(metadata, "services", services)
	putIf(metadata, "creator", m.Creator.display())
	putIf(metadata, "created", m.Created)
	name := oneLine(m.Name)
	if name == "" {
		name = "Monitor " + id
	}
	if b.add(monitorType, name, mrn, "", link, metadata) {
		b.linkServices(services, mrn)
	}
}

// serviceTags returns the services a list of tags names with service:<name>.
func serviceTags(tags []string) []string {
	var out []string
	for _, t := range tags {
		if name, ok := strings.CutPrefix(t, "service:"); ok && name != "" && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	return out
}

// linkServices sends DEPENDS_ON from each named service to what watches it. A name that more than one namespace uses is ambiguous and links nothing.
func (b *builder) linkServices(services []string, target string) {
	for _, name := range services {
		if mrns := b.services[name]; len(mrns) == 1 {
			b.edge(mrns[0], target, "DEPENDS_ON")
		}
	}
}

// --- SLOs ---

type slo struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Description *string  `json:"description"`
	Type        string   `json:"type"`
	Tags        []string `json:"tags"`
	MonitorIDs  []int64  `json:"monitor_ids"`
	CreatedAt   int64    `json:"created_at"`
	Creator     *creator `json:"creator"`
	Thresholds  []struct {
		Timeframe string   `json:"timeframe"`
		Target    float64  `json:"target"`
		Warning   *float64 `json:"warning"`
	} `json:"thresholds"`
}

func (s *Source) readSLOs(ctx context.Context, c *client, b *builder) error {
	return s.readAll(ctx, c, "/api/v1/slo", nil, paging{sizeKey: "limit", posKey: "offset"}, func(raw json.RawMessage) (int, error) {
		var page struct {
			Data []slo `json:"data"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return 0, fmt.Errorf("decoding SLOs: %w", err)
		}
		for i := range page.Data {
			b.addSLO(&page.Data[i])
		}
		return len(page.Data), nil
	})
}

func (b *builder) addSLO(o *slo) {
	if o.ID == "" {
		return
	}
	mrn := b.config.AssetMRN(sloType, provider, o.ID)
	link := b.app + "/slo?slo_id=" + url.QueryEscape(o.ID)
	metadata := map[string]any{"slo_id": o.ID, "url": link}
	putIf(metadata, "slo_type", o.Type)
	if len(o.Thresholds) > 0 {
		t := o.Thresholds[0]
		metadata["target"] = t.Target
		putIf(metadata, "timeframe", t.Timeframe)
		if t.Warning != nil {
			metadata["warning"] = *t.Warning
		}
	}
	tags := cleanList(o.Tags)
	putList(metadata, "datadog_tags", tags)
	services := serviceTags(tags)
	putList(metadata, "services", services)
	putIf(metadata, "creator", o.Creator.display())
	if o.CreatedAt > 0 {
		metadata["created"] = time.Unix(o.CreatedAt, 0).UTC().Format(time.RFC3339)
	}
	description := ""
	if o.Description != nil {
		description = *o.Description
	}
	if !b.add(sloType, oneLine(o.Name), mrn, description, link, metadata) {
		return
	}
	b.linkServices(services, mrn)
	for _, id := range o.MonitorIDs {
		if m, ok := b.monitors[id]; ok {
			b.edge(m, mrn, "DEPENDS_ON")
		}
	}
}

// --- Dashboards and notebooks ---

type dashboard struct {
	ID           string  `json:"id"`
	Title        string  `json:"title"`
	Description  *string `json:"description"`
	AuthorHandle string  `json:"author_handle"`
	LayoutType   string  `json:"layout_type"`
	CreatedAt    string  `json:"created_at"`
	URL          string  `json:"url"`
}

func (s *Source) readDashboards(ctx context.Context, c *client, b *builder) error {
	return s.readAll(ctx, c, "/api/v1/dashboard", nil, paging{sizeKey: "count", posKey: "start"}, func(raw json.RawMessage) (int, error) {
		var page struct {
			Dashboards []dashboard `json:"dashboards"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return 0, fmt.Errorf("decoding dashboards: %w", err)
		}
		for i := range page.Dashboards {
			b.addDashboard(&page.Dashboards[i])
		}
		return len(page.Dashboards), nil
	})
}

func (b *builder) addDashboard(d *dashboard) {
	if d.ID == "" {
		return
	}
	mrn := b.config.AssetMRN(dashboardType, provider, d.ID)
	link := b.app + "/dashboard/" + url.PathEscape(d.ID)
	// The list's url is a path on the site's web app, such as /dashboard/abc-def-ghi/title; anything else is ignored.
	if strings.HasPrefix(d.URL, "/dashboard/") && !strings.ContainsAny(d.URL, "\\ ") {
		link = b.app + d.URL
	}
	metadata := map[string]any{"dashboard_id": d.ID, "url": link}
	putIf(metadata, "author", d.AuthorHandle)
	putIf(metadata, "layout_type", d.LayoutType)
	putIf(metadata, "created", d.CreatedAt)
	description := ""
	if d.Description != nil {
		description = *d.Description
	}
	b.add(dashboardType, oneLine(d.Title), mrn, description, link, metadata)
}

type notebook struct {
	ID         int64 `json:"id"`
	Attributes struct {
		Name   string `json:"name"`
		Author *struct {
			Name   *string `json:"name"`
			Handle string  `json:"handle"`
		} `json:"author"`
		Created  string `json:"created"`
		Metadata *struct {
			Type *string `json:"type"`
		} `json:"metadata"`
	} `json:"attributes"`
}

func (s *Source) readNotebooks(ctx context.Context, c *client, b *builder) error {
	q := url.Values{"include_cells": {"false"}}
	return s.readAll(ctx, c, "/api/v1/notebooks", q, paging{sizeKey: "count", posKey: "start"}, func(raw json.RawMessage) (int, error) {
		var page struct {
			Data []notebook `json:"data"`
		}
		if err := json.Unmarshal(raw, &page); err != nil {
			return 0, fmt.Errorf("decoding notebooks: %w", err)
		}
		for i := range page.Data {
			b.addNotebook(&page.Data[i])
		}
		return len(page.Data), nil
	})
}

func (b *builder) addNotebook(n *notebook) {
	if n.ID <= 0 {
		return
	}
	id := strconv.FormatInt(n.ID, 10)
	mrn := b.config.AssetMRN(notebookType, provider, id)
	link := b.app + "/notebook/" + id
	a := n.Attributes
	metadata := map[string]any{"notebook_id": n.ID, "url": link}
	if a.Author != nil {
		author := a.Author.Handle
		if a.Author.Name != nil && oneLine(*a.Author.Name) != "" {
			author = oneLine(*a.Author.Name)
		}
		putIf(metadata, "author", author)
	}
	if a.Metadata != nil && a.Metadata.Type != nil {
		putIf(metadata, "notebook_type", *a.Metadata.Type)
	}
	putIf(metadata, "created", a.Created)
	name := oneLine(a.Name)
	if name == "" {
		name = "Notebook " + id
	}
	b.add(notebookType, name, mrn, "", link, metadata)
}

// --- Shared ---

func (b *builder) edge(source, target, kind string) {
	key := source + " " + kind + " " + target
	if source == target || b.edges[key] {
		return
	}
	b.edges[key] = true
	b.result.Lineage = append(b.result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: kind})
}

func (b *builder) add(assetType, name, mrn, description, link string, metadata map[string]any) bool {
	if b.seen[mrn] || name == "" {
		return false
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
	}
	if d := oneLine(description); d != "" {
		asset.Description = &d
	}
	if link != "" {
		asset.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "Datadog", Icon: "datadog", URL: link}}
	}
	b.result.Assets = append(b.result.Assets, asset)
	return true
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if v != "" {
			return v
		}
	}
	return ""
}

// cleanList keeps the distinct non-empty values of a list, each on one line.
func cleanList(values []string) []string {
	var out []string
	for _, v := range values {
		if v = oneLine(v); v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

func putIf(m map[string]any, key, value string) {
	if value != "" {
		m[key] = value
	}
}

func putList(m map[string]any, key string, values []string) {
	if len(values) > 0 {
		m[key] = values
	}
}
