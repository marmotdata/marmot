// Package stripe catalogues a Stripe account's configuration: the account, the product catalogue with each product's prices, webhook endpoints, billing meters and the documented schema of Stripe's core objects, with lineage from those objects through Stripe Data Pipeline to the warehouse tables it writes when the config names the destination. It never lists customers, charges, invoices, payment methods or any other record. Its tools archive and restore allowed products and read balance totals when a runner allows it, and its trigger reports webhook endpoints Stripe has disabled.
package stripe

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	stripego "github.com/stripe/stripe-go/v87"
)

const (
	provider = "Stripe"

	accountType  = "Account"
	productType  = "Product"
	webhookType  = "Webhook"
	meterType    = "Meter"
	objectType   = "Table"
	pipelineType = "Pipeline"
)

// defaultObjects are the object types described when the config names none: the ones payments, billing and finance teams query most.
var defaultObjects = []string{"balance_transaction", "charge", "customer", "dispute", "invoice", "payment_intent", "payout", "price", "product", "refund", "subscription", "subscription_item"}

// DataPipelineConfig names the warehouse Stripe Data Pipeline delivers to. Stripe's API does not expose it, so it comes from the config.
type DataPipelineConfig struct {
	Warehouse string `json:"warehouse,omitempty" label:"Warehouse" description:"Warehouse Stripe Data Pipeline delivers to: snowflake, redshift or databricks. Leave empty if the account has no Data Pipeline." validate:"omitempty,oneof=snowflake redshift databricks"`
	Database  string `json:"database,omitempty" label:"Database" description:"Database the pipeline's tables are in, or the catalog for Databricks."`
	Schema    string `json:"schema,omitempty" label:"Schema" description:"Schema the pipeline's tables are in."`
	Host      string `json:"host,omitempty" label:"Redshift host" description:"Host of the Redshift cluster or workgroup, so Marmot can find the zone that catalogs it. Not needed when a zone is set."`
	Zone      string `json:"zone,omitempty" label:"Warehouse zone" description:"Marmot zone the warehouse's own plugin catalogs it in."`
}

// Config for the Stripe plugin.
type Config struct {
	pluginsdk.BaseConfig `json:",inline" group:"Advanced"`

	APIKey string `json:"api_key" label:"Restricted key" description:"A Stripe restricted key with read access to the resources to catalog, starting rk_live_ or rk_test_." validate:"required" sensitive:"true"`

	IncludeProducts         bool     `json:"include_products" group:"Discovery" label:"Products" description:"Catalog products, with each product's prices as its columns." default:"true"`
	IncludeArchivedProducts bool     `json:"include_archived_products" group:"Discovery" label:"Archived products" description:"Also catalog archived products, marked inactive." default:"true"`
	IncludeWebhooks         bool     `json:"include_webhook_endpoints" group:"Discovery" label:"Webhook endpoints" description:"Catalog webhook endpoints by host, with the events each receives." default:"true"`
	IncludeMeters           bool     `json:"include_meters" group:"Discovery" label:"Billing meters" description:"Catalog billing meters." default:"true"`
	IncludeObjects          bool     `json:"include_object_schemas" group:"Discovery" label:"Object schemas" description:"Catalog Stripe's core object types as tables with their documented fields, so warehouse lineage has a source." default:"true"`
	Objects                 []string `json:"objects,omitempty" group:"Discovery" label:"Objects" description:"Object types to catalog, such as charge or subscription. Empty catalogs the 12 core types."`

	DataPipeline DataPipelineConfig `json:"data_pipeline,omitempty" group:"Discovery" label:"Data Pipeline" description:"Where Stripe Data Pipeline delivers the account's data, for lineage from each object to its warehouse table."`

	APIBase string `json:"api_base,omitempty" group:"Advanced" label:"API base URL" description:"Base URL of the Stripe API. Leave empty for https://api.stripe.com."`

	Tools ToolsConfig `json:"tools,omitempty" group:"Tools" description:"Limits on what tools may read and change. A tool runs only once it is switched on, in Marmot or in the policy file of your own runner."`
}

// Example configuration for the plugin
var _ = `
api_key: "${STRIPE_RESTRICTED_KEY}"
data_pipeline:
  warehouse: "snowflake"
  database: "STRIPE"
  schema: "STRIPE"
tags:
  - "stripe"
`

// Meta describes the plugin to the Marmot host.
func Meta() pluginsdk.Meta {
	return pluginsdk.Meta{
		ID:            "stripe",
		MarmotVersion: ">=0.13.0",
		IdentityScope: pluginsdk.IdentityScopeAccount,
		// Warehouse tables belong to the warehouse: its own plugin's description, schema and metadata win.
		Federates:   true,
		Name:        "Stripe",
		Description: "Discover the Stripe account, products and prices, webhook endpoints, billing meters and object schemas, with lineage to Data Pipeline warehouse tables, without reading customer records",
		Icon:        "stripe",
		Category:    "saas",
		Status:      "experimental",
		Features:    []string{"Assets", "Lineage"},
		ConfigSpec:  pluginsdk.DeriveSpec(Config{}),
		AssetSchemas: []pluginsdk.AssetSchema{
			pluginsdk.AssetSchemaOf(AccountFields{}, accountType, "Stripe account metadata fields"),
			pluginsdk.AssetSchemaOf(ProductFields{}, productType, "Stripe product metadata fields"),
			pluginsdk.AssetSchemaOf(WebhookFields{}, webhookType, "Stripe webhook endpoint metadata fields"),
			pluginsdk.AssetSchemaOf(MeterFields{}, meterType, "Stripe billing meter metadata fields"),
			pluginsdk.AssetSchemaOf(ObjectFields{}, objectType, "Stripe object type metadata fields"),
			pluginsdk.AssetSchemaOf(PipelineFields{}, pipelineType, "Stripe Data Pipeline metadata fields"),
		},
	}
}

// Source implements the Stripe plugin.
type Source struct{}

var (
	_ pluginsdk.Source  = (*Source)(nil)
	_ pluginsdk.Toolset = (*Source)(nil)
	_ pluginsdk.Watcher = (*Source)(nil)
)

// loadConfig decodes, defaults and checks a raw config without calling Stripe. Discovery, tools and triggers share it, since the host starts a fresh process for each call.
func loadConfig(rawConfig pluginsdk.RawConfig) (*Config, error) {
	config, err := pluginsdk.UnmarshalConfig[Config](rawConfig)
	if err != nil {
		return nil, fmt.Errorf("unmarshaling config: %w", err)
	}
	// These default to true, which a bool's zero value cannot say, so an absent key is what turns each on.
	for key, field := range map[string]*bool{
		"include_products":          &config.IncludeProducts,
		"include_archived_products": &config.IncludeArchivedProducts,
		"include_webhook_endpoints": &config.IncludeWebhooks,
		"include_meters":            &config.IncludeMeters,
		"include_object_schemas":    &config.IncludeObjects,
	} {
		if _, ok := rawConfig[key]; !ok {
			*field = true
		}
	}
	if err := pluginsdk.ValidateStruct(config); err != nil {
		return nil, err
	}
	config.APIKey = strings.TrimSpace(config.APIKey)
	if _, err := keyMode(config.APIKey); err != nil {
		return nil, err
	}
	if len(config.Objects) == 0 {
		config.Objects = slices.Clone(defaultObjects)
	}
	for i, o := range config.Objects {
		o = strings.ToLower(strings.TrimSpace(o))
		if _, ok := catalog.Objects[o]; !ok {
			return nil, fmt.Errorf("objects: %q is not one of %s", config.Objects[i], strings.Join(knownObjects(), ", "))
		}
		config.Objects[i] = o
	}
	sort.Strings(config.Objects)
	config.Objects = slices.Compact(config.Objects)
	if err := config.DataPipeline.validate(); err != nil {
		return nil, err
	}
	if config.APIBase != "" {
		u, err := url.Parse(config.APIBase)
		if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.RawQuery != "" || u.User != nil {
			return nil, fmt.Errorf("api_base: %q is not an http or https URL", config.APIBase)
		}
		config.APIBase = strings.TrimSuffix(config.APIBase, "/")
	}
	if err := config.Tools.validate(); err != nil {
		return nil, err
	}
	return config, nil
}

func (dp *DataPipelineConfig) validate() error {
	dp.Warehouse = strings.ToLower(strings.TrimSpace(dp.Warehouse))
	dp.Database, dp.Schema, dp.Zone = strings.TrimSpace(dp.Database), strings.TrimSpace(dp.Schema), strings.TrimSpace(dp.Zone)
	if dp.Warehouse == "" {
		if dp.Database != "" || dp.Schema != "" || dp.Host != "" || dp.Zone != "" {
			return errors.New("data_pipeline: set warehouse as well as the database and schema")
		}
		return nil
	}
	if !slices.Contains(warehouses, dp.Warehouse) {
		return fmt.Errorf("data_pipeline.warehouse: %q is not one of %s", dp.Warehouse, strings.Join(warehouses, ", "))
	}
	if dp.Database == "" || dp.Schema == "" {
		return errors.New("data_pipeline: database and schema are both needed with a warehouse")
	}
	if dp.Host != "" && dp.Warehouse != warehouseRedshift {
		return errors.New("data_pipeline.host is only used for Redshift")
	}
	return nil
}

// keyMode says whether a secret or restricted key reads test or live data.
func keyMode(key string) (string, error) {
	for _, prefix := range []string{"rk_", "sk_"} {
		rest, ok := strings.CutPrefix(key, prefix)
		if !ok {
			continue
		}
		switch {
		case strings.HasPrefix(rest, "test_"):
			return "test", nil
		case strings.HasPrefix(rest, "live_"):
			return "live", nil
		}
	}
	return "", errors.New("api_key: not a Stripe restricted key; it should start rk_live_ or rk_test_")
}

func (s *Source) client(ctx context.Context, config *Config) *client {
	return newClient(pluginsdk.HTTPClient(ctx), config.APIBase, config.APIKey)
}

// Validate validates the plugin configuration without calling Stripe.
func (s *Source) Validate(rawConfig pluginsdk.RawConfig) (pluginsdk.RawConfig, error) {
	if _, err := loadConfig(rawConfig); err != nil {
		return nil, err
	}
	return rawConfig, nil
}

type discovery struct {
	config     *Config
	result     *pluginsdk.DiscoveryResult
	accountMRN string
}

// Discover catalogues the account's configuration. Any list that fails fails the run, so a key that loses a permission never empties what the catalog holds.
func (s *Source) Discover(ctx context.Context, rawConfig pluginsdk.RawConfig) (*pluginsdk.DiscoveryResult, error) {
	config, err := loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	c := s.client(ctx, config)
	d := &discovery{config: config, result: &pluginsdk.DiscoveryResult{Assets: []pluginsdk.Asset{}, Lineage: []pluginsdk.LineageEdge{}}}

	acct, err := c.account(ctx)
	if err != nil {
		return nil, fmt.Errorf("reading the Stripe account: %w", describe(err))
	}
	d.discoverAccount(acct)

	if config.IncludeProducts {
		products, err := c.products(ctx, config.IncludeArchivedProducts)
		if err != nil {
			return nil, fmt.Errorf("listing Stripe products: %w", describe(err))
		}
		prices, err := c.prices(ctx)
		if err != nil {
			return nil, fmt.Errorf("listing Stripe prices: %w", describe(err))
		}
		d.discoverProducts(products, prices)
	}
	if config.IncludeWebhooks {
		endpoints, err := c.webhookEndpoints(ctx)
		if err != nil {
			return nil, fmt.Errorf("listing Stripe webhook endpoints: %w", describe(err))
		}
		d.discoverWebhooks(endpoints)
	}
	if config.IncludeMeters {
		meters, err := c.meters(ctx)
		if err != nil {
			return nil, fmt.Errorf("listing Stripe billing meters (turn off include_meters if the account does not use usage-based billing): %w", describe(err))
		}
		d.discoverMeters(meters)
	}
	if config.IncludeObjects {
		d.discoverObjects(acct.ID)
	}

	log.Info().Int("assets", len(d.result.Assets)).Int("lineage", len(d.result.Lineage)).Msg("Stripe discovery completed")
	return d.result, nil
}

func (d *discovery) discoverAccount(acct *stripego.Account) {
	mode, _ := keyMode(d.config.APIKey)
	m := map[string]any{
		"account_id":        acct.ID,
		"mode":              mode,
		"charges_enabled":   acct.ChargesEnabled,
		"payouts_enabled":   acct.PayoutsEnabled,
		"details_submitted": acct.DetailsSubmitted,
	}
	setString(m, "country", acct.Country)
	setString(m, "default_currency", string(acct.DefaultCurrency))
	setString(m, "business_type", string(acct.BusinessType))
	name := acct.ID
	if acct.BusinessProfile != nil && acct.BusinessProfile.Name != "" {
		name = acct.BusinessProfile.Name
		m["business_name"] = acct.BusinessProfile.Name
	}
	if acct.Controller != nil {
		setString(m, "controller_type", string(acct.Controller.Type))
	}
	if caps := activeCapabilities(acct.Capabilities); len(caps) > 0 {
		m["capabilities"] = caps
	}
	// Email, phone numbers, addresses, people, bank accounts and requirements are never read from the account.
	d.accountMRN = d.config.AssetMRN(accountType, provider, acct.ID)
	d.addAsset(d.accountMRN, accountType, name, "", m, nil)
}

// activeCapabilities names the capabilities whose status is active, sorted.
func activeCapabilities(caps *stripego.AccountCapabilities) []string {
	if caps == nil {
		return nil
	}
	data, err := json.Marshal(caps)
	if err != nil {
		return nil
	}
	var statuses map[string]string
	if err := json.Unmarshal(data, &statuses); err != nil {
		return nil
	}
	var out []string
	for name, st := range statuses {
		if st == "active" {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// priceColumn is one price of a product. Amounts are left out: the catalog describes how a product is sold, not for how much.
type priceColumn struct {
	Name          string `json:"column_name"`
	DataType      string `json:"data_type"`
	Description   string `json:"description,omitempty"`
	Active        bool   `json:"active"`
	Currency      string `json:"currency"`
	BillingScheme string `json:"billing_scheme,omitempty"`
	Interval      string `json:"interval,omitempty"`
	IntervalCount int64  `json:"interval_count,omitempty"`
	UsageType     string `json:"usage_type,omitempty"`
	Meter         string `json:"meter,omitempty"`
	TaxBehavior   string `json:"tax_behavior,omitempty"`
	LookupKey     string `json:"lookup_key,omitempty"`
}

func (d *discovery) discoverProducts(products []*stripego.Product, prices []*stripego.Price) {
	byProduct := map[string][]priceColumn{}
	for _, p := range prices {
		if p.Product == nil || p.Product.ID == "" {
			continue
		}
		col := priceColumn{
			Name: p.ID, DataType: string(p.Type), Description: p.Nickname, Active: p.Active, Currency: string(p.Currency),
			BillingScheme: string(p.BillingScheme), TaxBehavior: string(p.TaxBehavior), LookupKey: p.LookupKey,
		}
		if r := p.Recurring; r != nil {
			col.Interval, col.IntervalCount, col.UsageType, col.Meter = string(r.Interval), r.IntervalCount, string(r.UsageType), r.Meter
		}
		byProduct[p.Product.ID] = append(byProduct[p.Product.ID], col)
	}
	sort.Slice(products, func(i, j int) bool { return products[i].ID < products[j].ID })
	for _, p := range products {
		m := map[string]any{"product_id": p.ID, "active": p.Active, "livemode": p.Livemode}
		if p.DefaultPrice != nil {
			setString(m, "default_price", p.DefaultPrice.ID)
		}
		if p.TaxCode != nil {
			setString(m, "tax_code", p.TaxCode.ID)
		}
		setString(m, "unit_label", p.UnitLabel)
		setString(m, "statement_descriptor", p.StatementDescriptor)
		setString(m, "url", p.URL)
		if keys := sortedKeys(p.Metadata); len(keys) > 0 {
			m["metadata_keys"] = keys
		}
		setString(m, "created", unixTime(p.Created))
		cols := byProduct[p.ID]
		sort.Slice(cols, func(i, j int) bool { return cols[i].Name < cols[j].Name })
		productMRN := d.config.AssetMRN(productType, provider, p.ID)
		d.addAsset(productMRN, productType, p.Name, p.Description, m, cols)
		d.link(d.accountMRN, productMRN, "CONTAINS")
	}
}

func (d *discovery) discoverWebhooks(endpoints []*stripego.WebhookEndpoint) {
	sort.Slice(endpoints, func(i, j int) bool { return endpoints[i].ID < endpoints[j].ID })
	for _, e := range endpoints {
		host := urlHost(e.URL)
		events := slices.Clone(e.EnabledEvents)
		sort.Strings(events)
		m := map[string]any{"endpoint_id": e.ID, "status": e.Status, "enabled_events": nonNil(events), "livemode": e.Livemode}
		setString(m, "url_host", host)
		setString(m, "api_version", e.APIVersion)
		setString(m, "application", e.Application)
		setString(m, "created", unixTime(e.Created))
		name := host
		if name == "" {
			name = e.ID
		}
		// The secret is never read, and the URL's path and query are left out because they can carry a token.
		endpointMRN := d.config.AssetMRN(webhookType, provider, e.ID)
		d.addAsset(endpointMRN, webhookType, name, e.Description, m, nil)
		d.link(d.accountMRN, endpointMRN, "CONTAINS")
	}
}

func (d *discovery) discoverMeters(meters []*stripego.BillingMeter) {
	sort.Slice(meters, func(i, j int) bool { return meters[i].ID < meters[j].ID })
	for _, mt := range meters {
		m := map[string]any{"meter_id": mt.ID, "livemode": mt.Livemode}
		setString(m, "event_name", mt.EventName)
		setString(m, "status", string(mt.Status))
		if mt.DefaultAggregation != nil {
			setString(m, "aggregation", string(mt.DefaultAggregation.Formula))
		}
		if mt.CustomerMapping != nil {
			setString(m, "customer_mapping_key", mt.CustomerMapping.EventPayloadKey)
		}
		if mt.ValueSettings != nil {
			setString(m, "value_key", mt.ValueSettings.EventPayloadKey)
		}
		setString(m, "event_time_window", string(mt.EventTimeWindow))
		setString(m, "created", unixTime(mt.Created))
		name := mt.DisplayName
		if name == "" {
			name = mt.ID
		}
		meterMRN := d.config.AssetMRN(meterType, provider, mt.ID)
		d.addAsset(meterMRN, meterType, name, "", m, nil)
		d.link(d.accountMRN, meterMRN, "CONTAINS")
	}
}

// discoverObjects adds each configured object type as a table of the account, and when the config names a Data Pipeline destination, the pipeline and the warehouse table it writes for each object.
func (d *discovery) discoverObjects(accountID string) {
	dp := d.config.DataPipeline
	pipelineMRN := ""
	if dp.Warehouse != "" {
		pipelineMRN = d.config.AssetMRN(pipelineType, provider, accountID, "data_pipeline")
		d.addAsset(pipelineMRN, pipelineType, "Stripe Data Pipeline", "", map[string]any{"warehouse": dp.Warehouse, "database": dp.Database, "schema": dp.Schema}, nil)
		d.link(d.accountMRN, pipelineMRN, "CONTAINS")
	}
	for _, object := range d.config.Objects {
		m := map[string]any{"stripe_object": object, "api_version": catalog.APIVersion, "data_pipeline_table": pipelineTable(object)}
		objectMRN := d.config.AssetMRN(objectType, provider, accountID, object)
		d.addAsset(objectMRN, objectType, object, catalog.Objects[object].Description, m, objectColumns(object))
		d.link(d.accountMRN, objectMRN, "CONTAINS")

		if pipelineMRN == "" {
			continue
		}
		wt, ok := destinationTable(dp, object)
		if !ok {
			continue
		}
		tableMRN := tableMRN(wt, dp.Zone)
		d.addAsset(tableMRN, "Table", wt.Path[len(wt.Path)-1], "", map[string]any{"stripe_object": object}, nil)
		d.result.Assets[len(d.result.Assets)-1].Providers = []string{wt.Provider}
		d.link(objectMRN, pipelineMRN, "FEEDS")
		d.link(pipelineMRN, tableMRN, "PRODUCES")
	}
}

func (d *discovery) addAsset(mrnValue, assetType, name, description string, metadata map[string]any, columns any) {
	asset := pluginsdk.Asset{
		MRN:       &mrnValue,
		Name:      &name,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Tags:      d.config.Tags,
	}
	if description != "" {
		asset.Description = &description
	}
	var err error
	switch cols := columns.(type) {
	case []priceColumn:
		if len(cols) > 0 {
			err = pluginsdk.SetColumns(&asset, cols)
		}
	case []objectColumn:
		err = pluginsdk.SetColumns(&asset, cols)
	}
	if err != nil {
		// Only strings, numbers and bools go in.
		panic(fmt.Sprintf("encoding columns: %v", err))
	}
	d.result.Assets = append(d.result.Assets, asset)
}

func (d *discovery) link(source, target, edgeType string) {
	d.result.Lineage = append(d.result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: edgeType})
}

// urlHost is the host of a URL, without its path, query or credentials.
func urlHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return strings.ToLower(u.Host)
}

// unixTime renders a Stripe timestamp, or "" when it is unset.
func unixTime(sec int64) string {
	if sec <= 0 {
		return ""
	}
	return time.Unix(sec, 0).UTC().Format(time.RFC3339)
}

func setString(m map[string]any, key, value string) {
	if value != "" {
		m[key] = value
	}
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}
