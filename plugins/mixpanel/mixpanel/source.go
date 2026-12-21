// Package mixpanel catalogues one Mixpanel project: the event types its Lexicon describes, each with its properties as a schema, the project's profile properties as one schema, its saved funnel reports and its cohorts. The project contains each of them. Profiles, raw events, exports, report results and cohort members are never read.
package mixpanel

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	provider = "Mixpanel"

	projectType      = "Project"
	eventType        = "Event Type"
	profilePropsType = "Profile Properties"
	reportType       = "Report"
	cohortType       = "Cohort"

	containsEdge = "CONTAINS"

	// maxAllowedValues caps the allowed values kept for one property, and maxValueLength each of them.
	maxAllowedValues = 20
	maxValueLength   = 100
)

var idPattern = regexp.MustCompile(`^[1-9][0-9]{0,18}$`)

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "mixpanel",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Mixpanel",
		Description:   "Discover the event types and profile properties in a Mixpanel project's Lexicon as schemas, with its saved funnels and cohorts",
		Icon:          "mixpanel",
		Category:      "saas",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(ProjectFields{}, projectType, "Mixpanel project metadata fields"),
			pluginsdk.AssetSchemaOf(EventTypeFields{}, eventType, "Mixpanel Lexicon event metadata fields"),
			pluginsdk.AssetSchemaOf(ProfilePropertiesFields{}, profilePropsType, "Mixpanel profile property schema metadata fields"),
			pluginsdk.AssetSchemaOf(ReportFields{}, reportType, "Mixpanel saved report metadata fields"),
			pluginsdk.AssetSchemaOf(CohortFields{}, cohortType, "Mixpanel cohort metadata fields"),
		},
	}
}

// Config for the Mixpanel plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	ProjectID string `json:"project_id" label:"Project ID" description:"ID of the Mixpanel project to catalog, as its project settings show it." validate:"required"`
	Region    string `json:"region,omitempty" label:"Data residency" description:"Where the project's data is stored: us, eu or in." default:"us"`
	Username  string `json:"username" label:"Service account username" description:"Username of a Mixpanel service account that has a role on the project." validate:"required,max=320"`
	Secret    string `json:"secret" label:"Service account secret" description:"Secret of the service account." sensitive:"true" validate:"required"`

	ProjectName string `json:"project_name,omitempty" group:"Discovery" label:"Project name" description:"Name for the project's asset. Mixpanel's API does not give it, so the project ID is used when this is empty." validate:"omitempty,max=200"`

	IncludeEvents            bool `json:"include_events" group:"Discovery" label:"Event types" description:"Catalog the events Lexicon describes, each with its properties as its schema." default:"true"`
	IncludeProfileProperties bool `json:"include_profile_properties" group:"Discovery" label:"Profile properties" description:"Catalog the profile properties Lexicon describes as one schema. Profiles themselves are never read." default:"true"`
	IncludeReports           bool `json:"include_reports" group:"Discovery" label:"Saved funnels" description:"Catalog saved funnel reports by name. Their results are never read." default:"true"`
	IncludeCohorts           bool `json:"include_cohorts" group:"Discovery" label:"Cohorts" description:"Catalog cohorts by name and description. Their members and sizes are never read." default:"true"`

	WorkspaceID string `json:"workspace_id,omitempty" group:"Advanced" label:"Workspace ID" description:"Workspace to read saved funnels and cohorts from, for a project that uses data views."`
}

// Example configuration for the plugin
var _ = `
project_id: "1234567"
region: "us"
username: "marmot.1a2b3c.mp-service-account"
secret: "${MIXPANEL_SERVICE_ACCOUNT_SECRET}"
project_name: "Web app"
tags:
  - "mixpanel"
`

// Source implements the Mixpanel plugin.
type Source struct {
	// baseURL replaces the regional Mixpanel address. Only tests set it, to point at a fake.
	baseURL string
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
	// These default to true, which a bool's zero value cannot say, so an absent key is what turns them on.
	for key, field := range map[string]*bool{
		"include_events":             &config.IncludeEvents,
		"include_profile_properties": &config.IncludeProfileProperties,
		"include_reports":            &config.IncludeReports,
		"include_cohorts":            &config.IncludeCohorts,
	} {
		if _, ok := rawConfig[key]; !ok {
			*field = true
		}
	}
	config.ProjectID = strings.TrimSpace(config.ProjectID)
	config.WorkspaceID = strings.TrimSpace(config.WorkspaceID)
	config.Username = strings.TrimSpace(config.Username)
	config.ProjectName = strings.TrimSpace(config.ProjectName)
	config.Region = strings.ToLower(strings.TrimSpace(config.Region))
	if config.Region == "" {
		config.Region = "us"
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if !idPattern.MatchString(config.ProjectID) {
		return nil, fieldError("project_id", "must be a Mixpanel project ID, a positive number")
	}
	if config.WorkspaceID != "" && !idPattern.MatchString(config.WorkspaceID) {
		return nil, fieldError("workspace_id", "must be a Mixpanel workspace ID, a positive number")
	}
	if _, ok := regionHosts[config.Region]; !ok {
		return nil, fieldError("region", "must be us, eu or in")
	}
	if strings.ContainsAny(config.Username, ":\n\r") {
		return nil, fieldError("username", "must not hold a colon or a line break")
	}
	return config, nil
}

// Validate checks a raw config without calling Mixpanel.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

func (s *Source) client(ctx context.Context, config *Config) (*client, error) {
	base := s.baseURL
	if base == "" {
		base = regionHosts[config.Region]
	}
	c, err := newClient(ctx, base, config.Username, config.Secret)
	if err != nil {
		return nil, err
	}
	if s.noSleep {
		c.sleep = func(ctx context.Context, _ time.Duration) error { return ctx.Err() }
	}
	return c, nil
}

type discovery struct {
	config     *Config
	projectID  int64
	projectMRN string
	result     *pluginsdk.DiscoveryResult
}

// Discover catalogues the configured project. Any request Mixpanel refuses fails the run, so a partial read never withdraws what the catalog holds.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c, err := s.client(ctx, config)
	if err != nil {
		return nil, err
	}
	pid, _ := strconv.ParseInt(config.ProjectID, 10, 64)
	d := &discovery{
		config:     config,
		projectID:  pid,
		projectMRN: config.AssetMRN(projectType, provider, config.ProjectID),
		result:     &pluginsdk.DiscoveryResult{Assets: []pluginsdk.Asset{}, Lineage: []pluginsdk.LineageEdge{}},
	}

	meta := map[string]any{"project_id": pid, "region": config.Region}
	if config.WorkspaceID != "" {
		wid, _ := strconv.ParseInt(config.WorkspaceID, 10, 64)
		meta["workspace_id"] = wid
	}
	name := config.ProjectName
	if name == "" {
		name = "Mixpanel project " + config.ProjectID
	}
	d.addAsset(d.projectMRN, projectType, name, "", nil, meta, nil)

	if config.IncludeEvents || config.IncludeProfileProperties {
		schemas, err := c.listSchemas(ctx, config.ProjectID)
		if err != nil {
			return nil, fmt.Errorf("listing the Lexicon schemas of Mixpanel project %s: %w", config.ProjectID, err)
		}
		if err := d.addSchemas(schemas); err != nil {
			return nil, err
		}
	}
	if config.IncludeReports {
		funnels, err := c.listFunnels(ctx, config.ProjectID, config.WorkspaceID)
		if err != nil {
			return nil, fmt.Errorf("listing the saved funnels of Mixpanel project %s: %w", config.ProjectID, err)
		}
		d.addReports(funnels)
	}
	if config.IncludeCohorts {
		cohorts, err := c.listCohorts(ctx, config.ProjectID, config.WorkspaceID)
		if err != nil {
			return nil, fmt.Errorf("listing the cohorts of Mixpanel project %s: %w", config.ProjectID, err)
		}
		d.addCohorts(cohorts)
	}
	log.Info().Str("project", config.ProjectID).Int("assets", len(d.result.Assets)).Int("lineage", len(d.result.Lineage)).Msg("Mixpanel discovery completed")
	return d.result, nil
}

func (d *discovery) addSchemas(schemas []schemaEntry) error {
	var events, profiles []schemaEntry
	for _, s := range schemas {
		switch s.EntityType {
		case "event":
			if strings.TrimSpace(s.Name) != "" {
				events = append(events, s)
			}
		case "profile":
			profiles = append(profiles, s)
		}
	}
	if d.config.IncludeEvents {
		sort.Slice(events, func(i, j int) bool { return events[i].Name < events[j].Name })
		seen := map[string]string{}
		for _, ev := range events {
			// An MRN lowercases its name and turns spaces into dashes, so two event names that differ only there would share one asset.
			m := d.config.AssetMRN(eventType, provider, d.config.ProjectID, ev.Name)
			if other, dup := seen[m]; dup {
				log.Warn().Str("event", ev.Name).Str("kept", other).Msg("Skipping a Mixpanel event whose name differs from another only in case or spacing")
				continue
			}
			seen[m] = ev.Name
			var em entityMeta
			if err := mixpanelMeta(ev.Schema.RawMetadata, &em); err != nil {
				return fmt.Errorf("reading the Lexicon metadata of event %q: %w", ev.Name, err)
			}
			cols, err := propertyColumns([]schemaJSON{ev.Schema})
			if err != nil {
				return fmt.Errorf("reading the properties of event %q: %w", ev.Name, err)
			}
			meta := map[string]any{"project_id": d.projectID, "event_name": ev.Name, "hidden": em.Hidden, "dropped": em.Dropped}
			if dn := strings.TrimSpace(em.DisplayName); dn != "" {
				meta["display_name"] = dn
			}
			if owners := cleanList(em.TeamContacts); len(owners) > 0 {
				meta["owners"] = owners
			}
			d.addAsset(m, eventType, ev.Name, ev.Schema.Description, em.Tags, meta, cols)
			d.link(d.projectMRN, m)
		}
	}
	if d.config.IncludeProfileProperties {
		sort.Slice(profiles, func(i, j int) bool { return profiles[i].Name < profiles[j].Name })
		parts := make([]schemaJSON, 0, len(profiles))
		var description string
		for _, p := range profiles {
			parts = append(parts, p.Schema)
			if description == "" {
				description = p.Schema.Description
			}
		}
		cols, err := propertyColumns(parts)
		if err != nil {
			return fmt.Errorf("reading the profile properties: %w", err)
		}
		m := d.config.AssetMRN(profilePropsType, provider, d.config.ProjectID)
		d.addAsset(m, profilePropsType, "Profile properties", description, nil, map[string]any{"project_id": d.projectID}, cols)
		d.link(d.projectMRN, m)
	}
	return nil
}

func (d *discovery) addReports(funnels []funnel) {
	sort.Slice(funnels, func(i, j int) bool { return funnels[i].ID < funnels[j].ID })
	for _, f := range funnels {
		if f.ID <= 0 {
			continue
		}
		id := strconv.FormatInt(f.ID, 10)
		m := d.config.AssetMRN(reportType, provider, d.config.ProjectID, id)
		name := strings.TrimSpace(f.Name)
		if name == "" {
			name = "Funnel " + id
		}
		d.addAsset(m, reportType, name, "", nil, map[string]any{"report_id": f.ID, "project_id": d.projectID, "report_type": "funnel"}, nil)
		d.link(d.projectMRN, m)
	}
}

func (d *discovery) addCohorts(cohorts []cohort) {
	sort.Slice(cohorts, func(i, j int) bool { return cohorts[i].ID < cohorts[j].ID })
	for _, co := range cohorts {
		if co.ID <= 0 {
			continue
		}
		id := strconv.FormatInt(co.ID, 10)
		m := d.config.AssetMRN(cohortType, provider, d.config.ProjectID, id)
		name := strings.TrimSpace(co.Name)
		if name == "" {
			name = "Cohort " + id
		}
		meta := map[string]any{"cohort_id": co.ID, "project_id": d.projectID, "visible": co.IsVisible == 1}
		if c := strings.TrimSpace(co.Created); c != "" {
			meta["created_at"] = c
		}
		d.addAsset(m, cohortType, name, co.Description, nil, meta, nil)
		d.link(d.projectMRN, m)
	}
}

// propertyColumn is a Lexicon property as a schema column. Example values are never read; allowed values come from the schema's enum, which describes the tracking plan, not data that was sent.
type propertyColumn struct {
	Name          string   `json:"column_name"`
	DataType      string   `json:"data_type"`
	Nullable      bool     `json:"is_nullable"`
	Description   string   `json:"description,omitempty"`
	DisplayName   string   `json:"display_name,omitempty"`
	Hidden        bool     `json:"hidden,omitempty"`
	Dropped       bool     `json:"dropped,omitempty"`
	AllowedValues []string `json:"allowed_values,omitempty"`
}

// propertyColumns turns the properties of one or more schemas into columns sorted by name; a property in more than one schema keeps its first definition.
func propertyColumns(schemas []schemaJSON) ([]propertyColumn, error) {
	byName := map[string]propertyColumn{}
	for _, s := range schemas {
		required := map[string]bool{}
		for _, r := range s.Required {
			required[r] = true
		}
		names := make([]string, 0, len(s.Properties))
		for n := range s.Properties {
			names = append(names, n)
		}
		slices.Sort(names)
		for _, n := range names {
			if strings.TrimSpace(n) == "" {
				continue
			}
			if _, done := byName[n]; done {
				continue
			}
			p := s.Properties[n]
			var pm propertyMeta
			if err := mixpanelMeta(p.RawMetadata, &pm); err != nil {
				return nil, fmt.Errorf("reading the Lexicon metadata of property %q: %w", n, err)
			}
			dataType, nullType := propertyType(p.Type)
			byName[n] = propertyColumn{
				Name:          n,
				DataType:      dataType,
				Nullable:      nullType || !required[n],
				Description:   strings.TrimSpace(p.Description),
				DisplayName:   strings.TrimSpace(pm.DisplayName),
				Hidden:        pm.Hidden,
				Dropped:       pm.Dropped,
				AllowedValues: allowedValues(p.Enum),
			}
		}
	}
	out := make([]propertyColumn, 0, len(byName))
	for _, c := range byName {
		out = append(out, c)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

// propertyType reads a JSON Schema type, which is a name or a list of names, into one type and whether null is allowed.
func propertyType(raw json.RawMessage) (string, bool) {
	var one string
	if json.Unmarshal(raw, &one) == nil {
		if one == "" {
			return "unknown", false
		}
		return one, one == "null"
	}
	var many []string
	if json.Unmarshal(raw, &many) == nil {
		var kept []string
		null := false
		for _, t := range many {
			if t == "null" {
				null = true
				continue
			}
			if t != "" && !slices.Contains(kept, t) {
				kept = append(kept, t)
			}
		}
		if len(kept) == 0 {
			if null {
				return "null", true
			}
			return "unknown", false
		}
		return strings.Join(kept, "|"), null
	}
	return "unknown", false
}

// allowedValues writes a property's enum as strings, capped in number and length.
func allowedValues(enum []json.RawMessage) []string {
	var out []string
	for _, raw := range enum {
		if len(out) == maxAllowedValues {
			break
		}
		var s string
		if json.Unmarshal(raw, &s) != nil {
			s = string(raw)
		}
		if r := []rune(s); len(r) > maxValueLength {
			s = string(r[:maxValueLength]) + "…"
		}
		out = append(out, s)
	}
	return out
}

func cleanList(in []string) []string {
	var out []string
	for _, s := range in {
		if s = strings.TrimSpace(s); s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	slices.Sort(out)
	return out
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

// mergeTags is the pipeline's tags followed by Lexicon's own, sorted, each once.
func mergeTags(configTags, sourceTags []string) []string {
	out := slices.Clone(configTags)
	for _, t := range cleanList(sourceTags) {
		if !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	return out
}

func (d *discovery) link(source, target string) {
	d.result.Lineage = append(d.result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: containsEdge})
}
