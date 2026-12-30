package datahub

import (
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// sourceName is what DataHub-sourced properties are recorded under on an asset, distinct from the provider so an asset a native plugin also catalogues shows both contributions.
const sourceName = "DataHub"

// collector accumulates what one run produces and remembers the MRN of every imported entity by URN, which is how lineage, which names entities by URN, is resolved.
type collector struct {
	config  *Config
	now     time.Time
	ui      string
	assets  []pluginsdk.Asset
	lineage []pluginsdk.LineageEdge
	terms   []pluginsdk.GlossaryTerm

	mrnByURN map[string]string
	// assetByMRN is the index of each MRN in assets, so two entities on one MRN become one asset.
	assetByMRN map[string]int
	// aliases sends a dbt source to the warehouse table DataHub links it to as a sibling.
	aliases map[string]string
	// parentOf is each entity's direct container, data flow or dashboard, for CONTAINS edges.
	parentOf map[string]string
	// chartDashboard is the dashboard id a chart sits on, which names a Looker chart.
	chartDashboard map[string]string
	termNames      map[string]string
	domainURNs     []string
	pending        []pendingLineage
	merged         [][2]string
}

// pendingLineage is what an imported entity said about its upstreams, resolved once every asset exists.
type pendingLineage struct {
	urn      string
	kind     string
	upstream *lineageResult
	fine     []fineGrainedLineage
}

func newCollector(config *Config) *collector {
	return &collector{
		config:         config,
		now:            time.Now().UTC(),
		ui:             uiBase(config.URL, config.UIURL),
		mrnByURN:       map[string]string{},
		assetByMRN:     map[string]int{},
		aliases:        map[string]string{},
		parentOf:       map[string]string{},
		chartDashboard: map[string]string{},
		termNames:      map[string]string{},
	}
}

// zoneFor is the zone of an environment: its env_zones entry, otherwise the zone setting.
func (c *collector) zoneFor(env string) string {
	for k, v := range c.config.EnvZones {
		if strings.EqualFold(k, env) && v != "" {
			return v
		}
	}
	return c.config.Zone
}

// inScope reports whether an entity passes the run's filters. DataHub applies the platform and domain filters too; they are checked again here so that what the plugin imports never depends on how a server reads a filter.
func (c *collector) inScope(cm common, platform string) bool {
	if cm.Status != nil && cm.Status.Removed {
		return false
	}
	if len(c.config.Platforms) > 0 && !slices.ContainsFunc(c.config.Platforms, func(p string) bool { return platformOf(strings.TrimSpace(p)) == platform }) {
		return false
	}
	if len(c.domainURNs) > 0 && (cm.Domain == nil || !slices.Contains(c.domainURNs, cm.Domain.Domain.URN)) {
		return false
	}
	if len(c.config.Containers) > 0 {
		if !c.inContainer(cm) {
			return false
		}
	}
	return true
}

// inContainer reports whether an entity is one of the configured containers or below one.
func (c *collector) inContainer(cm common) bool {
	matches := func(urn, name string) bool {
		return slices.ContainsFunc(c.config.Containers, func(want string) bool {
			want = strings.TrimSpace(want)
			return want == urn || (name != "" && strings.EqualFold(want, name))
		})
	}
	if cm.Properties != nil && strings.HasPrefix(cm.URN, "urn:li:container:") && matches(cm.URN, cm.Properties.Name) {
		return true
	}
	if cm.ParentContainers == nil {
		return false
	}
	for _, p := range cm.ParentContainers.Containers {
		name := ""
		if p.Properties != nil {
			name = p.Properties.Name
		}
		if matches(p.URN, name) {
			return true
		}
	}
	return false
}

// add records an asset under the URN it came from. A second entity on an MRN already taken is merged into the first: quiet for a dataset folded into its bucket, logged otherwise.
func (c *collector) add(urn string, asset pluginsdk.Asset, quiet bool) {
	m := *asset.MRN
	c.mrnByURN[urn] = m
	if _, taken := c.assetByMRN[m]; taken {
		if !quiet {
			c.merged = append(c.merged, [2]string{m, urn})
		}
		return
	}
	c.assetByMRN[m] = len(c.assets)
	c.assets = append(c.assets, asset)
}

// newAsset builds the parts every kind shares: identity, description, provenance, curation, tags, terms and links.
func (c *collector) newAsset(cm common, ref entityRef, env string, t target, metadata map[string]any) pluginsdk.Asset {
	m := t.mrn(c.zoneFor(env))
	name := ref.DisplayName
	if name == "" && len(t.Path) > 0 {
		name = t.Path[len(t.Path)-1]
	}
	if metadata == nil {
		metadata = map[string]any{}
	}

	dh := map[string]any{"urn": cm.URN}
	putIf(dh, "platform", ref.Platform)
	putIf(dh, "env", env)
	putIf(dh, "platform_instance", ref.Instance)
	putIf(dh, "subtypes", ref.SubTypes)
	if cm.Properties != nil {
		putIf(dh, "qualified_name", cm.Properties.QualifiedName)
	}
	if len(ref.Properties) > 0 {
		dh["custom_properties"] = ref.Properties
	}
	link := c.entityURL(ref.Kind, cm.URN)
	putIf(dh, "url", link)
	metadata["datahub"] = dh

	putIf(metadata, "owners", ownerNames(cm.Ownership))
	if cm.Domain != nil {
		putIf(metadata, "domain", refName(cm.Domain.Domain.URN, cm.Domain.Domain.Properties))
	}
	terms := c.termNamesOf(cm.GlossaryTerms)
	putIf(metadata, "glossary_terms", terms)

	asset := pluginsdk.Asset{
		Name:      &name,
		MRN:       &m,
		Type:      t.Type,
		Providers: []string{t.Provider},
		Metadata:  metadata,
		Schema:    map[string]string{},
		Tags:      c.tagsFor(cm, terms, metadata),
		Sources: []pluginsdk.AssetSource{{
			Name:       sourceName,
			LastSyncAt: c.now,
			Properties: metadata,
			Priority:   c.config.SourcePriority,
		}},
	}
	if c.config.IncludeGlossary && len(terms) > 0 {
		asset.Terms = terms
	}
	if d := description(cm); d != "" {
		asset.Description = &d
	}

	if link != "" {
		asset.ExternalLinks = append(asset.ExternalLinks, pluginsdk.AssetExternalLink{Name: "DataHub", Icon: "mdi:database-search", URL: link})
	}
	if cm.Properties != nil && webLink(cm.Properties.ExternalURL) != "" {
		asset.ExternalLinks = append(asset.ExternalLinks, pluginsdk.AssetExternalLink{Name: "Open in " + t.Provider, Icon: "mdi:open-in-new", URL: webLink(cm.Properties.ExternalURL)})
	}
	for _, l := range c.config.ExternalLinks {
		asset.ExternalLinks = append(asset.ExternalLinks, pluginsdk.AssetExternalLink{Name: l.Name, Icon: l.Icon, URL: l.URL})
	}
	return asset
}

// description is the curated description when someone edited one in DataHub, otherwise the ingested one, which is what DataHub itself shows.
func description(cm common) string {
	if cm.EditableProperties != nil {
		if d := strings.TrimSpace(cm.EditableProperties.Description); d != "" {
			return d
		}
	}
	if cm.Properties != nil {
		return strings.TrimSpace(cm.Properties.Description)
	}
	return ""
}

// entityURL is the DataHub UI address of an entity.
func (c *collector) entityURL(kind, urn string) string {
	if !c.config.LinkToDataHub || urn == "" || c.ui == "" {
		return ""
	}
	route := map[string]string{
		kindDataset: "dataset", kindContainer: "container", kindDashboard: "dashboard", kindChart: "chart",
		kindDataFlow: "pipelines", kindDataJob: "tasks", kindMLModel: "mlModels", "glossaryTerm": "glossaryTerm", "glossaryNode": "glossaryNode",
	}[kind]
	if route == "" {
		return ""
	}
	return c.ui + "/" + route + "/" + url.PathEscape(urn)
}

func (c *collector) tagsFor(cm common, terms []string, metadata map[string]any) []string {
	var tags []string
	if c.config.TagsFromDataHub {
		tags = append(tags, tagNames(cm.Tags)...)
	}
	if c.config.GlossaryTermsAsTags {
		tags = append(tags, terms...)
	}
	return append(tags, pluginsdk.InterpolateTags(c.config.Tags, metadata)...)
}

func (c *collector) termNamesOf(t *glossaryTerms) []string {
	if t == nil {
		return nil
	}
	var names []string
	for _, a := range t.Terms {
		name := c.termNames[a.Term.URN]
		if name == "" {
			name = refName(a.Term.URN, a.Term.Properties)
		}
		if name != "" && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

func tagNames(t *globalTags) []string {
	if t == nil {
		return nil
	}
	var names []string
	for _, a := range t.Tags {
		if name := refName(a.Tag.URN, a.Tag.Properties); name != "" && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

// refName is an entity's display name, or the id at the end of its URN when it has none.
func refName(urn string, props *nameProps) string {
	if props != nil && strings.TrimSpace(props.Name) != "" {
		return strings.TrimSpace(props.Name)
	}
	if i := strings.LastIndex(urn, ":"); i >= 0 {
		return urn[i+1:]
	}
	return urn
}

// ownerNames names each owner the way Marmot's other catalog importers do: the user's or group's display name, falling back to the username or group name.
func ownerNames(o *ownership) []string {
	if o == nil {
		return nil
	}
	var names []string
	for _, owner := range o.Owners {
		var name string
		if p := owner.Owner.Properties; p != nil {
			name = firstNonEmpty(p.DisplayName, p.FullName)
		}
		name = firstNonEmpty(name, owner.Owner.Username, owner.Owner.Name, refName(owner.Owner.URN, nil))
		if name != "" && !slices.Contains(names, name) {
			names = append(names, name)
		}
	}
	return names
}

func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

func customProps(p *entityProperties) map[string]string {
	if p == nil || len(p.CustomProperties) == 0 {
		return nil
	}
	out := make(map[string]string, len(p.CustomProperties))
	for _, cp := range p.CustomProperties {
		if cp.Value == nil {
			continue
		}
		if value := cleanAddressesIn(*cp.Value); value != "" || *cp.Value == "" {
			out[cp.Key] = value
		}
	}
	return out
}

// parentNames are the names of an entity's containers, outermost first. DataHub lists them nearest first.
func parentNames(cm common) []string {
	if cm.ParentContainers == nil {
		return nil
	}
	names := make([]string, 0, len(cm.ParentContainers.Containers))
	for i := len(cm.ParentContainers.Containers) - 1; i >= 0; i-- {
		p := cm.ParentContainers.Containers[i]
		names = append(names, refName(p.URN, p.Properties))
	}
	return names
}

func subTypes(cm common) []string {
	if cm.SubTypes == nil {
		return nil
	}
	return cm.SubTypes.TypeNames
}

func instanceOf(cm common) string {
	if cm.DataPlatformInstance == nil {
		return ""
	}
	return instanceID(cm.DataPlatformInstance.InstanceID)
}

func displayName(cm common) string {
	if cm.Properties == nil {
		return ""
	}
	return strings.TrimSpace(cm.Properties.Name)
}

func (c *collector) track(urn, kind string, upstream *lineageResult, fine []fineGrainedLineage) {
	if upstream == nil && len(fine) == 0 {
		return
	}
	c.pending = append(c.pending, pendingLineage{urn: urn, kind: kind, upstream: upstream, fine: fine})
}

func (c *collector) lineageVars() map[string]any {
	return map[string]any{"withLineage": c.config.IncludeLineage, "lineageCount": lineagePage}
}

func (c *collector) discoverDatasets(ctx context.Context, cl *client) error {
	datasets, err := scrollAll[dataset](ctx, cl, opDatasets, datasetQuery, "DATASET", c.filters(), c.config.PageSize, c.lineageVars())
	if err != nil {
		return fmt.Errorf("listing datasets: %w", err)
	}
	for _, d := range datasets {
		platform, name, env, ok := datasetKey(d.URN)
		if !ok {
			return fmt.Errorf("dataset %q has a URN the plugin cannot read", d.URN)
		}
		if !c.inScope(d.common, platform) {
			continue
		}
		instance := instanceOf(d.common)
		ref := entityRef{
			Kind: kindDataset, Platform: platform, Name: stripInstance(name, instance), Instance: instance,
			SubTypes: subTypes(d.common), Containers: parentNames(d.common), Properties: customProps(d.Properties), DisplayName: displayName(d.common),
		}

		// A dbt source is the warehouse table it reads. DataHub links the two as siblings; the warehouse table is the asset.
		if platform == "dbt" && hasSubType(ref.SubTypes, "source") {
			if sibling := warehouseSibling(d); sibling != "" {
				c.aliases[d.URN] = sibling
				continue
			}
		}

		t := nativeTarget(ref)
		folded := false
		if platform == "s3" || platform == "gcs" {
			if ot, ok := objectTarget(ref); ok {
				if c.config.IncludeObjectPaths {
					t = ot
				} else {
					folded = true
				}
			}
		}

		if folded {
			// The dataset is a path inside a bucket and the bucket is the asset: it carries the bucket's identity and nothing of the path's description or schema, which describe the path.
			bucket := entityRef{Kind: kindDataset, Platform: platform, DisplayName: t.Path[0]}
			asset := c.newAsset(common{URN: d.URN}, bucket, env, t, nil)
			delete(asset.Metadata, "datahub")
			asset.ExternalLinks = nil
			c.add(d.URN, asset, true)
			c.track(d.URN, kindDataset, d.Upstream, d.FineGrainedLineages)
			continue
		}

		if ref.DisplayName == "" {
			ref.DisplayName = lastLevel(ref.Name)
		}
		metadata := map[string]any{}
		asset := c.newAsset(d.common, ref, env, t, metadata)
		c.addColumns(&asset, d)
		c.add(d.URN, asset, false)
		if d.Container != nil {
			c.parentOf[d.URN] = d.Container.URN
		}
		c.track(d.URN, kindDataset, d.Upstream, d.FineGrainedLineages)
	}
	log.Debug().Int("count", len(datasets)).Msg("Read DataHub datasets")
	return nil
}

func lastLevel(name string) string {
	name = strings.TrimRight(name, "/")
	if i := strings.LastIndexAny(name, "./"); i >= 0 {
		return name[i+1:]
	}
	return name
}

// warehouseSibling is the URN of the first sibling of a dbt dataset that is not itself a dbt dataset.
func warehouseSibling(d dataset) string {
	if d.Siblings == nil {
		return ""
	}
	for _, s := range d.Siblings.Siblings {
		if platform, _, _, ok := datasetKey(s.URN); ok && platform != "dbt" {
			return s.URN
		}
	}
	return ""
}

// addColumns attaches the schema in the shape Marmot's database plugins use: a JSON array under the schema's columns key. A description or tag someone edited in DataHub is merged onto the ingested field.
func (c *collector) addColumns(asset *pluginsdk.Asset, d dataset) {
	if d.SchemaMetadata == nil || len(d.SchemaMetadata.Fields) == 0 {
		return
	}
	type edit struct {
		description string
		tags        []string
	}
	edits := map[string]edit{}
	if d.EditableSchemaMetadata != nil {
		for _, e := range d.EditableSchemaMetadata.EditableSchemaFieldInfo {
			edits[e.FieldPath] = edit{description: strings.TrimSpace(e.Description), tags: tagNames(e.Tags)}
		}
	}

	var keys []string
	columns := make([]map[string]any, 0, len(d.SchemaMetadata.Fields))
	for _, f := range d.SchemaMetadata.Fields {
		name := fieldName(f.FieldPath)
		if name == "" {
			continue
		}
		col := map[string]any{"column_name": name, "data_type": firstNonEmpty(f.NativeDataType, f.Type), "is_nullable": f.Nullable}
		e := edits[f.FieldPath]
		if desc := firstNonEmpty(e.description, f.Description); desc != "" {
			col["comment"] = desc
		}
		primary := f.IsPartOfKey || slices.Contains(d.SchemaMetadata.PrimaryKeys, f.FieldPath) || slices.Contains(d.SchemaMetadata.PrimaryKeys, name)
		col["is_primary_key"] = primary
		if primary {
			keys = append(keys, name)
		}
		tags := tagNames(f.Tags)
		for _, t := range e.tags {
			if !slices.Contains(tags, t) {
				tags = append(tags, t)
			}
		}
		if len(tags) > 0 {
			col["tags"] = tags
		}
		columns = append(columns, col)
	}
	if len(columns) == 0 {
		return
	}
	encoded, err := json.Marshal(columns)
	if err != nil {
		return
	}
	asset.Schema["columns"] = string(encoded)
	asset.Metadata["column_count"] = len(columns)
	putIf(asset.Metadata, "primary_key", keys)
}

// annotation is one type annotation in a version 2 field path, which may itself hold a dot, as in [version=2.0].
var annotation = regexp.MustCompile(`\[[^\]]*\]`)

// fieldName turns a DataHub field path into a column name. Version 2 paths carry type annotations, [version=2.0].[type=struct].[type=string].address.city, which are dropped to leave address.city.
func fieldName(path string) string {
	if !strings.HasPrefix(path, "[") {
		return path
	}
	var kept []string
	for _, part := range strings.Split(annotation.ReplaceAllString(path, ""), ".") {
		if part == "" {
			continue
		}
		kept = append(kept, part)
	}
	return strings.Join(kept, ".")
}

func (c *collector) discoverContainers(ctx context.Context, cl *client) error {
	containers, err := scrollAll[container](ctx, cl, opContainers, containerQuery, "CONTAINER", c.filters(), c.config.PageSize, nil)
	if err != nil {
		return fmt.Errorf("listing containers: %w", err)
	}
	for _, ct := range containers {
		platform := ""
		if ct.Platform != nil {
			platform = platformOf(ct.Platform.Name)
		}
		if !c.inScope(ct.common, platform) || displayName(ct.common) == "" {
			continue
		}
		props := customProps(ct.Properties)
		ref := entityRef{
			Kind: kindContainer, Platform: platform, Name: displayName(ct.common), Instance: instanceOf(ct.common),
			SubTypes: subTypes(ct.common), Containers: parentNames(ct.common), Properties: props, DisplayName: displayName(ct.common),
		}
		asset := c.newAsset(ct.common, ref, props["env"], nativeTarget(ref), nil)
		c.add(ct.URN, asset, false)
		if ct.Container != nil {
			c.parentOf[ct.URN] = ct.Container.URN
		}
	}
	log.Debug().Int("count", len(containers)).Msg("Read DataHub containers")
	return nil
}

func (c *collector) discoverDashboards(ctx context.Context, cl *client) error {
	dashboards, err := scrollAll[dashboard](ctx, cl, opDashboards, dashboardQuery, "DASHBOARD", c.filters(), c.config.PageSize, c.lineageVars())
	if err != nil {
		return fmt.Errorf("listing dashboards: %w", err)
	}
	for _, db := range dashboards {
		platform := platformOf(firstNonEmpty(db.Tool, platformName(db.common)))
		if !c.inScope(db.common, platform) {
			continue
		}
		ref := entityRef{
			Kind: kindDashboard, Platform: platform, Name: db.DashboardID, Instance: instanceOf(db.common),
			SubTypes: subTypes(db.common), Containers: parentNames(db.common), Properties: customProps(db.Properties), DisplayName: displayName(db.common),
		}
		metadata := map[string]any{}
		charts := 0
		if db.Charts != nil {
			for _, r := range db.Charts.Relationships {
				if r.Entity == nil || r.Entity.URN == "" {
					continue
				}
				charts++
				c.chartDashboard[r.Entity.URN] = db.DashboardID
				c.parentOf[r.Entity.URN] = db.URN
			}
		}
		putIf(metadata, "chart_count", charts)
		c.add(db.URN, c.newAsset(db.common, ref, "", nativeTarget(ref), metadata), false)
		if db.Container != nil {
			c.parentOf[db.URN] = db.Container.URN
		}
		c.track(db.URN, kindDashboard, db.Upstream, nil)
	}
	log.Debug().Int("count", len(dashboards)).Msg("Read DataHub dashboards")
	return nil
}

func (c *collector) discoverCharts(ctx context.Context, cl *client) error {
	charts, err := scrollAll[chart](ctx, cl, opCharts, chartQuery, "CHART", c.filters(), c.config.PageSize, c.lineageVars())
	if err != nil {
		return fmt.Errorf("listing charts: %w", err)
	}
	for _, ch := range charts {
		platform := platformOf(firstNonEmpty(ch.Tool, platformName(ch.common)))
		if !c.inScope(ch.common, platform) {
			continue
		}
		ref := entityRef{
			Kind: kindChart, Platform: platform, Name: ch.ChartID, Instance: instanceOf(ch.common), Dashboard: c.chartDashboard[ch.URN],
			SubTypes: subTypes(ch.common), Containers: parentNames(ch.common), Properties: customProps(ch.Properties), DisplayName: displayName(ch.common),
		}
		metadata := map[string]any{}
		if ch.Properties != nil {
			putIf(metadata, "chart_type", ch.Properties.Type)
		}
		c.add(ch.URN, c.newAsset(ch.common, ref, "", nativeTarget(ref), metadata), false)
		if _, onDashboard := c.parentOf[ch.URN]; !onDashboard && ch.Container != nil {
			c.parentOf[ch.URN] = ch.Container.URN
		}
		c.track(ch.URN, kindChart, ch.Upstream, nil)
	}
	log.Debug().Int("count", len(charts)).Msg("Read DataHub charts")
	return nil
}

func (c *collector) discoverDataFlows(ctx context.Context, cl *client) error {
	flows, err := scrollAll[dataFlow](ctx, cl, opDataFlows, dataFlowQuery, "DATA_FLOW", c.filters(), c.config.PageSize, nil)
	if err != nil {
		return fmt.Errorf("listing data flows: %w", err)
	}
	for _, f := range flows {
		platform := platformOf(firstNonEmpty(f.Orchestrator, platformName(f.common)))
		if !c.inScope(f.common, platform) {
			continue
		}
		ref := entityRef{
			Kind: kindDataFlow, Platform: platform, Name: f.FlowID, Instance: instanceOf(f.common),
			SubTypes: subTypes(f.common), Containers: parentNames(f.common), Properties: customProps(f.Properties), DisplayName: firstNonEmpty(displayName(f.common), f.FlowID),
		}
		metadata := map[string]any{}
		if f.Properties != nil {
			putIf(metadata, "project", f.Properties.Project)
		}
		putIf(metadata, "cluster", f.Cluster)
		c.add(f.URN, c.newAsset(f.common, ref, f.Cluster, nativeTarget(ref), metadata), false)
		if f.Container != nil {
			c.parentOf[f.URN] = f.Container.URN
		}
	}
	log.Debug().Int("count", len(flows)).Msg("Read DataHub data flows")
	return nil
}

func (c *collector) discoverDataJobs(ctx context.Context, cl *client) error {
	jobs, err := scrollAll[dataJob](ctx, cl, opDataJobs, dataJobQuery, "DATA_JOB", c.filters(), c.config.PageSize, c.lineageVars())
	if err != nil {
		return fmt.Errorf("listing data jobs: %w", err)
	}
	for _, j := range jobs {
		if j.DataFlow == nil {
			return fmt.Errorf("data job %q has no data flow", j.URN)
		}
		platform := platformOf(j.DataFlow.Orchestrator)
		if !c.inScope(j.common, platform) {
			continue
		}
		ref := entityRef{
			Kind: kindDataJob, Platform: platform, Name: j.JobID, Flow: j.DataFlow.FlowID, Instance: instanceOf(j.common),
			SubTypes: subTypes(j.common), Containers: parentNames(j.common), Properties: customProps(j.Properties), DisplayName: firstNonEmpty(displayName(j.common), j.JobID),
		}
		metadata := map[string]any{}
		putIf(metadata, "flow", j.DataFlow.FlowID)
		c.add(j.URN, c.newAsset(j.common, ref, j.DataFlow.Cluster, nativeTarget(ref), metadata), false)
		c.parentOf[j.URN] = j.DataFlow.URN
		var fine []fineGrainedLineage
		if j.InputOutput != nil {
			fine = j.InputOutput.FineGrainedLineages
		}
		c.track(j.URN, kindDataJob, j.Upstream, fine)
	}
	log.Debug().Int("count", len(jobs)).Msg("Read DataHub data jobs")
	return nil
}

func (c *collector) discoverMLModels(ctx context.Context, cl *client) error {
	models, err := scrollAll[mlModel](ctx, cl, opMLModels, mlModelQuery, "MLMODEL", c.filters(), c.config.PageSize, c.lineageVars())
	if err != nil {
		return fmt.Errorf("listing ML models: %w", err)
	}
	for _, m := range models {
		platform := platformName(m.common)
		if !c.inScope(m.common, platform) {
			continue
		}
		ref := entityRef{
			Kind: kindMLModel, Platform: platform, Name: m.Name, Instance: instanceOf(m.common),
			Properties: customProps(m.Properties), DisplayName: firstNonEmpty(displayName(m.common), m.Name),
		}
		metadata := map[string]any{}
		if m.Properties != nil {
			putIf(metadata, "model_type", m.Properties.Type)
			putIf(metadata, "version", m.Properties.Version)
		}
		c.add(m.URN, c.newAsset(m.common, ref, m.Origin, nativeTarget(ref), metadata), false)
		c.track(m.URN, kindMLModel, m.Upstream, nil)
	}
	log.Debug().Int("count", len(models)).Msg("Read DataHub ML models")
	return nil
}

func platformName(cm common) string {
	if cm.Platform == nil {
		return ""
	}
	return platformOf(cm.Platform.Name)
}

// linkStructure adds a CONTAINS edge from each imported container, data flow or dashboard to each imported entity directly inside it.
func (c *collector) linkStructure() {
	children := make([]string, 0, len(c.parentOf))
	for child := range c.parentOf {
		children = append(children, child)
	}
	sort.Strings(children)
	seen := map[string]bool{}
	for _, child := range children {
		parent, ok := c.mrnByURN[c.parentOf[child]]
		if !ok {
			continue
		}
		target, ok := c.mrnByURN[child]
		if !ok || parent == target {
			continue
		}
		key := parent + "\x00" + target
		if seen[key] {
			continue
		}
		seen[key] = true
		c.lineage = append(c.lineage, pluginsdk.LineageEdge{Source: parent, Target: target, Type: "CONTAINS"})
	}
}

// putIf writes a metadata key only when the value carries information.
func putIf(metadata map[string]any, key string, value any) {
	switch v := value.(type) {
	case string:
		if v == "" {
			return
		}
	case int:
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
