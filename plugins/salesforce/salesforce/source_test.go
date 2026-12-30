package salesforce

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func byMRN(t *testing.T, r *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	t.Helper()
	out := map[string]pluginsdk.Asset{}
	for _, a := range r.Assets {
		out[*a.MRN] = a
	}
	return out
}

func edges(r *pluginsdk.DiscoveryResult) []string {
	var out []string
	for _, e := range r.Lineage {
		out = append(out, e.Source+" "+e.Type+" "+e.Target)
	}
	return out
}

func obj(name string) string { return "mrn://asset/table/salesforce@acme/" + strings.ToLower(name) }

func TestDiscoverObjects(t *testing.T) {
	f := newFake(t)
	res, err := f.source().Discover(context.Background(), f.config(nil))
	require.NoError(t, err)

	assets := byMRN(t, res)
	// The default standard set is filtered to what the org has; Lead is not queryable, User is not in the set, the custom setting and the hidden object are left out, and Knowledge__kav is no __c object.
	assert.ElementsMatch(t, []string{obj("Account"), obj("Case"), obj("Contact"), obj("Invoice__c"), obj("Invoice_Line__c")}, keys(assets))

	acct := assets[obj("Account")]
	assert.Equal(t, "Table", acct.Type)
	assert.Equal(t, map[string]any{
		"object_name": "Account", "label": "Account", "label_plural": "Accounts", "custom": false, "key_prefix": "001",
		"record_types": []string{"Enterprise"}, "url": f.url() + "/lightning/setup/ObjectManager/Account/Details/view",
	}, acct.Metadata)
	assert.Nil(t, acct.Description)

	var cols []map[string]any
	require.NoError(t, json.Unmarshal([]byte(assets[obj("Account")].Schema["columns"]), &cols))
	assert.Equal(t, []map[string]any{
		{"column_name": "Id", "data_type": "id", "is_nullable": false, "is_primary_key": true, "label": "Id"},
		{"column_name": "Name", "data_type": "string", "is_nullable": false, "label": "Name", "length": float64(255)},
		{"column_name": "Industry", "data_type": "picklist", "is_nullable": true, "label": "Industry", "picklist_values": []any{"Agriculture", "Banking", "Retail"}},
		{"column_name": "ParentId", "data_type": "reference", "is_nullable": true, "is_foreign_key": true, "label": "ParentId", "reference_to": []any{"Account"}, "relationship": "lookup"},
		{"column_name": "OwnerId", "data_type": "reference", "is_nullable": false, "is_foreign_key": true, "label": "OwnerId", "reference_to": []any{"User"}, "relationship": "lookup"},
	}, cols)

	require.NoError(t, json.Unmarshal([]byte(assets[obj("Invoice__c")].Schema["columns"]), &cols))
	assert.Equal(t, "The customer billed", cols[2]["description"])
	assert.Equal(t, "Subtotal__c * (1 + Tax_Rate__c)", cols[3]["formula"])
	assert.Equal(t, true, cols[4]["external_id"])
	assert.Equal(t, true, cols[4]["unique"])
	require.NoError(t, json.Unmarshal([]byte(assets[obj("Invoice_Line__c")].Schema["columns"]), &cols))
	assert.Equal(t, "master_detail", cols[1]["relationship"])

	// Self-references and references to objects outside the run make no edge; each pair is one edge however many fields link it.
	assert.ElementsMatch(t, []string{
		obj("Account") + " DEPENDS_ON " + obj("Case"),
		obj("Contact") + " DEPENDS_ON " + obj("Case"),
		obj("Account") + " DEPENDS_ON " + obj("Contact"),
		obj("Account") + " DEPENDS_ON " + obj("Invoice__c"),
		obj("Invoice__c") + " DEPENDS_ON " + obj("Invoice_Line__c"),
	}, edges(res))
	assert.Equal(t, 1, f.tokens)
}

func keys[V any](m map[string]V) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	return out
}

func TestDiscoverFilters(t *testing.T) {
	f := newFake(t)
	res, err := f.source().Discover(context.Background(), f.config(pluginsdk.RawConfig{
		"standard_objects": []any{"account", "Lead"}, "include_custom_objects": false, "include_relationships": false, "include_record_types": false,
	}))
	require.NoError(t, err)
	assets := byMRN(t, res)
	assert.Equal(t, []string{obj("Account")}, keys(assets))
	assert.NotContains(t, assets[obj("Account")].Metadata, "record_types")
	assert.Empty(t, res.Lineage)

	res, err = f.source().Discover(context.Background(), f.config(pluginsdk.RawConfig{"exclude_objects": []any{"invoice_line__c", "Case"}}))
	require.NoError(t, err)
	assert.ElementsMatch(t, []string{obj("Account"), obj("Contact"), obj("Invoice__c")}, keys(byMRN(t, res)))
}

func TestDiscoverKnowledge(t *testing.T) {
	f := newFake(t)
	f.knowledge()
	res, err := f.source().Discover(context.Background(), f.config(pluginsdk.RawConfig{"standard_objects": []any{}, "include_custom_objects": false, "include_knowledge": true}))
	require.NoError(t, err)
	assets := byMRN(t, res)
	a := assets["mrn://asset/document/salesforce@acme/"+strings.ToLower(idArticleA)]
	require.NotNil(t, a.Name)
	assert.Equal(t, "Resetting a customer password", *a.Name)
	assert.Equal(t, "How support resets a portal password", *a.Description)
	assert.Equal(t, map[string]any{
		"article_id": idArticleA, "article_number": "000001001", "url_name": "reset-password", "owner": "Dana Support",
		"data_categories": []string{"Products:Portal"}, "url": f.url() + "/lightning/r/Knowledge__kav/" + idVersionA + "/view",
		"text_closed_reason": closedReason,
	}, a.Metadata)

	b := assets["mrn://asset/document/salesforce@acme/"+strings.ToLower(idArticleB)]
	// With no summary the description is the start of the body, cut on a word.
	assert.True(t, strings.HasPrefix(*b.Description, "Refunds & credits are issued"))
	assert.True(t, strings.HasSuffix(*b.Description, "…"))
	assert.LessOrEqual(t, len(*b.Description), maxDescription+len("…"))
	assert.NotContains(t, b.Metadata, "data_categories")
	assert.NotContains(t, b.Metadata, "text_closed_reason", "the public knowledge base is for everyone")
	assert.Equal(t, []pluginsdk.Statistic{{AssetMRN: *b.MRN, MetricName: "marmot.text.open", Value: 1}}, res.Statistics)

	require.Len(t, res.Documentation, 2)
	assert.Equal(t, "Open the Contact record.", res.Documentation[0].Content, "tags and script elements are dropped")
}

func TestDiscoverKnowledgeNeedsTheObject(t *testing.T) {
	f := newFake(t)
	_, err := f.source().Discover(context.Background(), f.config(pluginsdk.RawConfig{"include_knowledge": true, "knowledge_object": "FAQ__kav"}))
	require.ErrorContains(t, err, "no FAQ__kav object")

	_, err = f.source().Discover(context.Background(), f.config(pluginsdk.RawConfig{"include_knowledge": true, "knowledge_body_field": "Body__c"}))
	require.ErrorContains(t, err, "has no field Body__c")
}

func TestDiscoverReports(t *testing.T) {
	f := newFake(t)
	f.reports()
	res, err := f.source().Discover(context.Background(), f.config(pluginsdk.RawConfig{"include_reports": true, "include_relationships": false}))
	require.NoError(t, err)
	assets := byMRN(t, res)
	rep := "mrn://asset/report/salesforce@acme/" + strings.ToLower(idReportAcc)
	inv := "mrn://asset/report/salesforce@acme/" + strings.ToLower(idReportInv)
	dash := "mrn://asset/dashboard/salesforce@acme/" + strings.ToLower(idDashboard)
	assert.Equal(t, map[string]any{
		"report_id": idReportAcc, "developer_name": "Accounts_by_industry", "folder": "Sales", "format": "Summary",
		"report_type": "AccountList", "report_type_label": "Accounts", "url": f.url() + "/lightning/r/Report/" + idReportAcc + "/view",
	}, assets[rep].Metadata)
	assert.Equal(t, "Pipeline accounts", *assets[rep].Description)
	assert.Equal(t, "Revenue", *assets[dash].Name)
	assert.ElementsMatch(t, []string{
		obj("Account") + " FEEDS " + rep,
		obj("Invoice__c") + " FEEDS " + inv,
		inv + " FEEDS " + dash,
	}, edges(res))
}

// R-PLUGIN-8: one object that cannot be described fails the run rather than sending it without columns.
func TestDiscoverFailsOnAPartialRead(t *testing.T) {
	f := newFake(t)
	f.on(http.MethodGet, apiPrefix+"/sobjects/Contact/describe/", "", 403, []any{map[string]any{"message": "insufficient access", "errorCode": "INSUFFICIENT_ACCESS"}})
	_, err := f.source().Discover(context.Background(), f.config(nil))
	require.ErrorContains(t, err, "describing Salesforce object Contact")
	assert.ErrorContains(t, err, "INSUFFICIENT_ACCESS")

	f = newFake(t)
	f.reports()
	f.on(http.MethodGet, apiPrefix+"/analytics/dashboards/"+idDashboard+"/describe", "", 500, nil)
	_, err = f.source().Discover(context.Background(), f.config(pluginsdk.RawConfig{"include_reports": true}))
	require.ErrorContains(t, err, "describing dashboard")
}

func TestSignInFlows(t *testing.T) {
	f := newFake(t)
	_, err := f.source().Discover(context.Background(), f.config(pluginsdk.RawConfig{"standard_objects": []any{"Account"}, "include_custom_objects": false}))
	require.NoError(t, err)
	tok := f.calls(http.MethodPost, tokenPath)
	require.Len(t, tok, 1)
	assert.Contains(t, tok[0].Body, "grant_type=urn%3Aietf%3Aparams%3Aoauth%3Agrant-type%3Ajwt-bearer")

	// The client credentials flow needs a My Domain address, which the fake stands in for.
	cc := pluginsdk.RawConfig{"login_url": f.url(), "client_id": testClientID, "client_secret": testSecret, "standard_objects": []any{"Account"}, "include_custom_objects": false}
	_, err = f.source().Discover(context.Background(), cc)
	require.NoError(t, err)

	cc["client_secret"] = "wrong"
	_, err = f.source().Discover(context.Background(), cc)
	require.ErrorContains(t, err, "invalid_grant")

	// A connected config carries its own token and instance and never signs in.
	before := len(f.calls(http.MethodPost, tokenPath))
	_, err = f.source().Discover(context.Background(), pluginsdk.RawConfig{"access_token": testToken, "instance_url": f.url(), "connection": "opaque", "standard_objects": []any{"Account"}, "include_custom_objects": false})
	require.NoError(t, err)
	assert.Len(t, f.calls(http.MethodPost, tokenPath), before)
}

func TestExpiredSessionSignsInAgain(t *testing.T) {
	f := newFake(t)
	f.expire = true
	_, err := f.source().Discover(context.Background(), f.config(pluginsdk.RawConfig{"standard_objects": []any{"Account"}, "include_custom_objects": false}))
	require.NoError(t, err)
	assert.Equal(t, 2, f.tokens)
}

func TestTokenResponseMustNameASalesforceInstance(t *testing.T) {
	f := newFake(t)
	s := f.source()
	s.trustedHost = ""
	// Without the test exception the fake's address is no Salesforce host, so the login URL is refused before anything is sent.
	_, err := s.Validate(f.config(nil))
	require.ErrorContains(t, err, "login_url")
}

func TestValidate(t *testing.T) {
	s := &Source{}
	key := testKeyPEM()
	ok := pluginsdk.RawConfig{"client_id": testClientID, "username": testUser, "private_key": key}
	_, err := s.Validate(ok)
	require.NoError(t, err)

	for name, tc := range map[string]struct {
		cfg  pluginsdk.RawConfig
		want string
	}{
		"no credentials":               {pluginsdk.RawConfig{}, "no Salesforce credentials"},
		"jwt without key":              {pluginsdk.RawConfig{"client_id": testClientID, "username": testUser}, "needs client_id, username and private_key"},
		"bad key":                      {pluginsdk.RawConfig{"client_id": testClientID, "username": testUser, "private_key": "nope"}, "not a PEM private key"},
		"both flows":                   {pluginsdk.RawConfig{"client_id": testClientID, "username": testUser, "private_key": key, "client_secret": "x"}, "not both"},
		"client credentials at login":  {pluginsdk.RawConfig{"client_id": testClientID, "client_secret": "x"}, "My Domain"},
		"http login":                   {pluginsdk.RawConfig{"login_url": "http://login.salesforce.com", "client_id": testClientID, "username": testUser, "private_key": key}, "login_url"},
		"foreign login":                {pluginsdk.RawConfig{"login_url": "https://login.example.com", "client_id": testClientID, "username": testUser, "private_key": key}, "login_url"},
		"lookalike login":              {pluginsdk.RawConfig{"login_url": "https://evilsalesforce.com", "client_id": testClientID, "username": testUser, "private_key": key}, "login_url"},
		"token without instance":       {pluginsdk.RawConfig{"access_token": "t"}, "set together"},
		"foreign instance":             {pluginsdk.RawConfig{"access_token": "t", "instance_url": "https://example.com"}, "instance_url"},
		"connection not exchanged":     {pluginsdk.RawConfig{"connection": "opaque"}, "connected to Salesforce"},
		"bad api version":              {pluginsdk.RawConfig{"client_id": testClientID, "username": testUser, "private_key": key, "api_version": "62"}, "api_version"},
		"bad object name":              {pluginsdk.RawConfig{"client_id": testClientID, "username": testUser, "private_key": key, "exclude_objects": []any{"Account; DROP"}}, "exclude_objects"},
		"bad knowledge object":         {pluginsdk.RawConfig{"client_id": testClientID, "username": testUser, "private_key": key, "knowledge_object": "Knowledge__c"}, "knowledge_object"},
		"bad language":                 {pluginsdk.RawConfig{"client_id": testClientID, "username": testUser, "private_key": key, "knowledge_language": "en US'"}, "knowledge_language"},
		"bad queue":                    {pluginsdk.RawConfig{"client_id": testClientID, "username": testUser, "private_key": key, "tools": map[string]any{"case_queues": []any{"005000000000001"}}}, "tools.case_queues"},
		"bad report":                   {pluginsdk.RawConfig{"client_id": testClientID, "username": testUser, "private_key": key, "tools": map[string]any{"reports": []any{"x"}}}, "tools.reports"},
		"bad count object":             {pluginsdk.RawConfig{"client_id": testClientID, "username": testUser, "private_key": key, "tools": map[string]any{"count_objects": []any{"a b"}}}, "tools.count_objects"},
		"picklist values out of range": {pluginsdk.RawConfig{"client_id": testClientID, "username": testUser, "private_key": key, "max_picklist_values": 1000}, "max_picklist_values"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := s.Validate(tc.cfg)
			require.Error(t, err)
			assert.Contains(t, err.Error(), tc.want)
		})
	}

	st, err := s.loadConfig(ok)
	require.NoError(t, err)
	assert.Equal(t, defaultLoginURL, st.LoginURL)
	assert.Equal(t, "62.0", st.APIVersion)
	assert.Equal(t, defaultStandardObjects, st.StandardObjects)
	assert.True(t, st.IncludeCustomObjects)
	assert.True(t, st.IncludeRelationships)
	assert.True(t, st.IncludeRecordTypes)
	assert.False(t, st.IncludeKnowledge)
	assert.False(t, st.IncludeReports)
	assert.Equal(t, 50, st.MaxPicklistValues)

	_, err = s.Validate(pluginsdk.RawConfig{"login_url": "https://acme--uat.sandbox.my.salesforce.com", "client_id": testClientID, "client_secret": "x"})
	require.NoError(t, err)
}

func TestNextRecordsURLStaysInTheQuery(t *testing.T) {
	f := newFake(t)
	soql := "SELECT Id, Name, DeveloperName, FolderName, Format, Description FROM Report ORDER BY Id"
	f.on(http.MethodGet, apiPrefix+"/query/", soql, 200, map[string]any{"totalSize": 3, "done": false, "nextRecordsUrl": apiPrefix + "/query/01gFAKE-2000",
		"records": []any{map[string]any{"Id": idReportAcc, "Name": "A"}}})
	f.on(http.MethodGet, apiPrefix+"/query/01gFAKE-2000", "", 200, map[string]any{"totalSize": 3, "done": true, "records": []any{map[string]any{"Id": idReportInv, "Name": "B"}}})
	st, err := f.source().loadConfig(f.config(nil))
	require.NoError(t, err)
	c, _ := f.source().newAPIClient(context.Background(), st, "test")
	rows, err := queryAll[reportRecord](context.Background(), c, soql)
	require.NoError(t, err)
	assert.Len(t, rows, 2)

	f.on(http.MethodGet, apiPrefix+"/query/", soql, 200, map[string]any{"totalSize": 3, "done": false, "nextRecordsUrl": "https://evil.example.com" + apiPrefix + "/query/01gFAKE-2000", "records": []any{}})
	_, err = queryAll[reportRecord](context.Background(), c, soql)
	require.ErrorContains(t, err, "points outside the query")
	f.on(http.MethodGet, apiPrefix+"/query/", soql, 200, map[string]any{"totalSize": 3, "done": false, "nextRecordsUrl": apiPrefix + "/sobjects/User", "records": []any{}})
	_, err = queryAll[reportRecord](context.Background(), c, soql)
	require.ErrorContains(t, err, "points outside the query")
}
