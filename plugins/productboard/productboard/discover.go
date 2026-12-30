package productboard

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	// maxCustomFields caps the custom field names kept on a product.
	maxCustomFields = 200
	// maxTeams caps the team names kept on an entity.
	maxTeams = 50
	// maxParentDepth bounds a walk up the hierarchy, so a loop in what Productboard sends cannot hang a run.
	maxParentDepth = 32
)

// assetTypes maps an API entity type to the asset type it becomes.
var assetTypes = map[string]string{
	apiProduct:      productType,
	apiComponent:    componentType,
	apiFeature:      featureType,
	apiSubfeature:   featureType,
	apiObjective:    objectiveType,
	apiKeyResult:    keyResultType,
	apiRelease:      releaseType,
	apiReleaseGroup: releaseGroupType,
}

// customFieldTypes are the entity types whose custom field definitions are kept on each product.
var customFieldTypes = []string{apiProduct, apiComponent, apiFeature, apiSubfeature}

// typesToRead are the entity types a run reads, in order, as the config asks.
func typesToRead(config *Config) []string {
	types := []string{apiProduct, apiComponent, apiFeature, apiSubfeature}
	if config.IncludeObjectives {
		types = append(types, apiObjective, apiKeyResult)
	}
	if config.IncludeReleases {
		types = append(types, apiReleaseGroup, apiRelease)
	}
	return types
}

// Discover catalogues the product hierarchy, objectives and releases in scope. Any read that fails fails the run, so a denied read never wipes metadata or reads as a removal. No call it makes reads a note, a company, a user or a member.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c, err := s.newAPIClient(ctx, config, "marmot-plugin-productboard")
	if err != nil {
		return nil, err
	}
	configs, err := listConfigurations(ctx, c)
	if err != nil {
		return nil, err
	}
	wanted := wantedFields
	if !config.IncludeDescriptions {
		wanted = slices.DeleteFunc(slices.Clone(wanted), func(f string) bool { return f == "description" })
	}
	b := newBuilder(config, configs)
	b.result.NotRead = notOffered(configs, typesToRead(config))
	for _, t := range typesToRead(config) {
		cfg, ok := configs[t]
		if !ok {
			// A type the workspace does not have, such as objectives on a plan without them, is not an error.
			log.Debug().Str("type", t).Msg("Productboard workspace has no entities of this type")
			continue
		}
		got, err := listEntities(ctx, c, t, fieldsFor(cfg, wanted))
		if err != nil {
			return nil, err
		}
		b.addEntities(got)
	}
	b.result.NotRead = append(b.result.NotRead, b.cameEmpty()...)
	if config.JiraSite != "" {
		if b.jira, err = jiraConnections(ctx, c); err != nil {
			return nil, err
		}
	}
	if len(config.Products) > 0 {
		for _, id := range config.Products {
			if e, ok := b.byID[id]; !ok || e.Type != apiProduct {
				return nil, fmt.Errorf("product %s is not one the Productboard token can see; check the ID or remove it from products", id)
			}
		}
	}
	if err := b.build(); err != nil {
		return nil, err
	}
	sayWhoMaySee(b.result, config.IncludeLimited, func(string) string { return closedReason })
	log.Info().
		Int("assets", len(b.result.Assets)).
		Int("lineage", len(b.result.Lineage)).
		Int("documentation", len(b.result.Documentation)).
		Msg("Productboard discovery completed")
	return b.result, nil
}

// notOffered names the asset types Productboard doesn't offer, which earlier runs may have found. Subfeatures are features too, but a workspace may never have had them, and naming features for that would keep every deleted one.
func notOffered(configs map[string]*configuration, types []string) []pluginsdk.NotRead {
	named := map[string]bool{}
	var out []pluginsdk.NotRead
	for _, t := range types {
		if t == apiSubfeature && configs[apiFeature] != nil {
			continue
		}
		if assetType := assetTypes[t]; configs[t] == nil && !named[assetType] {
			named[assetType] = true
			out = append(out, pluginsdk.NotRead{Type: assetType, Reason: "Productboard doesn't offer all " + strings.ToLower(assetType) + "s to this token. The workspace's plan may have changed."})
		}
	}
	return out
}

// cameEmpty names products, components and features when a list of theirs came back empty though others show that some are there: products hold the rest, and a feature or a subfeature names what it sits in. Without that Marmot itself doubts a run that finds none of several.
func (b *builder) cameEmpty() []pluginsdk.NotRead {
	came, orphan := map[string]bool{}, false
	for _, e := range b.order {
		came[e.Type] = true
		orphan = orphan || e.Type == apiFeature && e.parent() != nil && b.parentOf(e) == nil
	}
	below := came[apiComponent] || came[apiFeature]
	var out []pluginsdk.NotRead
	for _, l := range []struct {
		entityType string
		doubtful   bool
	}{
		{apiProduct, below},
		{apiComponent, came[apiProduct] && orphan},
		{apiFeature, came[apiSubfeature]},
	} {
		if l.doubtful && !came[l.entityType] && b.configs[l.entityType] != nil {
			out = append(out, pluginsdk.NotRead{Type: assetTypes[l.entityType], Reason: "Productboard listed no " + l.entityType + ", though there are some. The token may have lost the right to read them."})
		}
	}
	return out
}

// builder turns what was read into assets, edges and documentation.
type builder struct {
	config  *Config
	configs map[string]*configuration
	order   []*entity
	byID    map[string]*entity
	jira    map[string][]string
	// kept memoises which entities this run catalogues.
	kept   map[string]bool
	result *pluginsdk.DiscoveryResult
	seen   map[string]bool
	edges  map[string]bool
}

func newBuilder(config *Config, configs map[string]*configuration) *builder {
	return &builder{
		config: config, configs: configs, byID: map[string]*entity{}, kept: map[string]bool{},
		result: &pluginsdk.DiscoveryResult{}, seen: map[string]bool{}, edges: map[string]bool{},
	}
}

func (b *builder) addEntities(es []entity) {
	for i := range es {
		e := &es[i]
		if _, dup := b.byID[e.ID]; dup {
			continue
		}
		b.byID[e.ID] = e
		b.order = append(b.order, e)
	}
}

func (b *builder) mrnOf(e *entity) string {
	return b.config.AssetMRN(assetTypes[e.Type], provider, e.ID)
}

// parentOf returns an entity's parent when this run read it.
func (b *builder) parentOf(e *entity) *entity {
	if p := e.parent(); p != nil {
		return b.byID[p.ID]
	}
	return nil
}

// keep says whether an entity is catalogued: it is not archived unless the config asks for archived ones, its parent, when it has one, is catalogued too, and an entity under a product is under one the config names.
func (b *builder) keep(e *entity) bool {
	if v, ok := b.kept[e.ID]; ok {
		return v
	}
	b.kept[e.ID] = false // a loop in the hierarchy keeps nothing on it
	v := b.decide(e)
	b.kept[e.ID] = v
	return v
}

func (b *builder) decide(e *entity) bool {
	if e.archived() && !b.config.IncludeArchived {
		return false
	}
	switch e.Type {
	case apiProduct:
		return len(b.config.Products) == 0 || slices.Contains(b.config.Products, e.ID)
	case apiComponent, apiFeature, apiSubfeature:
		// The product hierarchy hangs off a product; an entity whose parent this run did not read is left out, since Productboard always sends the parent.
		p := b.parentOf(e)
		return p != nil && b.keep(p)
	default:
		if e.parent() == nil {
			return true
		}
		p := b.parentOf(e)
		return p != nil && b.keep(p)
	}
}

// ancestor walks up from e to the nearest entity of the given type, or nil.
func (b *builder) ancestor(e *entity, entityType string) *entity {
	cur := b.parentOf(e)
	for depth := 0; cur != nil && depth < maxParentDepth; depth++ {
		if cur.Type == entityType {
			return cur
		}
		cur = b.parentOf(cur)
	}
	return nil
}

func (b *builder) build() error {
	customFields := b.customFields()
	for _, e := range b.order {
		if !b.keep(e) {
			continue
		}
		md := b.metadata(e)
		if e.Type == apiProduct && len(customFields) > 0 {
			md["custom_fields"] = customFields
		}
		mrn := b.mrnOf(e)
		markdown := ""
		if b.config.IncludeDescriptions {
			markdown = descriptionMarkdown(e.description())
		}
		description := ""
		if b.config.IncludeLimited {
			description = excerpt(markdown)
		}
		if !b.add(assetTypes[e.Type], e.name(), mrn, description, e.htmlURL(), md) {
			continue
		}
		if markdown != "" {
			b.result.Documentation = append(b.result.Documentation, pluginsdk.Documentation{MRN: mrn, Content: markdown, Source: provider})
		}
		if p := b.parentOf(e); p != nil && b.keep(p) {
			b.edge(b.mrnOf(p), mrn, containsEdge)
		}
	}
	b.references()
	return nil
}

// references draws REFERENCES edges from features to the releases, objectives and key results they are linked to, whichever side the link was read from, and to the Jira issues connected to them.
func (b *builder) references() {
	isFeature := func(t string) bool { return t == apiFeature || t == apiSubfeature }
	isTarget := func(t string) bool { return t == apiRelease || t == apiObjective || t == apiKeyResult }
	for _, e := range b.order {
		if !b.keep(e) {
			continue
		}
		for _, l := range e.links() {
			other, ok := b.byID[l.ID]
			if !ok || !b.keep(other) {
				continue
			}
			switch {
			case isFeature(e.Type) && isTarget(other.Type):
				b.edge(b.mrnOf(e), b.mrnOf(other), referencesEdge)
			case isTarget(e.Type) && isFeature(other.Type):
				b.edge(b.mrnOf(other), b.mrnOf(e), referencesEdge)
			}
		}
		if isFeature(e.Type) {
			for _, key := range b.jiraKeys(e) {
				b.edge(b.mrnOf(e), jiraIssueMRN(b.config.JiraSite, b.config.JiraZone, key), referencesEdge)
			}
		}
	}
}

// jiraKeys are the keys of the Jira issues connected to a feature, sorted and without repeats.
func (b *builder) jiraKeys(e *entity) []string {
	keys := slices.Clone(b.jira[e.ID])
	slices.Sort(keys)
	return slices.Compact(keys)
}

func (b *builder) metadata(e *entity) map[string]any {
	md := map[string]any{"entity_id": e.ID, "archived": e.archived()}
	if u := e.htmlURL(); u != "" {
		md["url"] = u
	}
	if t := rfc3339(e.CreatedAt); t != "" {
		md["created_at"] = t
	}
	if t := rfc3339(e.UpdatedAt); t != "" {
		md["updated_at"] = t
	}
	if s := e.status(); s != "" && e.Type != apiProduct && e.Type != apiReleaseGroup {
		md["status"] = s
	}
	if tf := e.Fields.Timeframe; tf != nil && e.Type != apiProduct && e.Type != apiComponent && e.Type != apiReleaseGroup {
		if v := capText(oneLine(tf.StartDate), 32); v != "" {
			md["timeframe_start"] = v
		}
		if v := capText(oneLine(tf.EndDate), 32); v != "" {
			md["timeframe_end"] = v
		}
		if v := capText(oneLine(tf.Granularity), 32); v != "" {
			md["timeframe_granularity"] = v
		}
	}
	if teams := teamNames(e.Fields.Teams); len(teams) > 0 && e.Type != apiRelease && e.Type != apiReleaseGroup {
		md["teams"] = teams
	}
	parent := b.parentOf(e)
	switch e.Type {
	case apiComponent:
		if p := b.ancestor(e, apiProduct); p != nil {
			md["product"], md["product_id"] = p.name(), p.ID
		}
		if parent != nil && parent.Type == apiComponent {
			md["parent_component_id"] = parent.ID
		}
	case apiFeature, apiSubfeature:
		md["feature_type"] = e.Type
		if p := b.ancestor(e, apiProduct); p != nil {
			md["product"], md["product_id"] = p.name(), p.ID
		}
		if p := b.ancestor(e, apiComponent); p != nil {
			md["component"], md["component_id"] = p.name(), p.ID
		}
		if parent != nil && parent.Type != apiProduct && parent.Type != apiComponent {
			md["parent_feature_id"] = parent.ID
		}
		if keys := b.jiraKeys(e); len(keys) > 0 && b.config.JiraSite != "" {
			md["jira_issues"] = keys
		}
	case apiObjective:
		if parent != nil && parent.Type == apiObjective {
			md["parent_objective_id"] = parent.ID
		}
	case apiKeyResult:
		if parent != nil && parent.Type == apiObjective {
			md["objective"], md["objective_id"] = parent.name(), parent.ID
		}
	case apiRelease:
		if parent != nil && parent.Type == apiReleaseGroup {
			md["release_group"], md["release_group_id"] = parent.name(), parent.ID
		}
	}
	return md
}

// customFields names the custom fields the workspace defines for the product hierarchy, as Name (entity types), sorted and capped. A custom field is one whose ID is a UUID; its values are never read.
func (b *builder) customFields() []string {
	types := map[string][]string{}
	for _, t := range customFieldTypes {
		cfg, ok := b.configs[t]
		if !ok {
			continue
		}
		for id, f := range cfg.Fields {
			name := capText(oneLine(f.Name), 255)
			if !uuidPattern.MatchString(id) || name == "" {
				continue
			}
			if !slices.Contains(types[name], t) {
				types[name] = append(types[name], t)
			}
		}
	}
	out := make([]string, 0, len(types))
	for name, ts := range types {
		out = append(out, name+" ("+strings.Join(ts, ", ")+")")
	}
	slices.Sort(out)
	if len(out) > maxCustomFields {
		out = out[:maxCustomFields]
	}
	return out
}

func teamNames(teams []named) []string {
	var out []string
	for _, t := range teams {
		if n := capText(oneLine(t.Name), 255); n != "" && !slices.Contains(out, n) {
			out = append(out, n)
		}
	}
	slices.Sort(out)
	if len(out) > maxTeams {
		out = out[:maxTeams]
	}
	return out
}

func (b *builder) add(assetType, name, mrn, description, link string, metadata map[string]any) bool {
	if b.seen[mrn] {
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
	if description != "" {
		asset.Description = &description
	}
	if link != "" {
		asset.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "Productboard", Icon: "productboard", URL: link}}
	}
	b.result.Assets = append(b.result.Assets, asset)
	return true
}

// edge adds a lineage edge once, and only when both ends are known.
func (b *builder) edge(source, target, edgeType string) {
	if source == "" || target == "" || source == target {
		return
	}
	key := source + "\x00" + target + "\x00" + edgeType
	if b.edges[key] {
		return
	}
	b.edges[key] = true
	b.result.Lineage = append(b.result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: edgeType})
}
