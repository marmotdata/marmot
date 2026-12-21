package ga4

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"golang.org/x/oauth2"
	alpha "google.golang.org/api/analyticsadmin/v1alpha"
	admin "google.golang.org/api/analyticsadmin/v1beta"
	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
)

const (
	// readonlyScope is the only scope the plugin asks for: it can read the Admin API's configuration and change nothing.
	readonlyScope = "https://www.googleapis.com/auth/analytics.readonly"
	// pageSize is the most the Admin API returns in one page.
	pageSize       = 200
	requestTimeout = 60 * time.Second
	userAgent      = "marmot-plugin-ga4"
)

// Every call names the fields it keeps, so values the plugin has no use for, such as the email of whoever created a Google Ads link, never leave Google.
const (
	accountFields      googleapi.Field = "name,displayName,regionCode,createTime"
	accountsFields     googleapi.Field = "accounts(" + accountFields + "),nextPageToken"
	propertiesFields   googleapi.Field = "properties(name,parent,account,displayName,propertyType,timeZone,currencyCode,industryCategory,serviceLevel,createTime),nextPageToken"
	dataStreamsFields  googleapi.Field = "dataStreams(name,type,displayName,createTime,webStreamData,androidAppStreamData,iosAppStreamData),nextPageToken"
	dimensionsFields   googleapi.Field = "customDimensions(name,parameterName,displayName,description,scope,disallowAdsPersonalization),nextPageToken"
	metricsFields      googleapi.Field = "customMetrics(name,parameterName,displayName,description,measurementUnit,scope,restrictedMetricType),nextPageToken"
	keyEventsFields    googleapi.Field = "keyEvents(name,eventName,createTime,custom,countingMethod,defaultValue),nextPageToken"
	firebaseLinkFields googleapi.Field = "firebaseLinks(name,project),nextPageToken"
	adsLinkFields      googleapi.Field = "googleAdsLinks(name,customerId),nextPageToken"
	audiencesFields    googleapi.Field = "audiences(name,displayName,description,membershipDurationDays,adsPersonalizationEnabled,exclusionDurationMode,eventTrigger/eventName,createTime),nextPageToken"
	bigQueryLinkFields googleapi.Field = "bigqueryLinks(name,project,datasetLocation,dailyExportEnabled,streamingExportEnabled,freshDailyExportEnabled),nextPageToken"
)

// adminAPI is what discovery reads. Accounts, properties and their configuration come from the stable v1beta API; audiences and BigQuery links exist only in v1alpha.
type adminAPI struct {
	beta  *admin.Service
	alpha *alpha.Service
}

// connect builds the Admin API clients. Every request, the token requests included, leaves through the SDK's HTTP client, so a sandboxed plugin reaches Google through the host.
func (s *Source) connect(ctx context.Context, config *Config) (*adminAPI, error) {
	ts := s.tokens
	if ts == nil {
		tokenCtx := context.WithValue(ctx, oauth2.HTTPClient, pluginsdk.HTTPClient(ctx))
		var err error
		if ts, err = config.GCPConfig.TokenSource(tokenCtx, readonlyScope); err != nil {
			return nil, fmt.Errorf("loading Google credentials: %w", err)
		}
	}
	base := pluginsdk.HTTPClient(ctx)
	hc := &http.Client{
		Transport: &oauth2.Transport{Source: oauth2.ReuseTokenSource(nil, ts), Base: base.Transport},
		Timeout:   requestTimeout,
		// A redirect would carry the bearer token to wherever it points.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	opts := []option.ClientOption{option.WithHTTPClient(hc), option.WithUserAgent(userAgent)}
	if s.endpoint != "" {
		// The generated clients resolve their paths against the endpoint, which must end in a slash.
		opts = append(opts, option.WithEndpoint(strings.TrimRight(s.endpoint, "/")+"/"))
	}
	beta, err := admin.NewService(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("creating the Analytics Admin API client: %w", err)
	}
	al, err := alpha.NewService(ctx, opts...)
	if err != nil {
		return nil, fmt.Errorf("creating the Analytics Admin API v1alpha client: %w", err)
	}
	return &adminAPI{beta: beta, alpha: al}, nil
}

func (a *adminAPI) listAccounts(ctx context.Context) ([]*admin.GoogleAnalyticsAdminV1betaAccount, error) {
	var out []*admin.GoogleAnalyticsAdminV1betaAccount
	err := a.beta.Accounts.List().PageSize(pageSize).Fields(accountsFields).Pages(ctx, func(r *admin.GoogleAnalyticsAdminV1betaListAccountsResponse) error {
		out = append(out, r.Accounts...)
		return nil
	})
	return out, err
}

func (a *adminAPI) getAccount(ctx context.Context, id string) (*admin.GoogleAnalyticsAdminV1betaAccount, error) {
	return a.beta.Accounts.Get("accounts/" + id).Fields(accountFields).Context(ctx).Do()
}

func (a *adminAPI) listProperties(ctx context.Context, accountID string) ([]*admin.GoogleAnalyticsAdminV1betaProperty, error) {
	var out []*admin.GoogleAnalyticsAdminV1betaProperty
	// ancestor, unlike parent, also returns the account's subproperties.
	err := a.beta.Properties.List().Filter("ancestor:accounts/"+accountID).PageSize(pageSize).Fields(propertiesFields).Pages(ctx, func(r *admin.GoogleAnalyticsAdminV1betaListPropertiesResponse) error {
		out = append(out, r.Properties...)
		return nil
	})
	return out, err
}

func (a *adminAPI) listDataStreams(ctx context.Context, property string) ([]*admin.GoogleAnalyticsAdminV1betaDataStream, error) {
	var out []*admin.GoogleAnalyticsAdminV1betaDataStream
	err := a.beta.Properties.DataStreams.List(property).PageSize(pageSize).Fields(dataStreamsFields).Pages(ctx, func(r *admin.GoogleAnalyticsAdminV1betaListDataStreamsResponse) error {
		out = append(out, r.DataStreams...)
		return nil
	})
	return out, err
}

func (a *adminAPI) listCustomDimensions(ctx context.Context, property string) ([]*admin.GoogleAnalyticsAdminV1betaCustomDimension, error) {
	var out []*admin.GoogleAnalyticsAdminV1betaCustomDimension
	err := a.beta.Properties.CustomDimensions.List(property).PageSize(pageSize).Fields(dimensionsFields).Pages(ctx, func(r *admin.GoogleAnalyticsAdminV1betaListCustomDimensionsResponse) error {
		out = append(out, r.CustomDimensions...)
		return nil
	})
	return out, err
}

func (a *adminAPI) listCustomMetrics(ctx context.Context, property string) ([]*admin.GoogleAnalyticsAdminV1betaCustomMetric, error) {
	var out []*admin.GoogleAnalyticsAdminV1betaCustomMetric
	err := a.beta.Properties.CustomMetrics.List(property).PageSize(pageSize).Fields(metricsFields).Pages(ctx, func(r *admin.GoogleAnalyticsAdminV1betaListCustomMetricsResponse) error {
		out = append(out, r.CustomMetrics...)
		return nil
	})
	return out, err
}

func (a *adminAPI) listKeyEvents(ctx context.Context, property string) ([]*admin.GoogleAnalyticsAdminV1betaKeyEvent, error) {
	var out []*admin.GoogleAnalyticsAdminV1betaKeyEvent
	err := a.beta.Properties.KeyEvents.List(property).PageSize(pageSize).Fields(keyEventsFields).Pages(ctx, func(r *admin.GoogleAnalyticsAdminV1betaListKeyEventsResponse) error {
		out = append(out, r.KeyEvents...)
		return nil
	})
	return out, err
}

func (a *adminAPI) listFirebaseLinks(ctx context.Context, property string) ([]*admin.GoogleAnalyticsAdminV1betaFirebaseLink, error) {
	var out []*admin.GoogleAnalyticsAdminV1betaFirebaseLink
	err := a.beta.Properties.FirebaseLinks.List(property).PageSize(pageSize).Fields(firebaseLinkFields).Pages(ctx, func(r *admin.GoogleAnalyticsAdminV1betaListFirebaseLinksResponse) error {
		out = append(out, r.FirebaseLinks...)
		return nil
	})
	return out, err
}

func (a *adminAPI) listGoogleAdsLinks(ctx context.Context, property string) ([]*admin.GoogleAnalyticsAdminV1betaGoogleAdsLink, error) {
	var out []*admin.GoogleAnalyticsAdminV1betaGoogleAdsLink
	err := a.beta.Properties.GoogleAdsLinks.List(property).PageSize(pageSize).Fields(adsLinkFields).Pages(ctx, func(r *admin.GoogleAnalyticsAdminV1betaListGoogleAdsLinksResponse) error {
		out = append(out, r.GoogleAdsLinks...)
		return nil
	})
	return out, err
}

func (a *adminAPI) listAudiences(ctx context.Context, property string) ([]*alpha.GoogleAnalyticsAdminV1alphaAudience, error) {
	var out []*alpha.GoogleAnalyticsAdminV1alphaAudience
	err := a.alpha.Properties.Audiences.List(property).PageSize(pageSize).Fields(audiencesFields).Pages(ctx, func(r *alpha.GoogleAnalyticsAdminV1alphaListAudiencesResponse) error {
		out = append(out, r.Audiences...)
		return nil
	})
	return out, err
}

func (a *adminAPI) listBigQueryLinks(ctx context.Context, property string) ([]*alpha.GoogleAnalyticsAdminV1alphaBigQueryLink, error) {
	var out []*alpha.GoogleAnalyticsAdminV1alphaBigQueryLink
	err := a.alpha.Properties.BigQueryLinks.List(property).PageSize(pageSize).Fields(bigQueryLinkFields).Pages(ctx, func(r *alpha.GoogleAnalyticsAdminV1alphaListBigQueryLinksResponse) error {
		out = append(out, r.BigqueryLinks...)
		return nil
	})
	return out, err
}
