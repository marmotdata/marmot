// Package pagerduty catalogues the services, business services, teams, escalation policies, schedules and integrations of a PagerDuty account, with service dependencies as lineage. Its tools read and change incidents and maintenance windows on the services a runner allows, and its trigger reports incidents that need someone.
package pagerduty

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	provider            = "PagerDuty"
	serviceType         = "Service"
	businessServiceType = "Business Service"
	teamType            = "Team"
	policyType          = "Escalation Policy"
	scheduleType        = "Schedule"
	integrationType     = "Integration"

	regionUS = "us"
	regionEU = "eu"
)

// idPattern is the shape of a PagerDuty object ID, such as PWIXJZS.
var idPattern = regexp.MustCompile(`^[A-Z0-9]{2,32}$`)

// Config for the PagerDuty plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	// Token is asked for only without a connection: connected, Marmot sets it to an OAuth access token from the PagerDuty connection before every run.
	Token string `json:"token,omitempty" label:"API key" description:"A PagerDuty REST API key. A read-only key is enough to catalog the account; tools that change incidents need a key with write access. Everyone who can view assets in Marmot can see what is read with it, except private teams and what belongs only to them." sensitive:"true" show_when:"connection:unset"`
	// Connection is what "Connect to PagerDuty" stores. It is not a credential: Marmot trades it for an access token and sets Token.
	Connection string `json:"connection,omitempty" label:"PagerDuty connection" description:"Set by Marmot when the pipeline is connected to PagerDuty." hidden:"true" sensitive:"true"`
	Region     string `json:"region,omitempty" label:"Region" description:"The PagerDuty service region your account is hosted in: us for api.pagerduty.com, eu for api.eu.pagerduty.com." validate:"omitempty,oneof=us eu" default:"us"`

	IncludeBusinessServices   bool `json:"include_business_services" group:"Discovery" label:"Business services" description:"Catalog business services." default:"true"`
	IncludeTeams              bool `json:"include_teams" group:"Discovery" label:"Teams" description:"Catalog teams, with what each one holds. Everyone who can view assets in Marmot sees what is catalogued, so private teams and what belongs only to them are always left out." default:"true"`
	IncludeEscalationPolicies bool `json:"include_escalation_policies" group:"Discovery" label:"Escalation policies" description:"Catalog escalation policies." default:"true"`
	IncludeSchedules          bool `json:"include_schedules" group:"Discovery" label:"Schedules" description:"Catalog on-call schedules, without who is on call now." default:"true"`
	IncludeIntegrations       bool `json:"include_integrations" group:"Discovery" label:"Integrations" description:"Catalog the integrations that send events to each service." default:"true"`
	IncludeDependencies       bool `json:"include_dependencies" group:"Discovery" label:"Service dependencies" description:"Read service dependencies as lineage between services. This costs one request per service and business service." default:"true"`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on the changes tools may make. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// Example configuration for the plugin
var _ = `
token: "${PAGERDUTY_API_KEY}"
region: "us"
tags:
  - "pagerduty"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "pagerduty",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "PagerDuty",
		Description:   "Discover services, business services, teams, escalation policies, schedules and integrations from PagerDuty, with service dependencies as lineage",
		Icon:          "pagerduty",
		Category:      "communication",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Unread Parts"},
		ConfigSpec:    pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(ServiceFields{}, serviceType, "PagerDuty service metadata fields"),
			pluginsdk.AssetSchemaOf(BusinessServiceFields{}, businessServiceType, "PagerDuty business service metadata fields"),
			pluginsdk.AssetSchemaOf(TeamFields{}, teamType, "PagerDuty team metadata fields"),
			pluginsdk.AssetSchemaOf(EscalationPolicyFields{}, policyType, "PagerDuty escalation policy metadata fields"),
			pluginsdk.AssetSchemaOf(ScheduleFields{}, scheduleType, "PagerDuty schedule metadata fields"),
			pluginsdk.AssetSchemaOf(IntegrationFields{}, integrationType, "PagerDuty integration metadata fields. Integration keys and email addresses are never read"),
		},
	}
}

// Source implements the PagerDuty plugin.
type Source struct {
	// baseURL replaces the region's API address. Only tests set it, to point at a fake.
	baseURL string
	// now is the clock; nil is the real one. Tests set it.
	now func() time.Time
}

var _ pluginsdk.Source = (*Source)(nil)

func (s *Source) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// loadConfig decodes, defaults and checks a raw config without calling PagerDuty. Discovery, tools and triggers share it, since the host starts a fresh process for each call.
func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	if config.Region == "" {
		config.Region = regionUS
	}
	// Every include defaults to true, which a bool's zero value cannot say, so an absent key is what turns it on.
	for key, field := range map[string]*bool{
		"include_business_services":   &config.IncludeBusinessServices,
		"include_teams":               &config.IncludeTeams,
		"include_escalation_policies": &config.IncludeEscalationPolicies,
		"include_schedules":           &config.IncludeSchedules,
		"include_integrations":        &config.IncludeIntegrations,
		"include_dependencies":        &config.IncludeDependencies,
	} {
		if _, ok := rawConfig[key]; !ok {
			*field = true
		}
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	if err := config.Tools.Validate(); err != nil {
		return nil, err
	}
	return config, nil
}

var errConnectionNotExchanged = errors.New("this pipeline is connected to PagerDuty, which this Marmot cannot use; set an API key instead")

// credential returns the token to call PagerDuty with and whether it is an OAuth access token, which PagerDuty takes as a bearer token rather than as an API key. A token alongside a connection is the access token Marmot set from it; a connection left in the config with no token means this Marmot could not exchange it.
func (c *Config) credential() (string, bool, error) {
	switch {
	case c.Token != "":
		return c.Token, c.Connection != "", nil
	case c.Connection != "":
		return "", false, errConnectionNotExchanged
	}
	return "", false, errors.New("no PagerDuty API key: set one, or connect the pipeline to PagerDuty")
}

// newAPIClient returns a client signed in with the config's credential.
func (s *Source) newAPIClient(ctx context.Context, config *Config, userAgent string) (*client, error) {
	token, bearer, err := config.credential()
	if err != nil {
		return nil, err
	}
	c := newClient(ctx, s.apiBase(config), token, userAgent)
	c.bearer = bearer
	return c, nil
}

func (s *Source) apiBase(config *Config) string {
	if s.baseURL != "" {
		return s.baseURL
	}
	if config.Region == regionEU {
		return euBaseURL
	}
	return usBaseURL
}

// Validate validates the plugin configuration without calling PagerDuty.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

// ref is a PagerDuty reference to another object.
type ref struct {
	ID      string `json:"id"`
	Type    string `json:"type"`
	Summary string `json:"summary"`
	HTMLURL string `json:"html_url"`
}

type team struct {
	ID          string `json:"id"`
	Name        string `json:"name"`
	Description string `json:"description"`
	HTMLURL     string `json:"html_url"`
	// DefaultRole is "none" for a private team.
	DefaultRole string `json:"default_role"`
}

type escalationPolicy struct {
	ID              string `json:"id"`
	Name            string `json:"name"`
	Description     string `json:"description"`
	HTMLURL         string `json:"html_url"`
	NumLoops        int    `json:"num_loops"`
	EscalationRules []struct {
		Targets []ref `json:"targets"`
	} `json:"escalation_rules"`
	Teams []ref `json:"teams"`
}

type schedule struct {
	ID                 string `json:"id"`
	Name               string `json:"name"`
	Description        string `json:"description"`
	HTMLURL            string `json:"html_url"`
	TimeZone           string `json:"time_zone"`
	Users              []ref  `json:"users"`
	EscalationPolicies []ref  `json:"escalation_policies"`
	Teams              []ref  `json:"teams"`
}

// integration holds only what is catalogued: the integration key and email address, which let anyone open incidents, are never decoded.
type integration struct {
	ID        string `json:"id"`
	Type      string `json:"type"`
	Name      string `json:"name"`
	Summary   string `json:"summary"`
	HTMLURL   string `json:"html_url"`
	CreatedAt string `json:"created_at"`
	Vendor    *ref   `json:"vendor"`
}

type urgencyRule struct {
	Type    string `json:"type"`
	Urgency string `json:"urgency"`
}

type service struct {
	ID                     string        `json:"id"`
	Name                   string        `json:"name"`
	Description            string        `json:"description"`
	HTMLURL                string        `json:"html_url"`
	Status                 string        `json:"status"`
	CreatedAt              string        `json:"created_at"`
	AlertCreation          string        `json:"alert_creation"`
	AcknowledgementTimeout *int          `json:"acknowledgement_timeout"`
	AutoResolveTimeout     *int          `json:"auto_resolve_timeout"`
	EscalationPolicy       *ref          `json:"escalation_policy"`
	Teams                  []ref         `json:"teams"`
	Integrations           []integration `json:"integrations"`
	IncidentUrgencyRule    *urgencyRule  `json:"incident_urgency_rule"`
}

type businessService struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	Description    string `json:"description"`
	HTMLURL        string `json:"html_url"`
	PointOfContact string `json:"point_of_contact"`
	Team           *ref   `json:"team"`
}

type dependency struct {
	ID                string `json:"id"`
	SupportingService ref    `json:"supporting_service"`
	DependentService  ref    `json:"dependent_service"`
}

// listAll decodes every item of a paginated list into out.
func listAll[T any](ctx context.Context, c *client, path, key string, query url.Values) ([]T, error) {
	var out []T
	err := c.list(ctx, path, key, query, func(raw json.RawMessage) error {
		var item T
		if err := json.Unmarshal(raw, &item); err != nil {
			return fmt.Errorf("decoding %s: %w", key, err)
		}
		out = append(out, item)
		return nil
	})
	return out, err
}

// account is what one run read of a PagerDuty account.
type account struct {
	teams     []team
	policies  []escalationPolicy
	schedules []schedule
	services  []service
	business  []businessService
	// left names the private teams and what belongs only to them.
	left []leftOut
}

// readAccount reads what the config asks for, without what belongs only to private teams. Teams are read even when they are not catalogued, since they say what is private.
func readAccount(ctx context.Context, c *client, config *Config) (*account, error) {
	r := &account{}
	teams, teamsErr := listTeams(ctx, c)
	access := &teamAccess{}
	if teamsErr == nil {
		access, teamsErr = readAccess(ctx, c, teams, func(string) bool { return true })
	}
	if teamsErr != nil && (config.IncludeTeams || !refused(teamsErr)) {
		return nil, teamsErr
	}
	r.teams = teams
	var err error
	if config.IncludeEscalationPolicies {
		if r.policies, err = listAll[escalationPolicy](ctx, c, "/escalation_policies", "escalation_policies", nil); err != nil {
			return nil, fmt.Errorf("listing PagerDuty escalation policies: %w", err)
		}
	}
	if config.IncludeSchedules {
		if r.schedules, err = listAll[schedule](ctx, c, "/schedules", "schedules", nil); err != nil {
			return nil, fmt.Errorf("listing PagerDuty schedules: %w", err)
		}
	}
	var query url.Values
	if config.IncludeIntegrations {
		query = url.Values{"include[]": {"integrations"}}
	}
	if r.services, err = listAll[service](ctx, c, "/services", "services", query); err != nil {
		return nil, fmt.Errorf("listing PagerDuty services: %w", err)
	}
	if config.IncludeBusinessServices {
		if r.business, err = listAll[businessService](ctx, c, "/business_services", "business_services", nil); err != nil {
			return nil, fmt.Errorf("listing PagerDuty business services: %w", err)
		}
	}
	if teamsErr != nil {
		// An account without teams has nothing private; one with teams must not lose them all to a permission.
		if r.inTeams() {
			return nil, fmt.Errorf("%w: %w", errTeamsUnread, teamsErr)
		}
		return r, nil
	}
	// A list without any team says nothing of the teams that things belong to.
	if len(teams) == 0 && r.inTeams() {
		return nil, errTeamsUnread
	}
	access.restrict(r, config)
	return r, nil
}

// Discover catalogues the account. Any read that fails fails the run, so a denied or broken call never sends objects with fields missing or reads as their removal.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c, err := s.newAPIClient(ctx, config, "marmot-plugin-pagerduty")
	if err != nil {
		return nil, err
	}
	r, err := readAccount(ctx, c, config)
	if err != nil {
		return nil, err
	}
	b := newBuilder(config)
	if config.IncludeTeams {
		for _, t := range r.teams {
			b.addTeam(t)
		}
	}
	for i := range r.policies {
		b.addPolicy(&r.policies[i])
	}
	for i := range r.schedules {
		b.addSchedule(&r.schedules[i])
	}
	for i := range r.services {
		b.addService(&r.services[i])
	}
	for i := range r.business {
		b.addBusinessService(&r.business[i])
	}

	if config.IncludeDependencies {
		for _, svc := range r.services {
			if err := b.readDependencies(ctx, c, "technical_services", svc.ID); err != nil {
				return nil, fmt.Errorf("reading the dependencies of PagerDuty service %s: %w", svc.ID, err)
			}
		}
		for _, bs := range r.business {
			if err := b.readDependencies(ctx, c, "business_services", bs.ID); err != nil {
				return nil, fmt.Errorf("reading the dependencies of PagerDuty business service %s: %w", bs.ID, err)
			}
		}
	}

	letGo(ctx, b.result, r.left)

	log.Info().
		Int("assets", len(b.result.Assets)).
		Int("lineage", len(b.result.Lineage)).
		Msg("PagerDuty discovery completed")
	return b.result, nil
}

// builder turns what was read into assets and edges.
type builder struct {
	config *Config
	result *pluginsdk.DiscoveryResult
	// teamMRN, serviceMRN and businessMRN resolve PagerDuty IDs to catalogued assets.
	teamMRN     map[string]string
	serviceMRN  map[string]string
	businessMRN map[string]string
	seen        map[string]bool
	edges       map[string]bool
}

func newBuilder(config *Config) *builder {
	return &builder{
		config:      config,
		result:      &pluginsdk.DiscoveryResult{},
		teamMRN:     map[string]string{},
		serviceMRN:  map[string]string{},
		businessMRN: map[string]string{},
		seen:        map[string]bool{},
		edges:       map[string]bool{},
	}
}

func (b *builder) addTeam(t team) {
	mrn := b.config.AssetMRN(teamType, provider, t.ID)
	b.teamMRN[t.ID] = mrn
	metadata := map[string]any{"team_id": t.ID}
	putIf(metadata, "url", t.HTMLURL)
	b.add(teamType, oneLine(t.Name), mrn, t.Description, t.HTMLURL, metadata)
}

func (b *builder) addPolicy(p *escalationPolicy) {
	mrn := b.config.AssetMRN(policyType, provider, p.ID)
	var targets []string
	for _, rule := range p.EscalationRules {
		for _, t := range rule.Targets {
			if n := oneLine(t.Summary); n != "" && !slices.Contains(targets, n) {
				targets = append(targets, n)
			}
		}
	}
	metadata := map[string]any{
		"escalation_policy_id": p.ID,
		"num_loops":            p.NumLoops,
		"levels":               len(p.EscalationRules),
	}
	putIf(metadata, "url", p.HTMLURL)
	putList(metadata, "targets", targets)
	b.owners(metadata, p.Teams)
	if b.add(policyType, oneLine(p.Name), mrn, p.Description, p.HTMLURL, metadata) {
		b.containedBy(p.Teams, mrn)
	}
}

func (b *builder) addSchedule(sc *schedule) {
	mrn := b.config.AssetMRN(scheduleType, provider, sc.ID)
	metadata := map[string]any{"schedule_id": sc.ID}
	putIf(metadata, "url", sc.HTMLURL)
	putIf(metadata, "time_zone", sc.TimeZone)
	putList(metadata, "members", summaries(sc.Users))
	putList(metadata, "escalation_policies", summaries(sc.EscalationPolicies))
	b.owners(metadata, sc.Teams)
	if b.add(scheduleType, oneLine(sc.Name), mrn, sc.Description, sc.HTMLURL, metadata) {
		b.containedBy(sc.Teams, mrn)
	}
}

func (b *builder) addService(svc *service) {
	mrn := b.config.AssetMRN(serviceType, provider, svc.ID)
	b.serviceMRN[svc.ID] = mrn
	// status is left out: it moves with every incident (active, warning, critical), so only whether the service is switched on is kept.
	metadata := map[string]any{
		"service_id": svc.ID,
		"enabled":    svc.Status != "disabled",
	}
	putIf(metadata, "url", svc.HTMLURL)
	putIf(metadata, "created_at", svc.CreatedAt)
	putIf(metadata, "alert_creation", svc.AlertCreation)
	if svc.EscalationPolicy != nil {
		putIf(metadata, "escalation_policy", oneLine(svc.EscalationPolicy.Summary))
		putIf(metadata, "escalation_policy_id", svc.EscalationPolicy.ID)
	}
	if r := svc.IncidentUrgencyRule; r != nil {
		if r.Type == "constant" {
			putIf(metadata, "urgency", r.Urgency)
		} else {
			putIf(metadata, "urgency", r.Type)
		}
	}
	if t := svc.AcknowledgementTimeout; t != nil && *t > 0 {
		metadata["acknowledgement_timeout"] = *t
	}
	if t := svc.AutoResolveTimeout; t != nil && *t > 0 {
		metadata["auto_resolve_timeout"] = *t
	}
	b.owners(metadata, svc.Teams)
	if !b.add(serviceType, oneLine(svc.Name), mrn, svc.Description, svc.HTMLURL, metadata) {
		return
	}
	b.containedBy(svc.Teams, mrn)
	if b.config.IncludeIntegrations {
		for i := range svc.Integrations {
			b.addIntegration(svc, &svc.Integrations[i], mrn)
		}
	}
}

func (b *builder) addIntegration(svc *service, in *integration, serviceMRN string) {
	mrn := b.config.AssetMRN(integrationType, provider, svc.ID, in.ID)
	name := oneLine(in.Name)
	if name == "" {
		name = oneLine(in.Summary)
	}
	metadata := map[string]any{
		"integration_id": in.ID,
		"service_id":     svc.ID,
		"service":        oneLine(svc.Name),
	}
	putIf(metadata, "integration_type", in.Type)
	if in.Vendor != nil {
		putIf(metadata, "vendor", oneLine(in.Vendor.Summary))
	}
	putIf(metadata, "url", in.HTMLURL)
	putIf(metadata, "created_at", in.CreatedAt)
	if b.add(integrationType, name, mrn, "", in.HTMLURL, metadata) {
		b.edge(mrn, serviceMRN, "FEEDS")
	}
}

func (b *builder) addBusinessService(bs *businessService) {
	mrn := b.config.AssetMRN(businessServiceType, provider, bs.ID)
	b.businessMRN[bs.ID] = mrn
	metadata := map[string]any{"business_service_id": bs.ID}
	putIf(metadata, "url", bs.HTMLURL)
	putIf(metadata, "point_of_contact", oneLine(bs.PointOfContact))
	var teams []ref
	if bs.Team != nil && bs.Team.ID != "" {
		teams = []ref{*bs.Team}
		putIf(metadata, "team", oneLine(bs.Team.Summary))
	}
	if t := summaries(teams); len(t) > 0 {
		metadata["owner"] = t[0]
		metadata["owners"] = t
	}
	if b.add(businessServiceType, oneLine(bs.Name), mrn, bs.Description, bs.HTMLURL, metadata) {
		b.containedBy(teams, mrn)
	}
}

// readDependencies turns one service's dependencies into DEPENDS_ON edges from the supporting service to the one that depends on it. An edge is sent only when both ends are catalogued, so a service outside the run never becomes a dangling edge.
func (b *builder) readDependencies(ctx context.Context, c *client, kind, id string) error {
	var out struct {
		Relationships []dependency `json:"relationships"`
	}
	if err := c.get(ctx, "/service_dependencies/"+kind+"/"+url.PathEscape(id), nil, &out); err != nil {
		return err
	}
	for _, d := range out.Relationships {
		from, ok1 := b.resolve(d.SupportingService)
		to, ok2 := b.resolve(d.DependentService)
		if ok1 && ok2 {
			b.edge(from, to, "DEPENDS_ON")
		}
	}
	return nil
}

func (b *builder) resolve(r ref) (string, bool) {
	switch r.Type {
	case "business_service_reference", "business_service":
		m, ok := b.businessMRN[r.ID]
		return m, ok
	default:
		m, ok := b.serviceMRN[r.ID]
		return m, ok
	}
}

func (b *builder) owners(metadata map[string]any, teams []ref) {
	names := summaries(teams)
	if len(names) == 0 {
		return
	}
	metadata["teams"] = names
	metadata["owners"] = names
	if len(names) == 1 {
		metadata["owner"] = names[0]
	}
}

func (b *builder) containedBy(teams []ref, child string) {
	for _, t := range teams {
		if parent, ok := b.teamMRN[t.ID]; ok {
			b.edge(parent, child, "CONTAINS")
		}
	}
}

func (b *builder) edge(source, target, kind string) {
	key := source + " " + kind + " " + target
	if source == target || b.edges[key] {
		return
	}
	b.edges[key] = true
	b.result.Lineage = append(b.result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: kind})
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
	if d := oneLine(description); d != "" {
		asset.Description = &d
	}
	if u, err := url.Parse(link); err == nil && u.Scheme == "https" {
		asset.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "PagerDuty", Icon: "pagerduty", URL: link}}
	}
	b.result.Assets = append(b.result.Assets, asset)
	return true
}

func summaries(refs []ref) []string {
	var out []string
	for _, r := range refs {
		if n := oneLine(r.Summary); n != "" && !slices.Contains(out, n) {
			out = append(out, n)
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
