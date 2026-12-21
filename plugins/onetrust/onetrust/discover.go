package onetrust

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	edgeDependsOn  = "DEPENDS_ON"
	edgeReferences = "REFERENCES"

	// personalDataTagPrefix tags a record with each category of personal data it holds.
	personalDataTagPrefix = "personal-data:"
)

// attributeNames are the display names, compared without case or spaces, under which tenants usually keep a processing activity's purpose, legal basis and retention, since OneTrust's schema leaves those attributes to each tenant.
var attributeNames = map[string][]string{
	"purpose":     {"purpose", "purposes", "purposeofprocessing", "processingpurpose", "purposesofprocessing"},
	"legal_basis": {"legalbasis", "legalbases", "lawfulbasis", "lawfulbases", "legalbasisforprocessing", "lawfulbasisforprocessing"},
	"retention":   {"retention", "dataretention", "retentionperiod", "dataretentionperiod"},
}

// holding is what one record holds of personal data.
type holding struct {
	elements, categories, subjects []string
}

type element struct {
	definition      string
	categories      []string
	classifications []string
	assets          []string
}

type discovery struct {
	cfg *Config
	c   *client

	assets []pluginsdk.Asset
	// natives indexes the assets other plugins catalogue by MRN, with the OneTrust tags gathered for each.
	natives    map[string]int
	nativeTags map[string][]string
	edges      []pluginsdk.LineageEdge
	seen       map[string]bool

	// mrns maps an inventory record's ID to its asset's MRN, for every record listed.
	mrns map[string]string
	// categories maps a data category's name to its definition; elements each data element's.
	categories map[string]string
	elements   map[string]*element
	// linked maps an inventory asset ID to the database Data Catalog links it to.
	linked map[string]native
	// dataAssets caches Data Catalog assets by ID.
	dataAssets map[string]*dataAsset
}

func newDiscovery(cfg *Config, c *client) *discovery {
	return &discovery{
		cfg: cfg, c: c,
		natives:    map[string]int{},
		nativeTags: map[string][]string{},
		seen:       map[string]bool{},
		mrns:       map[string]string{},
		categories: map[string]string{},
		elements:   map[string]*element{},
		linked:     map[string]native{},
		dataAssets: map[string]*dataAsset{},
	}
}

type listed struct {
	schema, assetType string
	include           bool
	records           []inventorySummary
}

func (d *discovery) run(ctx context.Context) error {
	kinds := []*listed{
		{schema: schemaProcessingActivities, assetType: processingActivityType, include: d.cfg.IncludeProcessingActivities},
		{schema: schemaAssets, assetType: systemType, include: d.cfg.IncludeAssets},
		{schema: schemaVendors, assetType: vendorType, include: d.cfg.IncludeVendors},
		{schema: schemaEntities, assetType: legalEntityType, include: d.cfg.IncludeLegalEntities},
	}
	for _, k := range kinds {
		if !k.include {
			continue
		}
		recs, err := d.c.listInventories(ctx, k.schema)
		if err != nil {
			return fmt.Errorf("listing OneTrust %s: %w", k.schema, err)
		}
		sort.Slice(recs, func(i, j int) bool { return recs[i].ID < recs[j].ID })
		for _, r := range recs {
			if r.ID = strings.TrimSpace(r.ID); r.ID != "" {
				d.mrns[r.ID] = d.cfg.AssetMRN(k.assetType, providerOneTrust, r.ID)
			}
		}
		k.records = recs
	}

	if d.cfg.IncludeClassifications {
		if err := d.classify(ctx); err != nil {
			return err
		}
	}

	fields, err := d.activityFields(ctx)
	if err != nil {
		return err
	}
	for _, k := range kinds {
		for _, r := range k.records {
			if r.ID == "" {
				continue
			}
			if err := d.addRecord(ctx, k.schema, k.assetType, r.ID, fields); err != nil {
				return err
			}
		}
	}
	return nil
}

// activityFields finds the field names of the purpose, legal basis and retention attributes of processing activities, from the pipeline's settings or else by their names in the tenant's schema.
func (d *discovery) activityFields(ctx context.Context) (map[string]string, error) {
	out := map[string]string{"purpose": d.cfg.PurposeField, "legal_basis": d.cfg.LegalBasisField, "retention": d.cfg.RetentionField}
	if !d.cfg.IncludeProcessingActivities || (out["purpose"] != "" && out["legal_basis"] != "" && out["retention"] != "") {
		return out, nil
	}
	attrs, err := d.c.getSchema(ctx, schemaProcessingActivities)
	if err != nil {
		return nil, fmt.Errorf("reading the OneTrust processing activity schema: %w", err)
	}
	for key, names := range attributeNames {
		if out[key] != "" {
			continue
		}
		for _, a := range attrs {
			if a.FieldName != "" && !strings.EqualFold(a.Status, "disabled") && slices.Contains(names, compact(a.Name)) {
				out[key] = a.FieldName
				break
			}
		}
	}
	return out, nil
}

// compact is a name in lower case without spaces or punctuation.
func compact(s string) string {
	return strings.ReplaceAll(slug(s), "-", "")
}

func (d *discovery) addRecord(ctx context.Context, schema, assetType, id string, fields map[string]string) error {
	rec, err := d.c.getInventory(ctx, schema, id)
	if err != nil {
		return fmt.Errorf("reading OneTrust %s %s: %w", schema, id, err)
	}
	self := d.mrns[id]
	name := rec.str("name")
	if name == "" {
		name = id
	}
	meta := map[string]any{"onetrust.id": id}
	put := func(key string, v any) {
		switch x := v.(type) {
		case string:
			if x != "" {
				meta[key] = x
			}
		case []string:
			if len(x) > 0 {
				meta[key] = x
			}
		}
	}
	put("onetrust.number", rec.str("number"))
	put("onetrust.organization", rec.str("organization"))
	put("onetrust.status", rec.key("status"))
	put("onetrust.risk_level", rec.str("riskLevel"))
	put("owners", rec.people("owner"))

	var tags []string
	switch schema {
	case schemaProcessingActivities:
		put("onetrust.purpose", rec.strings(fields["purpose"]))
		put("onetrust.legal_basis", rec.strings(fields["legal_basis"]))
		put("onetrust.retention", rec.str(fields["retention"]))
		if err := d.relate(ctx, id, self, schemaAssets, d.cfg.IncludeAssets, edgeDependsOn); err != nil {
			return err
		}
		if err := d.relate(ctx, id, self, schemaVendors, d.cfg.IncludeVendors, edgeReferences); err != nil {
			return err
		}
		if err := d.relate(ctx, id, self, schemaEntities, d.cfg.IncludeLegalEntities, edgeReferences); err != nil {
			return err
		}
	case schemaAssets:
		put("onetrust.asset_type", rec.str("type"))
		put("onetrust.hosting_location", rec.str("location"))
		put("onetrust.hosting_provider", rec.str("hostingProvider"))
		put("onetrust.hosting_type", rec.str("hostingType"))
		put("onetrust.retention", rec.str("dataRetention"))
		if owners := appendOnce(rec.people("owner"), rec.people("technicalOwner")...); len(owners) > 0 {
			meta["owners"] = owners
		}
		if err := d.relate(ctx, id, self, schemaVendors, d.cfg.IncludeVendors, edgeReferences); err != nil {
			return err
		}
	case schemaVendors:
		put("onetrust.services", rec.str("type"))
		put("onetrust.criticality", rec.str("vendorCriticality"))
		put("onetrust.classification", rec.str("vendorClassification"))
		put("onetrust.headquarters", rec.str("location"))
	case schemaEntities:
		put("onetrust.location", rec.str("primaryOperatingLocation"))
	}

	if d.cfg.IncludePersonalData && (schema == schemaProcessingActivities || schema == schemaAssets) {
		h, err := d.personalData(ctx, id, self)
		if err != nil {
			return err
		}
		put("onetrust.data_subject_categories", h.subjects)
		put("onetrust.data_categories", h.categories)
		put("onetrust.data_elements", h.elements)
		for _, cat := range h.categories {
			if s := slug(cat); s != "" {
				tags = appendOnce(tags, personalDataTagPrefix+s)
			}
		}
	}

	d.add(pluginsdk.Asset{
		MRN: &self, Name: &name, Type: assetType, Providers: []string{providerOneTrust},
		Description: optional(rec.str("description")), Metadata: meta, Tags: d.tags(tags),
	})

	if schema == schemaAssets {
		d.attachNative(id, name, meta, tags)
	}
	return nil
}

// relate draws an edge from a record to each record of another type it is linked to, when that type is catalogued and the record was listed.
func (d *discovery) relate(ctx context.Context, id, self, other string, include bool, edgeType string) error {
	if !include {
		return nil
	}
	rels, err := d.c.listRelations(ctx, id, other)
	if err != nil {
		return fmt.Errorf("listing the %s linked to OneTrust record %s: %w", other, id, err)
	}
	for _, r := range rels {
		if target, ok := d.mrns[strings.TrimSpace(r.InventoryID)]; ok && target != self {
			d.edge(self, target, edgeType)
		}
	}
	return nil
}

// personalData reads the data elements linked to a record and records them for the glossary.
func (d *discovery) personalData(ctx context.Context, id, self string) (holding, error) {
	items, err := d.c.listPersonalData(ctx, id)
	if err != nil {
		return holding{}, fmt.Errorf("listing the personal data of OneTrust record %s: %w", id, err)
	}
	var h holding
	for _, it := range items {
		if it.Hidden || it.DataElement == nil {
			continue
		}
		el := oneLine(it.DataElement.Name)
		if el == "" {
			continue
		}
		h.elements = appendOnce(h.elements, el)
		e := d.elements[el]
		if e == nil {
			e = &element{definition: text(it.DataElement.Description)}
			d.elements[el] = e
		}
		e.assets = appendOnce(e.assets, self)
		for _, cat := range it.DataCategories {
			if n := oneLine(cat.Name); n != "" {
				h.categories = appendOnce(h.categories, n)
				e.categories = appendOnce(e.categories, n)
				if _, ok := d.categories[n]; !ok || d.categories[n] == "" {
					d.categories[n] = text(cat.Description)
				}
			}
		}
		for _, cl := range it.Classifications {
			e.classifications = appendOnce(e.classifications, oneLine(cl.Name))
		}
		if it.DataSubjectType != nil {
			h.subjects = appendOnce(h.subjects, oneLine(it.DataSubjectType.Name))
		}
	}
	sort.Strings(h.elements)
	sort.Strings(h.categories)
	sort.Strings(h.subjects)
	return h, nil
}

// attachNative adds an inventory asset's details to the asset another plugin catalogues for it, when asset_mappings names one or Data Catalog links the inventory asset to a database.
func (d *discovery) attachNative(id, name string, meta map[string]any, tags []string) {
	var n native
	if v, ok := d.cfg.AssetMappings[name]; ok {
		n, _ = mappedNative(v)
		if n.mrn.Zone == "" {
			n.mrn = n.mrn.WithZone(d.zone("", n.technology))
		}
	} else if l, ok := d.linked[id]; ok {
		n = l
	} else {
		return
	}
	m := maps.Clone(meta)
	delete(m, "onetrust.id")
	delete(m, "onetrust.number")
	m["onetrust.system"] = name
	parts := n.mrn.Path()
	label := n.mrn.Name
	if len(parts) > 0 {
		label = parts[len(parts)-1]
	}
	d.addNative(n, label, m, tags)
}

// addNative sends an asset another plugin catalogues, attach-only unless attach_only is off, merging what two sources say about the same MRN.
func (d *discovery) addNative(n native, name string, meta map[string]any, tags []string) {
	key := n.mrn.String()
	d.nativeTags[key] = appendOnce(d.nativeTags[key], tags...)
	if i, ok := d.natives[key]; ok {
		for k, v := range meta {
			if _, exists := d.assets[i].Metadata[k]; !exists {
				d.assets[i].Metadata[k] = v
			}
		}
		return
	}
	d.natives[key] = len(d.assets)
	d.add(pluginsdk.Asset{
		MRN: &key, Name: &name, Type: n.assetType, Providers: []string{n.provider},
		Metadata: meta, AttachOnly: d.cfg.AttachOnly,
	})
}

// zone is the zone of the native pipeline for a data source or technology, from system_zones.
func (d *discovery) zone(dataSource, technology string) string {
	for _, k := range []string{dataSource, technology} {
		if k == "" {
			continue
		}
		if z, ok := d.cfg.SystemZones[k]; ok {
			return strings.TrimSpace(z)
		}
		for key, z := range d.cfg.SystemZones {
			if strings.EqualFold(key, k) {
				return strings.TrimSpace(z)
			}
		}
	}
	return ""
}

func (d *discovery) add(a pluginsdk.Asset) {
	d.assets = append(d.assets, a)
}

func (d *discovery) edge(source, target, edgeType string) {
	key := source + "\x00" + target + "\x00" + edgeType
	if d.seen[key] {
		return
	}
	d.seen[key] = true
	d.edges = append(d.edges, pluginsdk.LineageEdge{Source: source, Target: target, Type: edgeType})
}

// tags is the pipeline's tags followed by OneTrust's, sorted, each once.
func (d *discovery) tags(own []string) []string {
	own = slices.Clone(own)
	sort.Strings(own)
	out := appendOnce(slices.Clone([]string(d.cfg.Tags)), own...)
	if len(out) == 0 {
		return nil
	}
	return out
}

// result finishes the run: sorted tags on merged native assets, and the glossary of data categories and the elements under them.
func (d *discovery) result() *pluginsdk.DiscoveryResult {
	for key, i := range d.natives {
		d.assets[i].Tags = d.tags(d.nativeTags[key])
	}
	res := &pluginsdk.DiscoveryResult{Assets: d.assets, Lineage: d.edges}
	if res.Assets == nil {
		res.Assets = []pluginsdk.Asset{}
	}
	if res.Lineage == nil {
		res.Lineage = []pluginsdk.LineageEdge{}
	}
	cats := slices.Sorted(maps.Keys(d.categories))
	for _, c := range cats {
		def := d.categories[c]
		if def == "" {
			def = "Category of personal data in OneTrust's data inventory."
		}
		res.GlossaryTerms = append(res.GlossaryTerms, pluginsdk.GlossaryTerm{Name: c, Definition: def, Tags: slices.Clone([]string(d.cfg.Tags))})
	}
	for _, name := range slices.Sorted(maps.Keys(d.elements)) {
		e := d.elements[name]
		if _, clash := d.categories[name]; clash {
			log.Warn().Str("element", name).Msg("Skipping a OneTrust data element named like a data category")
			continue
		}
		def := e.definition
		if def == "" {
			def = "Data element in OneTrust's data inventory."
		}
		t := pluginsdk.GlossaryTerm{Name: name, Definition: def, AssetMRNs: slices.Sorted(slices.Values(e.assets)), Tags: slices.Clone([]string(d.cfg.Tags))}
		if len(e.categories) > 0 {
			t.Parent = slices.Min(e.categories)
		}
		for _, cl := range e.classifications {
			if s := slug(cl); s != "" {
				t.Tags = appendOnce(t.Tags, "classification:"+s)
			}
		}
		res.GlossaryTerms = append(res.GlossaryTerms, t)
	}
	return res
}

func optional(s string) *string {
	if s = strings.TrimSpace(s); s == "" {
		return nil
	}
	return &s
}

func text(p *string) string {
	if p == nil {
		return ""
	}
	return strings.TrimSpace(*p)
}
