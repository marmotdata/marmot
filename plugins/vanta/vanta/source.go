// Package vanta catalogues a Vanta compliance program as governance context: the frameworks in the program, their controls, the tests that check them, policies, vendors and the integrations Vanta reads from. A framework contains its controls, a test references each control it is mapped to and depends on the integrations it reads. People, personnel, devices, background checks and evidence files are never read. Its trigger reports tests that start failing.
package vanta

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

const (
	provider = "Vanta"

	frameworkType   = "Framework"
	controlType     = "Control"
	testType        = "Test"
	policyType      = "Policy"
	vendorType      = "Vendor"
	integrationType = "Integration"

	containsEdge   = "CONTAINS"
	referencesEdge = "REFERENCES"
	dependsOnEdge  = "DEPENDS_ON"

	commercialAPI = "https://api.vanta.com/v1"
	govAPI        = "https://api.vanta-gov.com/v1"

	// maxIDLength bounds a Vanta ID the plugin puts in a path or a name.
	maxIDLength = 200
	// maxNames bounds the framework names kept on a control.
	maxNames = 50
)

// Statistics sent for each framework.
const (
	metricControlsCompleted = "framework.controls_completed"
	metricControlsTotal     = "framework.controls_total"
	metricCompletion        = "framework.completion_percent"
	metricTestsPassing      = "framework.tests_passing"
	metricTestsTotal        = "framework.tests_total"
	metricDocumentsPassing  = "framework.documents_passing"
	metricDocumentsTotal    = "framework.documents_total"
)

// Config for the Vanta plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	ClientID     string `json:"client_id" label:"Client ID" description:"The client ID of a Manage Vanta application, from Settings, Developer Console in Vanta." validate:"required,max=200"`
	ClientSecret string `json:"client_secret" label:"Client secret" description:"The application's client secret. The plugin asks only for the read-only scope." sensitive:"true" validate:"required"`

	IncludeFrameworks   bool `json:"include_frameworks" group:"Discovery" label:"Frameworks" description:"Catalog the frameworks in the program, such as SOC 2, with their progress as statistics." default:"true"`
	IncludeControls     bool `json:"include_controls" group:"Discovery" label:"Controls" description:"Catalog controls, each contained by the frameworks it is part of." default:"true"`
	IncludeTests        bool `json:"include_tests" group:"Discovery" label:"Tests" description:"Catalog Vanta's automated tests with their status, and what to do when one fails as documentation." default:"true"`
	LinkTests           bool `json:"link_tests" group:"Discovery" label:"Tests to controls" description:"Link each test to the controls it is mapped to. This asks Vanta once for each control." default:"true"`
	IncludePolicies     bool `json:"include_policies" group:"Discovery" label:"Policies" description:"Catalog policies with their approval status and a link to the approved version." default:"true"`
	IncludeVendors      bool `json:"include_vendors" group:"Discovery" label:"Vendors" description:"Catalog vendors with their status and risk levels." default:"true"`
	IncludeIntegrations bool `json:"include_integrations" group:"Discovery" label:"Integrations" description:"Catalog the integrations Vanta reads from, such as AWS or GitHub, and link tests to them." default:"true"`
	IncludeOwners       bool `json:"include_owners" group:"Discovery" label:"Owner names" description:"Record the display name of each control's and test's owner. Email addresses are never read." default:"true"`

	IncludeDeactivatedTests bool `json:"include_deactivated_tests" group:"Discovery" label:"Deactivated tests" description:"Also catalog tests that are turned off." default:"false"`
	IncludeArchivedVendors  bool `json:"include_archived_vendors" group:"Discovery" label:"Archived vendors" description:"Also catalog vendors marked as archived." default:"false"`

	IncludeLimited bool `json:"include_limited" group:"Discovery" label:"Texts of unknown access" description:"Open the texts to search and assistants although Vanta does not say who may see them. Turn it on when everyone may see all that is catalogued." default:"false"`

	Gov bool `json:"gov" group:"Advanced" label:"Vanta Gov" description:"Use Vanta Gov (FedRAMP) at api.vanta-gov.com instead of api.vanta.com." default:"false"`
}

// Example configuration for the plugin
var _ = `
client_id: "vci_..."
client_secret: "${VANTA_CLIENT_SECRET}"
tags:
  - "compliance"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "vanta",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		Name:          "Vanta",
		Description:   "Discover Vanta frameworks, controls, tests, policies, vendors and integrations as governance context, without reading people, devices or evidence files",
		Icon:          "vanta",
		Category:      "saas",
		Status:        "experimental",
		Features:      []string{"Assets", "Lineage", "Documentation", "Statistics"},
		// Vanta allows 50 calls a minute, and linking tests asks once for each control.
		ConnectionTestTimeoutSeconds: 120,
		ConfigSpec:                   pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(FrameworkFields{}, frameworkType, "Vanta framework metadata fields"),
			pluginsdk.AssetSchemaOf(ControlFields{}, controlType, "Vanta control metadata fields"),
			pluginsdk.AssetSchemaOf(TestFields{}, testType, "Vanta test metadata fields"),
			pluginsdk.AssetSchemaOf(PolicyFields{}, policyType, "Vanta policy metadata fields"),
			pluginsdk.AssetSchemaOf(VendorFields{}, vendorType, "Vanta vendor metadata fields"),
			pluginsdk.AssetSchemaOf(IntegrationFields{}, integrationType, "Vanta integration metadata fields"),
		},
	}
}

// Source implements the Vanta plugin.
type Source struct {
	// now is the clock; nil is the real one. Tests set it.
	now func() time.Time
	// httpClient, when set, replaces the SDK's client, for tests against a TLS fake.
	httpClient *http.Client
	// sleep, when set, replaces waiting between retries. Tests set it.
	sleep func(context.Context, time.Duration) error
	// apiBase, when set, replaces Vanta's API address. Tests set it.
	apiBase *url.URL
}

var _ pluginsdk.Source = (*Source)(nil)

func (s *Source) clock() time.Time {
	if s.now != nil {
		return s.now()
	}
	return time.Now()
}

// loadConfig decodes, defaults and checks a raw config without calling Vanta. Discovery and triggers share it, since the host starts a fresh process for each call.
func (s *Source) loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	// These default to true, which a bool's zero value cannot say, so an absent key is what turns each on.
	for key, field := range map[string]*bool{
		"include_frameworks":   &config.IncludeFrameworks,
		"include_controls":     &config.IncludeControls,
		"include_tests":        &config.IncludeTests,
		"link_tests":           &config.LinkTests,
		"include_policies":     &config.IncludePolicies,
		"include_vendors":      &config.IncludeVendors,
		"include_integrations": &config.IncludeIntegrations,
		"include_owners":       &config.IncludeOwners,
	} {
		if _, ok := rawConfig[key]; !ok {
			*field = true
		}
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	config.ClientID = strings.TrimSpace(config.ClientID)
	if config.ClientID == "" || strings.ContainsAny(config.ClientID, " \t\r\n") {
		return nil, fmt.Errorf("client_id: not a Vanta client ID")
	}
	if strings.ContainsAny(config.ClientSecret, "\r\n") {
		return nil, fmt.Errorf("client_secret: not a Vanta client secret")
	}
	return config, nil
}

func (s *Source) base(config *Config) *url.URL {
	if s.apiBase != nil {
		u := *s.apiBase
		return &u
	}
	raw := commercialAPI
	if config.Gov {
		raw = govAPI
	}
	u, _ := url.Parse(raw)
	return u
}

func (s *Source) newAPIClient(ctx context.Context, config *Config, userAgent string) *client {
	c := newClient(ctx, s.base(config), config.ClientID, config.ClientSecret, userAgent)
	if s.httpClient != nil {
		h := *s.httpClient
		h.Timeout = requestTimeout
		h.CheckRedirect = c.http.CheckRedirect
		c.http = &h
	}
	if s.sleep != nil {
		c.sleep = s.sleep
	}
	c.now = s.clock
	return c
}

// Validate validates the plugin configuration without calling Vanta.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := s.loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

// Vanta records, holding only the fields the plugin uses. An owner's email address, a vendor's account manager, contract and sign-in details, and custom fields are never decoded.
type (
	organization struct {
		ID          string `json:"id"`
		DisplayName string `json:"displayName"`
	}
	owner struct {
		DisplayName string `json:"displayName"`
	}
	framework struct {
		ID                   string   `json:"id"`
		DisplayName          string   `json:"displayName"`
		ShorthandName        string   `json:"shorthandName"`
		Description          string   `json:"description"`
		Status               *string  `json:"status"`
		NumControlsCompleted *float64 `json:"numControlsCompleted"`
		NumControlsTotal     *float64 `json:"numControlsTotal"`
		NumDocumentsPassing  *float64 `json:"numDocumentsPassing"`
		NumDocumentsTotal    *float64 `json:"numDocumentsTotal"`
		NumTestsPassing      *float64 `json:"numTestsPassing"`
		NumTestsTotal        *float64 `json:"numTestsTotal"`
		IsPurchased          bool     `json:"isPurchased"`
		ActiveVariants       []struct {
			Label string `json:"label"`
		} `json:"activeVariants"`
	}
	control struct {
		ID                    string   `json:"id"`
		ExternalID            *string  `json:"externalId"`
		Name                  string   `json:"name"`
		Description           string   `json:"description"`
		Source                string   `json:"source"`
		Domains               []string `json:"domains"`
		Owner                 *owner   `json:"owner"`
		Role                  *string  `json:"role"`
		CreationDate          *string  `json:"creationDate"`
		ModificationDate      *string  `json:"modificationDate"`
		ImplementationDetails *string  `json:"implementationDetails"`
	}
	test struct {
		ID                     string   `json:"id"`
		Name                   string   `json:"name"`
		LatestFlipDate         *string  `json:"latestFlipDate"`
		Description            string   `json:"description"`
		FailureDescription     string   `json:"failureDescription"`
		RemediationDescription string   `json:"remediationDescription"`
		Category               string   `json:"category"`
		Integrations           []string `json:"integrations"`
		Status                 string   `json:"status"`
		Version                *struct {
			Major float64 `json:"major"`
			Minor float64 `json:"minor"`
		} `json:"version"`
		DeactivatedStatusInfo *struct {
			IsDeactivated bool `json:"isDeactivated"`
		} `json:"deactivatedStatusInfo"`
		Owner *owner `json:"owner"`
	}
	policy struct {
		ID             string  `json:"id"`
		Name           string  `json:"name"`
		Description    string  `json:"description"`
		Status         string  `json:"status"`
		ApprovedAtDate *string `json:"approvedAtDate"`
		LatestVersion  *struct {
			Status string `json:"status"`
		} `json:"latestVersion"`
		LatestApprovedVersion *struct {
			VersionID string `json:"versionId"`
			Documents []struct {
				Language *string `json:"language"`
				URL      string  `json:"url"`
			} `json:"documents"`
		} `json:"latestApprovedVersion"`
	}
	vendor struct {
		ID                               string  `json:"id"`
		Name                             string  `json:"name"`
		WebsiteURL                       *string `json:"websiteUrl"`
		ServicesProvided                 *string `json:"servicesProvided"`
		Status                           string  `json:"status"`
		InherentRiskLevel                *string `json:"inherentRiskLevel"`
		ResidualRiskLevel                *string `json:"residualRiskLevel"`
		VendorHeadquarters               *string `json:"vendorHeadquarters"`
		LastSecurityReviewCompletionDate *string `json:"lastSecurityReviewCompletionDate"`
		NextSecurityReviewDueDate        *string `json:"nextSecurityReviewDueDate"`
		LatestDecision                   *struct {
			Status string `json:"status"`
		} `json:"latestDecision"`
		ParentVendor *struct {
			ID   string `json:"id"`
			Name string `json:"name"`
		} `json:"parentVendor"`
	}
	integration struct {
		IntegrationID string   `json:"integrationId"`
		DisplayName   string   `json:"displayName"`
		ResourceKinds []string `json:"resourceKinds"`
		Connections   []struct {
			IsDisabled bool `json:"isDisabled"`
		} `json:"connections"`
	}
)

// Discover catalogues the program. Any read that fails fails the run, so a denied or broken call never sends assets with fields missing or reads as their removal.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := s.loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c := s.newAPIClient(ctx, config, "marmot-plugin-vanta")

	var org organization
	if err := c.get(ctx, "/organization", nil, &org); err != nil {
		return nil, fmt.Errorf("reading the Vanta organization: %w", err)
	}
	if org.ID = oneLine(org.ID); !validID(org.ID) {
		return nil, fmt.Errorf("reading the Vanta organization: it has no usable ID")
	}
	b := newBuilder(config, org.ID)

	var frameworks []framework
	if config.IncludeFrameworks {
		all, err := listAll[framework](ctx, c, "/frameworks", nil)
		if err != nil {
			return nil, fmt.Errorf("listing Vanta frameworks: %w", err)
		}
		for _, f := range all {
			// Frameworks outside the program carry no progress and are not part of it.
			if f.IsPurchased && validID(f.ID) {
				frameworks = append(frameworks, f)
			}
		}
	}

	if config.IncludeControls {
		controls, err := listAll[control](ctx, c, "/controls", nil)
		if err != nil {
			return nil, fmt.Errorf("listing Vanta controls: %w", err)
		}
		members := map[string][]string{}
		for _, f := range frameworks {
			in, err := listAll[control](ctx, c, "/frameworks/"+url.PathEscape(f.ID)+"/controls", nil)
			if err != nil {
				return nil, fmt.Errorf("listing the controls of Vanta framework %s: %w", f.ID, err)
			}
			name := firstNonEmpty(oneLine(f.ShorthandName), oneLine(f.DisplayName), f.ID)
			for _, ctl := range in {
				if !validID(ctl.ID) {
					continue
				}
				b.pending(b.mrn(frameworkType, f.ID), b.mrn(controlType, ctl.ID), containsEdge)
				if !slices.Contains(members[ctl.ID], name) && len(members[ctl.ID]) < maxNames {
					members[ctl.ID] = append(members[ctl.ID], name)
				}
			}
		}
		for _, f := range frameworks {
			b.addFramework(f)
		}
		for _, ctl := range controls {
			b.addControl(ctl, members[ctl.ID])
		}
		if config.IncludeTests && config.LinkTests {
			for _, ctl := range controls {
				if !validID(ctl.ID) {
					continue
				}
				tests, err := listAll[test](ctx, c, "/controls/"+url.PathEscape(ctl.ID)+"/tests", nil)
				if err != nil {
					return nil, fmt.Errorf("listing the tests of Vanta control %s: %w", ctl.ID, err)
				}
				for _, t := range tests {
					if validID(t.ID) {
						b.pending(b.mrn(testType, t.ID), b.mrn(controlType, ctl.ID), referencesEdge)
					}
				}
			}
		}
	} else {
		for _, f := range frameworks {
			b.addFramework(f)
		}
	}

	if config.IncludeIntegrations {
		integrations, err := listAll[integration](ctx, c, "/integrations", nil)
		if err != nil {
			return nil, fmt.Errorf("listing Vanta integrations: %w", err)
		}
		for _, in := range integrations {
			b.addIntegration(in)
		}
	}

	if config.IncludeTests {
		tests, err := listAll[test](ctx, c, "/tests", nil)
		if err != nil {
			return nil, fmt.Errorf("listing Vanta tests: %w", err)
		}
		for _, t := range tests {
			b.addTest(t)
		}
	}

	if config.IncludePolicies {
		policies, err := listAll[policy](ctx, c, "/policies", nil)
		if err != nil {
			return nil, fmt.Errorf("listing Vanta policies: %w", err)
		}
		for _, p := range policies {
			b.addPolicy(p)
		}
	}

	if config.IncludeVendors {
		vendors, err := listAll[vendor](ctx, c, "/vendors", nil)
		if err != nil {
			return nil, fmt.Errorf("listing Vanta vendors: %w", err)
		}
		for _, v := range vendors {
			b.addVendor(v)
		}
	}

	b.resolve()
	sayWhoMaySee(b.result, config.IncludeLimited, func(string) string { return closedReason })
	log.Info().
		Int("assets", len(b.result.Assets)).
		Int("lineage", len(b.result.Lineage)).
		Msg("Vanta discovery completed")
	return b.result, nil
}

// validID reports whether a Vanta ID is usable in a path and a name.
func validID(id string) bool {
	return id != "" && len(id) <= maxIDLength && !strings.ContainsAny(id, "/\\?# \t\r\n") && id == oneLine(id)
}

// builder turns what was read into assets and edges.
type builder struct {
	config *Config
	org    string
	result *pluginsdk.DiscoveryResult
	seen   map[string]bool
	edges  map[string]bool
	// later holds edges drawn before both ends were catalogued; resolve keeps those whose ends both were.
	later []pluginsdk.LineageEdge
}

func newBuilder(config *Config, org string) *builder {
	return &builder{config: config, org: org, result: &pluginsdk.DiscoveryResult{}, seen: map[string]bool{}, edges: map[string]bool{}}
}

// mrn names an asset by its Vanta ID under the organization's ID, so a rename keeps the asset and two organizations, whose library IDs such as soc2 are the same, never share one.
func (b *builder) mrn(assetType, id string) string {
	return b.config.AssetMRN(assetType, provider, b.org, id)
}

func (b *builder) addFramework(f framework) {
	m := b.mrn(frameworkType, f.ID)
	md := map[string]any{"framework_id": f.ID}
	putIf(md, "shorthand_name", oneLine(f.ShorthandName))
	if f.Status != nil {
		putIf(md, "status", oneLine(*f.Status))
	}
	var variants []string
	for _, v := range f.ActiveVariants {
		if l := oneLine(v.Label); l != "" && !slices.Contains(variants, l) {
			variants = append(variants, l)
		}
	}
	if len(variants) > 0 {
		md["active_variants"] = variants
	}
	if !b.add(frameworkType, firstNonEmpty(oneLine(f.DisplayName), oneLine(f.ShorthandName), f.ID), m, f.Description, "", md) {
		return
	}
	stat := func(name string, v *float64) {
		if v != nil && *v >= 0 {
			b.result.Statistics = append(b.result.Statistics, pluginsdk.Statistic{AssetMRN: m, MetricName: name, Value: *v})
		}
	}
	stat(metricControlsCompleted, f.NumControlsCompleted)
	stat(metricControlsTotal, f.NumControlsTotal)
	if f.NumControlsCompleted != nil && f.NumControlsTotal != nil && *f.NumControlsTotal > 0 && *f.NumControlsCompleted >= 0 {
		pct := *f.NumControlsCompleted / *f.NumControlsTotal * 100
		stat(metricCompletion, &pct)
	}
	stat(metricTestsPassing, f.NumTestsPassing)
	stat(metricTestsTotal, f.NumTestsTotal)
	stat(metricDocumentsPassing, f.NumDocumentsPassing)
	stat(metricDocumentsTotal, f.NumDocumentsTotal)
}

func (b *builder) addControl(ctl control, frameworks []string) {
	if !validID(ctl.ID) {
		return
	}
	m := b.mrn(controlType, ctl.ID)
	md := map[string]any{"control_id": ctl.ID}
	putIf(md, "external_id", oneLine(deref(ctl.ExternalID)))
	putIf(md, "source", oneLine(ctl.Source))
	var domains []string
	for _, d := range ctl.Domains {
		if d = oneLine(d); d != "" && !slices.Contains(domains, d) {
			domains = append(domains, d)
		}
	}
	if len(domains) > 0 {
		md["domains"] = domains
	}
	if len(frameworks) > 0 {
		sorted := slices.Clone(frameworks)
		sort.Strings(sorted)
		md["frameworks"] = sorted
	}
	putIf(md, "role", oneLine(deref(ctl.Role)))
	putIf(md, "created_at", oneLine(deref(ctl.CreationDate)))
	putIf(md, "updated_at", oneLine(deref(ctl.ModificationDate)))
	b.owner(md, ctl.Owner)
	name := firstNonEmpty(oneLine(ctl.Name), ctl.ID)
	if !b.add(controlType, name, m, ctl.Description, "", md) {
		return
	}
	if details := block(deref(ctl.ImplementationDetails)); details != "" {
		b.doc(m, "## Implementation\n\n"+details)
	}
}

func (b *builder) addTest(t test) {
	if !validID(t.ID) {
		return
	}
	deactivated := t.Status == "DEACTIVATED" || (t.DeactivatedStatusInfo != nil && t.DeactivatedStatusInfo.IsDeactivated)
	if deactivated && !b.config.IncludeDeactivatedTests {
		return
	}
	m := b.mrn(testType, t.ID)
	md := map[string]any{"test_id": t.ID}
	putIf(md, "status", oneLine(t.Status))
	putIf(md, "category", oneLine(t.Category))
	var integrations []string
	for _, in := range t.Integrations {
		if in = oneLine(in); in != "" && !slices.Contains(integrations, in) {
			integrations = append(integrations, in)
		}
	}
	if len(integrations) > 0 {
		md["integrations"] = integrations
	}
	if t.Version != nil {
		md["version"] = strconv.FormatFloat(t.Version.Major, 'f', -1, 64) + "." + strconv.FormatFloat(t.Version.Minor, 'f', -1, 64)
	}
	putIf(md, "latest_flip_date", oneLine(deref(t.LatestFlipDate)))
	b.owner(md, t.Owner)
	if !b.add(testType, firstNonEmpty(oneLine(t.Name), t.ID), m, t.Description, "", md) {
		return
	}
	var parts []string
	if f := block(t.FailureDescription); f != "" {
		parts = append(parts, "## When it fails\n\n"+f)
	}
	if r := block(t.RemediationDescription); r != "" {
		parts = append(parts, "## How to fix it\n\n"+r)
	}
	if len(parts) > 0 {
		b.doc(m, strings.Join(parts, "\n\n"))
	}
	for _, in := range integrations {
		if validID(in) {
			b.pending(m, b.mrn(integrationType, in), dependsOnEdge)
		}
	}
}

func (b *builder) addPolicy(p policy) {
	if !validID(p.ID) {
		return
	}
	md := map[string]any{"policy_id": p.ID}
	putIf(md, "status", oneLine(p.Status))
	putIf(md, "approved_at", oneLine(deref(p.ApprovedAtDate)))
	if p.LatestVersion != nil {
		putIf(md, "latest_version_status", oneLine(p.LatestVersion.Status))
	}
	link := ""
	if v := p.LatestApprovedVersion; v != nil {
		putIf(md, "latest_approved_version_id", oneLine(v.VersionID))
		// The English copy when there is one, else the first with no language, else the first.
		rank := func(lang *string) int {
			switch strings.ToUpper(deref(lang)) {
			case "EN":
				return 0
			case "", "NOT_SPECIFIED":
				return 1
			}
			return 2
		}
		best := -1
		for i, d := range v.Documents {
			if httpsURL(d.URL) && (best < 0 || rank(d.Language) < rank(v.Documents[best].Language)) {
				best = i
			}
		}
		if best >= 0 {
			link = v.Documents[best].URL
			md["url"] = link
		}
	}
	b.add(policyType, firstNonEmpty(oneLine(p.Name), p.ID), b.mrn(policyType, p.ID), p.Description, link, md)
}

func (b *builder) addVendor(v vendor) {
	if !validID(v.ID) || (v.Status == "ARCHIVED" && !b.config.IncludeArchivedVendors) {
		return
	}
	m := b.mrn(vendorType, v.ID)
	md := map[string]any{"vendor_id": v.ID}
	if u := deref(v.WebsiteURL); httpsURL(u) || strings.HasPrefix(u, "http://") {
		md["website_url"] = oneLine(u)
	}
	putIf(md, "status", oneLine(v.Status))
	putIf(md, "inherent_risk_level", oneLine(deref(v.InherentRiskLevel)))
	putIf(md, "residual_risk_level", oneLine(deref(v.ResidualRiskLevel)))
	if v.LatestDecision != nil {
		putIf(md, "decision", oneLine(v.LatestDecision.Status))
	}
	putIf(md, "headquarters", oneLine(deref(v.VendorHeadquarters)))
	putIf(md, "last_security_review", oneLine(deref(v.LastSecurityReviewCompletionDate)))
	putIf(md, "next_security_review_due", oneLine(deref(v.NextSecurityReviewDueDate)))
	if p := v.ParentVendor; p != nil && validID(p.ID) {
		putIf(md, "parent_vendor", oneLine(p.Name))
		b.pending(b.mrn(vendorType, p.ID), m, containsEdge)
	}
	b.add(vendorType, firstNonEmpty(oneLine(v.Name), v.ID), m, deref(v.ServicesProvided), "", md)
}

func (b *builder) addIntegration(in integration) {
	if !validID(in.IntegrationID) {
		return
	}
	md := map[string]any{"integration_id": in.IntegrationID, "connections": len(in.Connections)}
	disabled := 0
	for _, c := range in.Connections {
		if c.IsDisabled {
			disabled++
		}
	}
	md["disabled_connections"] = disabled
	var kinds []string
	for _, k := range in.ResourceKinds {
		if k = oneLine(k); k != "" && !slices.Contains(kinds, k) {
			kinds = append(kinds, k)
		}
	}
	if len(kinds) > 0 {
		md["resource_kinds"] = kinds
	}
	b.add(integrationType, firstNonEmpty(oneLine(in.DisplayName), in.IntegrationID), b.mrn(integrationType, in.IntegrationID), "", "", md)
}

// owner records an owner's display name, when owner names are wanted.
func (b *builder) owner(md map[string]any, o *owner) {
	if o == nil || !b.config.IncludeOwners {
		return
	}
	if n := oneLine(o.DisplayName); n != "" {
		md["owner"] = n
		md["owners"] = []string{n}
	}
}

func (b *builder) doc(mrn, content string) {
	b.result.Documentation = append(b.result.Documentation, pluginsdk.Documentation{MRN: mrn, Content: capText(content, maxDocBytes), Source: provider})
}

// pending records an edge to draw once every asset is known.
func (b *builder) pending(source, target, kind string) {
	b.later = append(b.later, pluginsdk.LineageEdge{Source: source, Target: target, Type: kind})
}

// resolve draws each pending edge whose two ends were catalogued in this run, once.
func (b *builder) resolve() {
	for _, e := range b.later {
		key := e.Source + " " + e.Type + " " + e.Target
		if e.Source == e.Target || b.edges[key] || !b.seen[e.Source] || !b.seen[e.Target] {
			continue
		}
		b.edges[key] = true
		b.result.Lineage = append(b.result.Lineage, e)
	}
	b.later = nil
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
	if d := capText(oneLine(description), maxDescription); d != "" {
		asset.Description = &d
	}
	if link != "" {
		asset.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "Vanta", Icon: "vanta", URL: link}}
	}
	b.result.Assets = append(b.result.Assets, asset)
	return true
}

func httpsURL(s string) bool {
	u, err := url.Parse(strings.TrimSpace(s))
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil
}

func deref(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}
