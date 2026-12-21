// Package amplitude catalogues an Amplitude project: its planned event types with their properties as each event's schema, the user property schema, saved charts and behavioral cohorts. The project contains everything it catalogues, and each chart and cohort depends on the event types it uses. Users, user activity and raw events are never read and nothing is exported.
package amplitude

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	provider = "Amplitude"

	projectType        = "Project"
	eventTypeType      = "Event Type"
	userPropertiesType = "User Properties"
	chartType          = "Chart"
	cohortType         = "Cohort"

	containsEdge  = "CONTAINS"
	dependsOnEdge = "DEPENDS_ON"

	// maxEnumValues caps the allowed values kept on one property.
	maxEnumValues = 20
	// cohortSizeMetric is the statistic a cohort's size is reported as, since it changes between runs.
	cohortSizeMetric = "size"
)

var projectIDPattern = regexp.MustCompile(`^[0-9]{1,20}$`)

// Config for the Amplitude plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	Region    string `json:"region,omitempty" label:"Data region" description:"us for Amplitude's default data centre, or eu for a project stored in Amplitude's EU data centre." default:"us" validate:"omitempty,oneof=us eu"`
	ProjectID string `json:"project_id" label:"Project ID" description:"The numeric ID of the Amplitude project, shown in the project's settings. It names the project's assets." validate:"required"`
	APIKey    string `json:"api_key" label:"API key" description:"The project's API key, from the project's settings in Amplitude." validate:"required"`
	SecretKey string `json:"secret_key" label:"Secret key" description:"The project's secret key, from the project's settings in Amplitude." sensitive:"true" validate:"required"`

	AccessToken string `json:"access_token,omitempty" group:"Charts" label:"Personal access token" description:"An Amplitude personal access token with the analytics:read scope, used only to catalog saved charts. Leave empty to skip charts." sensitive:"true"`

	ProjectName string `json:"project_name,omitempty" group:"Discovery" label:"Project name" description:"Name to give the project in Marmot. Defaults to Amplitude project followed by its ID."`

	IncludeEventProperties bool `json:"include_event_properties" group:"Discovery" label:"Properties of each event" description:"Give each event type its planned properties as its schema. This costs one request per event type." default:"true"`
	IncludeUserProperties  bool `json:"include_user_properties" group:"Discovery" label:"User properties" description:"Catalog the project's planned user properties as one schema. Their values are never read." default:"true"`
	IncludeCharts          bool `json:"include_charts" group:"Discovery" label:"Charts" description:"Catalog saved charts, with lineage from the event types they query. Needs a personal access token, and costs one request per chart." default:"true"`
	IncludeCohorts         bool `json:"include_cohorts" group:"Discovery" label:"Cohorts" description:"Catalog cohorts with a summary of their conditions. Their members are never read. Needs a plan that includes the Behavioral Cohorts API." default:"true"`
}

// Example configuration for the plugin
var _ = `
region: "us"
project_id: "123456"
api_key: "${AMPLITUDE_API_KEY}"
secret_key: "${AMPLITUDE_SECRET_KEY}"
access_token: "${AMPLITUDE_ACCESS_TOKEN}"
tags:
  - "amplitude"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "amplitude",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Amplitude",
		Description:   "Discover the event taxonomy, user properties, charts and cohorts of an Amplitude project, with lineage from events to the charts and cohorts that use them",
		Icon:          "amplitude",
		Category:      "saas",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(ProjectFields{}, projectType, "Amplitude project metadata fields"),
			pluginsdk.AssetSchemaOf(EventTypeFields{}, eventTypeType, "Amplitude event type metadata fields"),
			pluginsdk.AssetSchemaOf(UserPropertiesFields{}, userPropertiesType, "Amplitude user property schema metadata fields"),
			pluginsdk.AssetSchemaOf(ChartFields{}, chartType, "Amplitude chart metadata fields"),
			pluginsdk.AssetSchemaOf(CohortFields{}, cohortType, "Amplitude cohort metadata fields"),
		},
	}
}

// Source implements the Amplitude plugin.
type Source struct {
	// analyticsURL and developerURL replace Amplitude's addresses. Only tests set them, to point at a fake.
	analyticsURL, developerURL string
	// noSleep skips retry waits in tests.
	noSleep bool
}

var _ pluginsdk.Source = (*Source)(nil)

func fieldError(field, message string) error {
	return pluginsdk.ValidationErrors{Errors: []pluginsdk.ValidationError{{Field: field, Message: message}}}
}

// loadConfig decodes a raw config, applies the defaults its tags document and checks it.
func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	pluginsdk.ApplyDefaults(config, rawConfig)
	// These default to true, which a bool's zero value cannot say, so an absent key is what turns them on.
	for key, field := range map[string]*bool{
		"include_event_properties": &config.IncludeEventProperties,
		"include_user_properties":  &config.IncludeUserProperties,
		"include_charts":           &config.IncludeCharts,
		"include_cohorts":          &config.IncludeCohorts,
	} {
		if _, ok := rawConfig[key]; !ok {
			*field = true
		}
	}
	config.Region = strings.ToLower(strings.TrimSpace(config.Region))
	if config.Region == "" {
		config.Region = "us"
	}
	config.ProjectID = strings.TrimSpace(config.ProjectID)
	config.APIKey = strings.TrimSpace(config.APIKey)
	config.SecretKey = strings.TrimSpace(config.SecretKey)
	config.AccessToken = strings.TrimSpace(config.AccessToken)
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if !projectIDPattern.MatchString(config.ProjectID) {
		return nil, fieldError("project_id", "must be the project's numeric ID")
	}
	return config, nil
}

// Validate validates the plugin configuration without calling Amplitude.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

func (s *Source) client(ctx context.Context, config *Config) (*client, error) {
	hosts := regionHosts[config.Region]
	analytics, developer := hosts.analytics, hosts.developer
	if s.analyticsURL != "" {
		analytics = s.analyticsURL
	}
	if s.developerURL != "" {
		developer = s.developerURL
	}
	a, err := url.Parse(analytics)
	if err != nil {
		return nil, fmt.Errorf("parsing Amplitude address: %w", err)
	}
	d, err := url.Parse(developer)
	if err != nil {
		return nil, fmt.Errorf("parsing Amplitude Developer API address: %w", err)
	}
	c := newClient(pluginsdk.HTTPClient(ctx), a, d, config.APIKey, config.SecretKey, config.AccessToken)
	if s.noSleep {
		c.sleep = func(context.Context, time.Duration) error { return nil }
	}
	return c, nil
}

type discovery struct {
	config     *Config
	c          *client
	result     *pluginsdk.DiscoveryResult
	edges      map[string]bool
	projectMRN string
	// eventMRNs maps each event type, exactly as Amplitude names it, to its asset.
	eventMRNs map[string]string
}

// Discover catalogues the configured project. Any failed read fails the run, so a denied read never empties what the catalog holds.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c, err := s.client(ctx, config)
	if err != nil {
		return nil, err
	}
	d := &discovery{
		config:    config,
		c:         c,
		result:    &pluginsdk.DiscoveryResult{Assets: []pluginsdk.Asset{}, Lineage: []pluginsdk.LineageEdge{}, Statistics: []pluginsdk.Statistic{}},
		edges:     map[string]bool{},
		eventMRNs: map[string]string{},
	}
	if err := d.run(ctx); err != nil {
		return nil, err
	}
	log.Info().Str("project", config.ProjectID).Int("assets", len(d.result.Assets)).Int("lineage", len(d.result.Lineage)).Msg("Amplitude discovery completed")
	return d.result, nil
}

func (d *discovery) run(ctx context.Context) error {
	pid := d.config.ProjectID
	d.projectMRN = d.config.AssetMRN(projectType, provider, pid)
	name := strings.TrimSpace(d.config.ProjectName)
	if name == "" {
		name = "Amplitude project " + pid
	}
	d.addAsset(d.projectMRN, projectType, name, "", nil, map[string]any{"project_id": pid, "region": d.config.Region}, nil)

	if err := d.discoverEvents(ctx); err != nil {
		return err
	}
	if d.config.IncludeUserProperties {
		props, err := d.c.listUserProperties(ctx)
		if err != nil {
			return fmt.Errorf("listing user properties: %w", err)
		}
		m := d.config.AssetMRN(userPropertiesType, provider, pid)
		d.addAsset(m, userPropertiesType, "User properties", "", nil, map[string]any{"project_id": pid}, propertyColumns(props))
		d.link(d.projectMRN, m, containsEdge)
	}
	if d.config.IncludeCharts {
		if d.config.AccessToken == "" {
			log.Info().Msg("No personal access token is set, so charts are not catalogued")
		} else if err := d.discoverCharts(ctx); err != nil {
			return err
		}
	}
	if d.config.IncludeCohorts {
		if err := d.discoverCohorts(ctx); err != nil {
			return err
		}
	}
	return nil
}

func (d *discovery) discoverEvents(ctx context.Context) error {
	events, err := d.c.listEventTypes(ctx)
	if err != nil {
		return fmt.Errorf("listing event types: %w", err)
	}
	sort.Slice(events, func(i, j int) bool { return events[i].EventType < events[j].EventType })
	events = slices.CompactFunc(events, func(a, b eventType) bool { return a.EventType == b.EventType })
	names := make([]string, 0, len(events))
	for _, ev := range events {
		if strings.TrimSpace(ev.EventType) != "" {
			names = append(names, ev.EventType)
		}
	}
	mrns := eventMRNs(d.config.BaseConfig, d.config.ProjectID, names)
	for _, ev := range events {
		m, ok := mrns[ev.EventType]
		if !ok {
			continue
		}
		var columns []propertyColumn
		if d.config.IncludeEventProperties {
			props, err := d.c.listEventProperties(ctx, ev.EventType)
			if err != nil {
				return fmt.Errorf("listing the properties of event type %q: %w", ev.EventType, err)
			}
			columns = propertyColumns(props)
		}
		d.eventMRNs[ev.EventType] = m
		meta := map[string]any{"project_id": d.config.ProjectID, "event_type": ev.EventType, "active": ev.IsActive, "hidden": ev.IsHiddenFromDropdowns}
		setString(meta, "display_name", deref(ev.DisplayName))
		if ev.Category != nil {
			setString(meta, "category", ev.Category.Name)
		}
		setOwners(meta, []string{deref(ev.Owner)})
		d.addAsset(m, eventTypeType, ev.EventType, deref(ev.Description), ev.Tags, meta, columns)
		d.link(d.projectMRN, m, containsEdge)
	}
	return nil
}

// eventMRNs names each event type's asset by its name. Event types are case-sensitive and an MRN folds case and spaces, so names that would share an MRN each get a short hash of the exact name.
func eventMRNs(base pluginsdk.BaseConfig, projectID string, names []string) map[string]string {
	byMRN := map[string][]string{}
	for _, n := range names {
		m := base.AssetMRN(eventTypeType, provider, projectID, n)
		byMRN[m] = append(byMRN[m], n)
	}
	out := map[string]string{}
	for m, group := range byMRN {
		if len(group) == 1 {
			out[group[0]] = m
			continue
		}
		for _, n := range group {
			sum := sha256.Sum256([]byte(n))
			out[n] = base.AssetMRN(eventTypeType, provider, projectID, n+"~"+hex.EncodeToString(sum[:4]))
		}
	}
	return out
}

func (d *discovery) discoverCharts(ctx context.Context) error {
	pid := d.config.ProjectID
	charts, err := d.c.listCharts(ctx, pid)
	if err != nil {
		return fmt.Errorf("listing charts: %w", err)
	}
	sort.Slice(charts, func(i, j int) bool { return charts[i].ID < charts[j].ID })
	charts = slices.CompactFunc(charts, func(a, b chart) bool { return a.ID == b.ID })
	for _, listed := range charts {
		if listed.ID == "" || listed.Archived {
			continue
		}
		ch, err := d.c.getChart(ctx, pid, listed.ID)
		if err != nil {
			return fmt.Errorf("reading chart %s: %w", listed.ID, err)
		}
		if ch.ID == "" {
			ch.ID = listed.ID
		}
		events := definitionEvents(ch.Definition)
		m := d.config.AssetMRN(chartType, provider, pid, ch.ID)
		meta := map[string]any{"chart_id": ch.ID, "project_id": pid}
		setString(meta, "chart_type", ch.ChartType)
		setString(meta, "url", ch.URL)
		setString(meta, "created_at", deref(ch.CreatedAt))
		if len(events) > 0 {
			meta["events"] = events
		}
		setOwners(meta, []string{deref(ch.CreatedBy)})
		d.addAsset(m, chartType, orDefault(strings.TrimSpace(ch.Name), "Untitled chart"), deref(ch.Description), nil, meta, nil)
		d.link(d.projectMRN, m, containsEdge)
		for _, e := range events {
			if em, ok := d.eventMRNs[e]; ok {
				d.link(em, m, dependsOnEdge)
			}
		}
	}
	return nil
}

func (d *discovery) discoverCohorts(ctx context.Context) error {
	pid := d.config.ProjectID
	cohorts, err := d.c.listCohorts(ctx)
	if err != nil {
		return fmt.Errorf("listing cohorts: %w", err)
	}
	sort.Slice(cohorts, func(i, j int) bool { return cohorts[i].ID < cohorts[j].ID })
	cohorts = slices.CompactFunc(cohorts, func(a, b cohort) bool { return a.ID == b.ID })
	for _, co := range cohorts {
		if co.ID == "" || co.Archived || co.Hidden {
			continue
		}
		def := parseCohortDefinition(co.Definition)
		events := def.events()
		m := d.config.AssetMRN(cohortType, provider, pid, co.ID)
		meta := map[string]any{"cohort_id": co.ID, "project_id": pid, "published": co.Published}
		setString(meta, "cohort_type", def.CohortType)
		setString(meta, "definition_summary", def.summary())
		if len(events) > 0 {
			meta["events"] = events
		}
		setOwners(meta, co.Owners)
		if co.CreatedAt != nil && *co.CreatedAt > 0 {
			meta["created_at"] = time.Unix(*co.CreatedAt, 0).UTC().Format(time.RFC3339)
		}
		d.addAsset(m, cohortType, orDefault(strings.TrimSpace(co.Name), "Untitled cohort"), deref(co.Description), nil, meta, nil)
		d.link(d.projectMRN, m, containsEdge)
		for _, e := range events {
			if em, ok := d.eventMRNs[e]; ok {
				d.link(em, m, dependsOnEdge)
			}
		}
		if co.Size != nil {
			d.result.Statistics = append(d.result.Statistics, pluginsdk.Statistic{AssetMRN: m, MetricName: cohortSizeMetric, Value: *co.Size})
		}
	}
	return nil
}

// definitionEvents collects every event_type a chart's definition names, wherever it sits, since Amplitude does not fix the definition's shape. Amplitude's own placeholders such as _active (any active event) start with an underscore and are left out.
func definitionEvents(raw json.RawMessage) []string {
	if len(raw) == 0 {
		return nil
	}
	var v any
	if json.Unmarshal(raw, &v) != nil {
		return nil
	}
	seen := map[string]bool{}
	var walk func(any)
	walk = func(n any) {
		switch x := n.(type) {
		case map[string]any:
			if s, ok := x["event_type"].(string); ok {
				if s = strings.TrimSpace(s); s != "" && !strings.HasPrefix(s, "_") {
					seen[s] = true
				}
			}
			for _, child := range x {
				walk(child)
			}
		case []any:
			for _, child := range x {
				walk(child)
			}
		}
	}
	walk(v)
	out := make([]string, 0, len(seen))
	for s := range seen {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// cohortDefinition is the part of a cohort definition the summary reads. Clause values, such as the property values a filter matches, are never decoded.
type cohortDefinition struct {
	CohortType string `json:"cohortType"`
	AndClauses []struct {
		Negated   bool           `json:"negated"`
		OrClauses []cohortClause `json:"orClauses"`
	} `json:"andClauses"`
}

type cohortClause struct {
	Type          string   `json:"type"`
	TimeType      string   `json:"time_type"`
	TimeValue     *float64 `json:"time_value"`
	Interval      *float64 `json:"interval"`
	TypeValue     string   `json:"type_value"`
	Operator      string   `json:"operator"`
	OperatorValue *float64 `json:"operator_value"`
}

func parseCohortDefinition(raw json.RawMessage) cohortDefinition {
	var def cohortDefinition
	if len(raw) > 0 {
		_ = json.Unmarshal(raw, &def)
	}
	return def
}

// events lists the event types the cohort's event conditions name, leaving out Amplitude's placeholders.
func (d cohortDefinition) events() []string {
	seen := map[string]bool{}
	for _, and := range d.AndClauses {
		for _, or := range and.OrClauses {
			if or.Type == "event" && or.TypeValue != "" && !strings.HasPrefix(or.TypeValue, "_") {
				seen[or.TypeValue] = true
			}
		}
	}
	out := make([]string, 0, len(seen))
	for s := range seen {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// placeholderEvents names Amplitude's built-in event placeholders in a summary.
var placeholderEvents = map[string]string{"_active": "any active event", "_all": "any event", "_new": "a new user event"}

// summary says what the cohort's conditions are: the events and counts event conditions use and the kind of every other condition. Values a condition matches can name people, so they are never part of it.
func (d cohortDefinition) summary() string {
	ands := make([]string, 0, len(d.AndClauses))
	for _, and := range d.AndClauses {
		ors := make([]string, 0, len(and.OrClauses))
		for _, or := range and.OrClauses {
			ors = append(ors, or.describe())
		}
		if len(ors) == 0 {
			continue
		}
		s := strings.Join(ors, " or ")
		if len(ors) > 1 || and.Negated {
			s = "(" + s + ")"
		}
		if and.Negated {
			s = "not " + s
		}
		ands = append(ands, s)
	}
	return strings.Join(ands, " and ")
}

func (c cohortClause) describe() string {
	if c.Type != "event" {
		kind := strings.TrimSpace(strings.ReplaceAll(c.Type, "_", " "))
		if kind == "" {
			kind = "unknown"
		}
		return kind + " condition"
	}
	event, ok := placeholderEvents[c.TypeValue]
	if !ok {
		event = strconv.Quote(c.TypeValue)
	}
	s := "performed " + event
	if c.Operator != "" && c.OperatorValue != nil {
		s += " " + c.Operator + " " + strconv.FormatFloat(*c.OperatorValue, 'f', -1, 64) + " times"
	}
	if c.TimeType == "rolling" && c.TimeValue != nil && (c.Interval == nil || *c.Interval == 1) {
		s += " in the last " + strconv.FormatFloat(*c.TimeValue, 'f', -1, 64) + " days"
	}
	return s
}

// propertyColumn is a planned property as a schema column. Property values are never read.
type propertyColumn struct {
	Name            string   `json:"column_name"`
	DataType        string   `json:"data_type"`
	Nullable        bool     `json:"is_nullable"`
	Description     string   `json:"description,omitempty"`
	IsArray         bool     `json:"is_array,omitempty"`
	EnumValues      []string `json:"enum_values,omitempty"`
	Pattern         string   `json:"pattern,omitempty"`
	Classifications []string `json:"classifications,omitempty"`
	PII             bool     `json:"pii,omitempty"`
	Hidden          bool     `json:"hidden,omitempty"`
}

func propertyColumns(props []property) []propertyColumn {
	sort.SliceStable(props, func(i, j int) bool { return props[i].name() < props[j].name() })
	out := make([]propertyColumn, 0, len(props))
	for _, p := range props {
		name := p.name()
		if name == "" || p.Deleted || (len(out) > 0 && out[len(out)-1].Name == name) {
			continue
		}
		dataType := deref(p.Type)
		if dataType == "" {
			dataType = "any"
		}
		enum := []string(p.EnumValues)
		if len(enum) > maxEnumValues {
			enum = enum[:maxEnumValues]
		}
		classes := slices.Clone(p.Classifications)
		slices.Sort(classes)
		classes = slices.Compact(classes)
		out = append(out, propertyColumn{
			Name:            name,
			DataType:        dataType,
			Nullable:        !p.IsRequired,
			Description:     deref(p.Description),
			IsArray:         p.IsArrayType,
			EnumValues:      enum,
			Pattern:         deref(p.Regex),
			Classifications: classes,
			PII:             slices.Contains(classes, "PII") || looksPersonal(name),
			Hidden:          p.IsHidden,
		})
	}
	return out
}

// personalWords are the name parts that mark a property as likely to hold personal data.
var personalWords = map[string]bool{"email": true, "mail": true, "emailaddress": true, "phone": true, "phonenumber": true, "mobile": true, "ip": true, "ipaddress": true, "ipv4": true, "ipv6": true}

// looksPersonal reports whether a property's name suggests it holds an email address, a phone number or an IP address. Amplitude's gp: prefix for custom properties is ignored, and names split at punctuation and case changes, so userEmail, user_email and $ip all match.
func looksPersonal(name string) bool {
	name = strings.TrimPrefix(name, "gp:")
	var words []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			words = append(words, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}
	runes := []rune(name)
	for i, r := range runes {
		switch {
		case !unicode.IsLetter(r) && !unicode.IsDigit(r):
			flush()
		case unicode.IsUpper(r) && i > 0 && unicode.IsLower(runes[i-1]):
			flush()
			cur = append(cur, r)
		default:
			cur = append(cur, r)
		}
	}
	flush()
	for i, w := range words {
		if personalWords[w] {
			return true
		}
		// e-mail splits into e and mail; ip address and ip_address end up as ip.
		if w == "e" && i+1 < len(words) && words[i+1] == "mail" {
			return true
		}
	}
	return false
}

func (d *discovery) addAsset(mrnValue, assetType, name, description string, sourceTags []string, metadata map[string]any, columns []propertyColumn) {
	asset := pluginsdk.Asset{
		MRN:       &mrnValue,
		Name:      &name,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Tags:      mergeTags(d.config.Tags, sourceTags),
	}
	if description = strings.TrimSpace(description); description != "" {
		asset.Description = &description
	}
	if len(columns) > 0 {
		if err := pluginsdk.SetColumns(&asset, columns); err != nil {
			// Only strings, bools and string lists go in.
			panic(fmt.Sprintf("encoding columns: %v", err))
		}
	}
	d.result.Assets = append(d.result.Assets, asset)
}

// mergeTags is the pipeline's tags followed by Amplitude's own, sorted, each once.
func mergeTags(configTags, sourceTags []string) []string {
	out := slices.Clone(configTags)
	extra := slices.Clone(sourceTags)
	slices.Sort(extra)
	for _, t := range extra {
		if t = strings.TrimSpace(t); t != "" && !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	return out
}

// link records an edge once.
func (d *discovery) link(source, target, edgeType string) {
	if source == "" || target == "" || source == target {
		return
	}
	key := source + "|" + target + "|" + edgeType
	if d.edges[key] {
		return
	}
	d.edges[key] = true
	d.result.Lineage = append(d.result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: edgeType})
}

// ownerName is an owner as Amplitude gives it, or "" when that is an email address, which the catalog never keeps.
func ownerName(s string) string {
	s = strings.TrimSpace(s)
	if strings.Contains(s, "@") {
		return ""
	}
	return s
}

func setOwners(m map[string]any, owners []string) {
	var kept []string
	for _, o := range owners {
		if o = ownerName(o); o != "" && !slices.Contains(kept, o) {
			kept = append(kept, o)
		}
	}
	if len(kept) > 0 {
		m["owner"] = kept[0]
		m["owners"] = kept
	}
}

func setString(m map[string]any, key, value string) {
	if value = strings.TrimSpace(value); value != "" {
		m[key] = value
	}
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return strings.TrimSpace(*s)
}

func orDefault(s, fallback string) string {
	if s == "" {
		return fallback
	}
	return s
}
