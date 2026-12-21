package ga4

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"sort"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	alpha "google.golang.org/api/analyticsadmin/v1alpha"
	admin "google.golang.org/api/analyticsadmin/v1beta"
)

type discovery struct {
	config *Config
	api    *adminAPI
	result *pluginsdk.DiscoveryResult
	edges  map[string]bool
}

func (d *discovery) run(ctx context.Context) error {
	accounts, err := d.accounts(ctx)
	if err != nil {
		return err
	}
	found := map[string]bool{}
	for _, acct := range accounts {
		accountID := lastSegment(acct.Name)
		props, err := d.api.listProperties(ctx, accountID)
		if err != nil {
			return fmt.Errorf("listing the properties of account %s: %w", accountID, err)
		}
		props = d.selected(props)
		if len(d.config.PropertyIDs) > 0 && len(props) == 0 {
			continue
		}
		accountMRN := d.config.AssetMRN(accountType, provider, accountID)
		meta := map[string]any{"account_id": accountID}
		setString(meta, "region_code", acct.RegionCode)
		setString(meta, "create_time", acct.CreateTime)
		d.addAsset(accountMRN, accountType, orDefault(acct.DisplayName, "Account "+accountID), "", meta, nil)
		for _, p := range props {
			propertyID := lastSegment(p.Name)
			found[propertyID] = true
			if err := d.discoverProperty(ctx, accountMRN, p); err != nil {
				return err
			}
		}
	}
	for _, id := range d.config.PropertyIDs {
		if !found[id] {
			return fmt.Errorf("property %s was not found in the accounts the credentials can read", id)
		}
	}
	return nil
}

// accounts are the configured accounts, read one by one, or every account the credentials can read.
func (d *discovery) accounts(ctx context.Context) ([]*admin.GoogleAnalyticsAdminV1betaAccount, error) {
	var out []*admin.GoogleAnalyticsAdminV1betaAccount
	if len(d.config.AccountIDs) == 0 {
		listed, err := d.api.listAccounts(ctx)
		if err != nil {
			return nil, fmt.Errorf("listing accounts: %w", err)
		}
		out = listed
	} else {
		for _, id := range d.config.AccountIDs {
			a, err := d.api.getAccount(ctx, id)
			if err != nil {
				return nil, fmt.Errorf("reading account %s: %w", id, err)
			}
			out = append(out, a)
		}
	}
	out = slices.DeleteFunc(out, func(a *admin.GoogleAnalyticsAdminV1betaAccount) bool { return a == nil || lastSegment(a.Name) == "" })
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return slices.CompactFunc(out, func(a, b *admin.GoogleAnalyticsAdminV1betaAccount) bool { return a.Name == b.Name }), nil
}

// selected keeps the properties the config names, or all of them when it names none, sorted by name.
func (d *discovery) selected(props []*admin.GoogleAnalyticsAdminV1betaProperty) []*admin.GoogleAnalyticsAdminV1betaProperty {
	props = slices.DeleteFunc(props, func(p *admin.GoogleAnalyticsAdminV1betaProperty) bool {
		if p == nil || lastSegment(p.Name) == "" {
			return true
		}
		return len(d.config.PropertyIDs) > 0 && !slices.Contains(d.config.PropertyIDs, lastSegment(p.Name))
	})
	sort.Slice(props, func(i, j int) bool { return props[i].Name < props[j].Name })
	return slices.CompactFunc(props, func(a, b *admin.GoogleAnalyticsAdminV1betaProperty) bool { return a.Name == b.Name })
}

func (d *discovery) discoverProperty(ctx context.Context, accountMRN string, p *admin.GoogleAnalyticsAdminV1betaProperty) error {
	id := lastSegment(p.Name)
	name := "properties/" + id
	propertyMRN := d.config.AssetMRN(propertyType, provider, id)

	dims, err := d.api.listCustomDimensions(ctx, name)
	if err != nil {
		return fmt.Errorf("listing the custom dimensions of property %s: %w", id, err)
	}
	metrics, err := d.api.listCustomMetrics(ctx, name)
	if err != nil {
		return fmt.Errorf("listing the custom metrics of property %s: %w", id, err)
	}

	meta := map[string]any{"property_id": id, "account_id": lastSegment(p.Account)}
	setString(meta, "property_type", strings.ToLower(enum(p.PropertyType, "PROPERTY_TYPE_")))
	setString(meta, "time_zone", p.TimeZone)
	setString(meta, "currency_code", p.CurrencyCode)
	setString(meta, "industry_category", enum(p.IndustryCategory, ""))
	setString(meta, "service_level", enum(p.ServiceLevel, ""))
	setString(meta, "create_time", p.CreateTime)
	if strings.HasPrefix(p.Parent, "properties/") {
		setString(meta, "parent_property_id", lastSegment(p.Parent))
	}

	if d.config.IncludeProductLinks {
		if err := d.productLinks(ctx, name, meta); err != nil {
			return err
		}
	}
	var datasetMRNs []string
	if d.config.IncludeBigQueryLinks {
		if datasetMRNs, err = d.bigQueryLinks(ctx, id, meta); err != nil {
			return err
		}
	}

	d.addAsset(propertyMRN, propertyType, orDefault(p.DisplayName, "Property "+id), "", meta, definitionColumns(dims, metrics))
	d.link(accountMRN, propertyMRN, containsEdge)
	for _, m := range datasetMRNs {
		d.link(propertyMRN, m, producesEdge)
	}

	if err := d.dataStreams(ctx, id, propertyMRN); err != nil {
		return err
	}
	if err := d.keyEvents(ctx, id, propertyMRN); err != nil {
		return err
	}
	if d.config.IncludeAudiences {
		if err := d.audiences(ctx, id, propertyMRN); err != nil {
			return err
		}
	}
	return nil
}

// productLinks records the Firebase project and Google Ads accounts a property is linked to. Who created a link is never read.
func (d *discovery) productLinks(ctx context.Context, property string, meta map[string]any) error {
	firebase, err := d.api.listFirebaseLinks(ctx, property)
	if err != nil {
		return fmt.Errorf("listing the Firebase links of %s: %w", property, err)
	}
	var projects []string
	for _, l := range firebase {
		if l != nil && lastSegment(l.Project) != "" {
			projects = append(projects, lastSegment(l.Project))
		}
	}
	slices.Sort(projects)
	if projects = slices.Compact(projects); len(projects) > 0 {
		// A property links to at most one Firebase project.
		meta["firebase_project"] = projects[0]
	}
	ads, err := d.api.listGoogleAdsLinks(ctx, property)
	if err != nil {
		return fmt.Errorf("listing the Google Ads links of %s: %w", property, err)
	}
	var customers []string
	for _, l := range ads {
		if l != nil && strings.TrimSpace(l.CustomerId) != "" {
			customers = append(customers, strings.TrimSpace(l.CustomerId))
		}
	}
	slices.Sort(customers)
	if customers = slices.Compact(customers); len(customers) > 0 {
		meta["google_ads_customer_ids"] = customers
	}
	return nil
}

// bigQueryLinks records a property's BigQuery export and returns the MRN of each dataset it exports to whose project ID the config gives.
func (d *discovery) bigQueryLinks(ctx context.Context, propertyID string, meta map[string]any) ([]string, error) {
	links, err := d.api.listBigQueryLinks(ctx, "properties/"+propertyID)
	if err != nil {
		return nil, fmt.Errorf("listing the BigQuery links of property %s: %w", propertyID, err)
	}
	links = slices.DeleteFunc(links, func(l *alpha.GoogleAnalyticsAdminV1alphaBigQueryLink) bool {
		return l == nil || lastSegment(l.Project) == ""
	})
	sort.Slice(links, func(i, j int) bool { return links[i].Name < links[j].Name })
	dataset := exportDataset(propertyID)
	var mrns []string
	for i, l := range links {
		number := lastSegment(l.Project)
		projectID, ok := d.config.BigQueryProjects[number]
		if !ok && !numericID.MatchString(number) {
			// Google documents the project as a number, but an ID needs no mapping.
			projectID, ok = number, true
		}
		if i == 0 {
			// A property has at most one BigQuery link.
			meta["bigquery_project_number"] = number
			if ok {
				meta["bigquery_project"] = projectID
			}
			meta["bigquery_dataset"] = dataset
			setString(meta, "bigquery_dataset_location", l.DatasetLocation)
			meta["bigquery_daily_export"] = l.DailyExportEnabled
			meta["bigquery_fresh_daily_export"] = l.FreshDailyExportEnabled
			meta["bigquery_streaming_export"] = l.StreamingExportEnabled
		}
		if !ok {
			log.Warn().Str("property", propertyID).Str("project_number", number).Msg("BigQuery link to a project missing from bigquery_projects, so no lineage is drawn to its dataset")
			continue
		}
		mrns = append(mrns, bigQueryDatasetMRN(projectID, dataset, d.config.BigQueryZone))
	}
	return mrns, nil
}

func (d *discovery) dataStreams(ctx context.Context, propertyID, propertyMRN string) error {
	streams, err := d.api.listDataStreams(ctx, "properties/"+propertyID)
	if err != nil {
		return fmt.Errorf("listing the data streams of property %s: %w", propertyID, err)
	}
	sort.Slice(streams, func(i, j int) bool { return streams[i].Name < streams[j].Name })
	for _, st := range streams {
		if st == nil || lastSegment(st.Name) == "" {
			continue
		}
		streamID := lastSegment(st.Name)
		meta := map[string]any{"stream_id": streamID, "property_id": propertyID}
		setString(meta, "stream_type", streamType(st.Type))
		setString(meta, "create_time", st.CreateTime)
		if w := st.WebStreamData; w != nil {
			setString(meta, "measurement_id", w.MeasurementId)
			setString(meta, "default_uri", w.DefaultUri)
			setString(meta, "firebase_app_id", w.FirebaseAppId)
		}
		if a := st.AndroidAppStreamData; a != nil {
			setString(meta, "package_name", a.PackageName)
			setString(meta, "firebase_app_id", a.FirebaseAppId)
		}
		if a := st.IosAppStreamData; a != nil {
			setString(meta, "bundle_id", a.BundleId)
			setString(meta, "firebase_app_id", a.FirebaseAppId)
		}
		m := d.config.AssetMRN(dataStreamType, provider, propertyID, streamID)
		d.addAsset(m, dataStreamType, orDefault(st.DisplayName, "Data stream "+streamID), "", meta, nil)
		d.link(propertyMRN, m, containsEdge)
	}
	return nil
}

func (d *discovery) keyEvents(ctx context.Context, propertyID, propertyMRN string) error {
	events, err := d.api.listKeyEvents(ctx, "properties/"+propertyID)
	if err != nil {
		return fmt.Errorf("listing the key events of property %s: %w", propertyID, err)
	}
	events = slices.DeleteFunc(events, func(e *admin.GoogleAnalyticsAdminV1betaKeyEvent) bool {
		return e == nil || strings.TrimSpace(e.EventName) == ""
	})
	sort.Slice(events, func(i, j int) bool { return events[i].EventName < events[j].EventName })
	events = slices.CompactFunc(events, func(a, b *admin.GoogleAnalyticsAdminV1betaKeyEvent) bool { return a.EventName == b.EventName })
	names := make([]string, 0, len(events))
	for _, e := range events {
		names = append(names, e.EventName)
	}
	mrns := eventMRNs(d.config.BaseConfig, propertyID, names)
	for _, e := range events {
		meta := map[string]any{"property_id": propertyID, "event_name": e.EventName, "custom": e.Custom}
		setString(meta, "key_event_id", lastSegment(e.Name))
		setString(meta, "counting_method", enum(e.CountingMethod, ""))
		setString(meta, "create_time", e.CreateTime)
		if v := e.DefaultValue; v != nil {
			meta["default_value"] = v.NumericValue
			setString(meta, "default_currency", v.CurrencyCode)
		}
		m := mrns[e.EventName]
		d.addAsset(m, eventTypeType, e.EventName, "", meta, nil)
		d.link(propertyMRN, m, containsEdge)
	}
	return nil
}

// eventMRNs names each key event's asset by its event name. Event names are case-sensitive and an MRN folds case, so names that would share an MRN each get a short hash of the exact name.
func eventMRNs(base pluginsdk.BaseConfig, propertyID string, names []string) map[string]string {
	byMRN := map[string][]string{}
	for _, n := range names {
		m := base.AssetMRN(eventTypeType, provider, propertyID, n)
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
			out[n] = base.AssetMRN(eventTypeType, provider, propertyID, n+"~"+hex.EncodeToString(sum[:4]))
		}
	}
	return out
}

// audiences catalogues a property's audiences. Their filter clauses can hold the values they match, so they are never requested.
func (d *discovery) audiences(ctx context.Context, propertyID, propertyMRN string) error {
	audiences, err := d.api.listAudiences(ctx, "properties/"+propertyID)
	if err != nil {
		return fmt.Errorf("listing the audiences of property %s: %w", propertyID, err)
	}
	sort.Slice(audiences, func(i, j int) bool { return audiences[i].Name < audiences[j].Name })
	for _, a := range audiences {
		if a == nil || lastSegment(a.Name) == "" {
			continue
		}
		audienceID := lastSegment(a.Name)
		meta := map[string]any{"audience_id": audienceID, "property_id": propertyID, "ads_personalization_enabled": a.AdsPersonalizationEnabled}
		if a.MembershipDurationDays > 0 {
			meta["membership_duration_days"] = a.MembershipDurationDays
		}
		setString(meta, "exclusion_duration_mode", enum(a.ExclusionDurationMode, ""))
		if a.EventTrigger != nil {
			setString(meta, "trigger_event", a.EventTrigger.EventName)
		}
		setString(meta, "create_time", a.CreateTime)
		m := d.config.AssetMRN(cohortType, provider, propertyID, audienceID)
		d.addAsset(m, cohortType, orDefault(a.DisplayName, "Audience "+audienceID), a.Description, meta, nil)
		d.link(propertyMRN, m, containsEdge)
	}
	return nil
}

// definitionColumn is a custom dimension or custom metric as a column of the property's schema.
type definitionColumn struct {
	Name                       string   `json:"column_name"`
	DataType                   string   `json:"data_type"`
	Description                string   `json:"description,omitempty"`
	DisplayName                string   `json:"display_name,omitempty"`
	Kind                       string   `json:"kind"`
	Scope                      string   `json:"scope,omitempty"`
	MeasurementUnit            string   `json:"measurement_unit,omitempty"`
	RestrictedMetricTypes      []string `json:"restricted_metric_types,omitempty"`
	DisallowAdsPersonalization bool     `json:"disallow_ads_personalization,omitempty"`
}

// definitionColumns lists custom dimensions, then custom metrics, each sorted by parameter name and scope. A dimension is a string; a metric is a number in its measurement unit.
func definitionColumns(dims []*admin.GoogleAnalyticsAdminV1betaCustomDimension, metrics []*admin.GoogleAnalyticsAdminV1betaCustomMetric) []definitionColumn {
	var dimCols, metricCols []definitionColumn
	for _, c := range dims {
		if c == nil || strings.TrimSpace(c.ParameterName) == "" {
			continue
		}
		dimCols = append(dimCols, definitionColumn{
			Name:                       strings.TrimSpace(c.ParameterName),
			DataType:                   "string",
			Description:                strings.TrimSpace(c.Description),
			DisplayName:                strings.TrimSpace(c.DisplayName),
			Kind:                       "dimension",
			Scope:                      enum(c.Scope, ""),
			DisallowAdsPersonalization: c.DisallowAdsPersonalization,
		})
	}
	for _, c := range metrics {
		if c == nil || strings.TrimSpace(c.ParameterName) == "" {
			continue
		}
		restricted := slices.Clone(c.RestrictedMetricType)
		restricted = slices.DeleteFunc(restricted, func(s string) bool { return enum(s, "") == "" })
		slices.Sort(restricted)
		metricCols = append(metricCols, definitionColumn{
			Name:                  strings.TrimSpace(c.ParameterName),
			DataType:              "number",
			Description:           strings.TrimSpace(c.Description),
			DisplayName:           strings.TrimSpace(c.DisplayName),
			Kind:                  "metric",
			Scope:                 enum(c.Scope, ""),
			MeasurementUnit:       enum(c.MeasurementUnit, ""),
			RestrictedMetricTypes: slices.Compact(restricted),
		})
	}
	byName := func(cols []definitionColumn) {
		sort.SliceStable(cols, func(i, j int) bool {
			if cols[i].Name != cols[j].Name {
				return cols[i].Name < cols[j].Name
			}
			return cols[i].Scope < cols[j].Scope
		})
	}
	byName(dimCols)
	byName(metricCols)
	return append(dimCols, metricCols...)
}

func (d *discovery) addAsset(mrnValue, assetType, name, description string, metadata map[string]any, columns []definitionColumn) {
	asset := pluginsdk.Asset{
		MRN:       &mrnValue,
		Name:      &name,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Tags:      slices.Clone(d.config.Tags),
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

// lastSegment is the ID at the end of a resource name such as properties/123.
func lastSegment(name string) string {
	name = strings.TrimSpace(name)
	return name[strings.LastIndex(name, "/")+1:]
}

// enum is an API enum value without its prefix, or "" when it is unset or UNSPECIFIED.
func enum(value, prefix string) string {
	value = strings.TrimPrefix(strings.TrimSpace(value), prefix)
	if value == "" || strings.HasSuffix(value, "UNSPECIFIED") {
		return ""
	}
	return value
}

// streamType names a data stream's platform.
func streamType(t string) string {
	switch t {
	case "WEB_DATA_STREAM":
		return "web"
	case "ANDROID_APP_DATA_STREAM":
		return "android"
	case "IOS_APP_DATA_STREAM":
		return "ios"
	}
	return enum(t, "")
}

func setString(m map[string]any, key, value string) {
	if value = strings.TrimSpace(value); value != "" {
		m[key] = value
	}
}

func orDefault(s, fallback string) string {
	if s = strings.TrimSpace(s); s == "" {
		return fallback
	}
	return s
}
