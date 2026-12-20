package azuredatafactory

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// The fake answers the Entra ID token endpoint and the Azure Resource Manager routes the plugin calls, in the shapes of the Microsoft.DataFactory 2018-06-01 REST API and its examples.

const (
	testTenant   = "0b7a3c5e-1111-4222-8333-944455556666"
	testClient   = "6f1d2e3c-aaaa-4bbb-8ccc-ddddeeeeffff"
	testSecret   = "s3cr3t-value"
	testToken    = "eyJ.fake.token"
	testSub      = "12345678-1234-1234-1234-123456789012"
	testRG       = "rg-data"
	testFactory  = "sales-adf"
	testRun      = "2f7fdb90-5df1-4b8e-ac2f-064cfa58202b"
	testChildRun = "16ac5348-ff82-4f95-a80d-638c1d47b721"
)

var factoryBase = "/subscriptions/" + testSub + "/resourceGroups/" + testRG + "/providers/Microsoft.DataFactory/factories/" + testFactory

type fake struct {
	t   *testing.T
	srv *httptest.Server

	mu           sync.Mutex
	requests     []string
	bodies       map[string][]string
	agents       []string
	tokenCalls   int
	throttleOnce bool
	failPath     string
	// paged splits the subscription's factory list over two pages.
	paged bool
	// nextLinkHost replaces the second page's host, to check a link off Azure Resource Manager is refused.
	nextLinkHost string

	pipelineEtag string
	run          pipelineRun
	runs         []pipelineRun
	activities   string
	triggerState string
	triggerEtag  string
	createRuns   []map[string]any
	cancels      []string
	triggerCalls []string
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, bodies: map[string][]string{}, pipelineEtag: "0a006cd4-0000", triggerState: triggerStarted, triggerEtag: "0a008ed4-0000"}
	f.run = pipelineRun{RunID: testRun, PipelineName: "load_orders", Status: runStatusRunning, RunStart: "2026-12-20T08:00:00.000Z", Parameters: map[string]string{"api_key": "hunter2"}}
	f.activities = activityRunsFixture
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) source() *Source {
	return &Source{loginBase: f.srv.URL + "/login", apiBase: f.srv.URL, watchInterval: 5 * time.Millisecond}
}

func secretConfig(extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"tenant_id": testTenant, "client_id": testClient, "client_secret": testSecret, "subscription_id": testSub}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body) //nolint:gosec // G705: a test fake writing its own fixtures
}

func armList(items string) string { return `{"value":` + items + `}` }

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r.Method+" "+r.URL.Path)
	body, _ := io.ReadAll(r.Body)
	f.bodies[r.Method+" "+r.URL.Path] = append(f.bodies[r.Method+" "+r.URL.Path], string(body))
	if r.URL.Path == "/login/"+testTenant+"/oauth2/v2.0/token" {
		f.tokenCalls++
		form, _ := url.ParseQuery(string(body))
		if form.Get("client_secret") != testSecret || form.Get("client_id") != testClient || form.Get("grant_type") != "client_credentials" || form.Get("scope") != armScope {
			writeJSON(w, 401, `{"error":"invalid_client","error_description":"AADSTS7000215: Invalid client secret provided. secret=`+form.Get("client_secret")+`"}`)
			return
		}
		writeJSON(w, 200, `{"token_type":"Bearer","expires_in":3599,"access_token":"`+testToken+`"}`)
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		writeJSON(w, 401, `{"error":{"code":"InvalidAuthenticationToken","message":"The access token is invalid."}}`)
		return
	}
	if r.URL.Query().Get("api-version") != apiVersion {
		writeJSON(w, 400, `{"error":{"code":"InvalidApiVersionParameter","message":"The api-version is invalid."}}`)
		return
	}
	f.agents = append(f.agents, r.Header.Get("User-Agent"))
	if f.throttleOnce {
		f.throttleOnce = false
		w.Header().Set("Retry-After", "0")
		writeJSON(w, 429, `{"error":{"code":"TooManyRequests","message":"slow down"}}`)
		return
	}
	if f.failPath != "" && r.URL.Path == f.failPath {
		writeJSON(w, 403, `{"error":{"code":"AuthorizationFailed","message":"The client does not have authorization to perform action."}}`)
		return
	}

	p := r.URL.Path
	switch {
	case p == "/subscriptions/"+testSub+"/providers/Microsoft.DataFactory/factories":
		if f.paged && r.URL.Query().Get("page") == "" {
			host := f.srv.URL
			if f.nextLinkHost != "" {
				host = f.nextLinkHost
			}
			writeJSON(w, 200, `{"value":[],"nextLink":"`+host+`/subscriptions/`+testSub+`/providers/Microsoft.DataFactory/factories?api-version=`+apiVersion+`&page=2"}`)
			return
		}
		writeJSON(w, 200, armList(`[`+factoryFixture+`]`))
	case p == "/subscriptions/"+testSub+"/resourceGroups/"+testRG+"/providers/Microsoft.DataFactory/factories":
		writeJSON(w, 200, armList(`[`+factoryFixture+`]`))
	case p == factoryBase+"/pipelines":
		writeJSON(w, 200, armList(pipelinesFixture))
	case p == factoryBase+"/datasets":
		writeJSON(w, 200, armList(datasetsFixture))
	case p == factoryBase+"/linkedservices":
		writeJSON(w, 200, armList(linkedServicesFixture))
	case p == factoryBase+"/dataflows":
		writeJSON(w, 200, armList(dataFlowsFixture))
	case p == factoryBase+"/triggers":
		writeJSON(w, 200, armList(triggersFixture))
	case p == factoryBase+"/pipelines/load_orders" && r.Method == http.MethodGet:
		writeJSON(w, 200, `{"name":"load_orders","etag":"`+f.pipelineEtag+`","properties":{"activities":[],"parameters":{"run_date":{"type":"String"},"batch_size":{"type":"Int","defaultValue":1000},"ratio":{"type":"Float","defaultValue":0.5},"full":{"type":"Bool","defaultValue":false},"regions":{"type":"Array","defaultValue":[]},"options":{"type":"Object","defaultValue":{}},"api_key":{"type":"SecureString","defaultValue":"x"}}}}`)
	case p == factoryBase+"/pipelines/load_orders/createRun" && r.Method == http.MethodPost:
		var params map[string]any
		_ = json.Unmarshal(body, &params)
		f.createRuns = append(f.createRuns, params)
		writeJSON(w, 200, `{"runId":"`+testChildRun+`"}`)
	case strings.HasPrefix(p, factoryBase+"/pipelines/") && r.Method == http.MethodGet:
		writeJSON(w, 404, `{"error":{"code":"ResourceNotFound","message":"pipeline not found"}}`)
	case p == factoryBase+"/pipelineruns/"+testRun && r.Method == http.MethodGet:
		raw, _ := json.Marshal(f.run)
		writeJSON(w, 200, string(raw))
	case p == factoryBase+"/pipelineruns/"+testRun+"/cancel" && r.Method == http.MethodPost:
		f.cancels = append(f.cancels, "isRecursive="+r.URL.Query().Get("isRecursive"))
		writeJSON(w, 200, ``)
	case p == factoryBase+"/pipelineruns/"+testRun+"/queryActivityruns" && r.Method == http.MethodPost:
		writeJSON(w, 200, f.activities)
	case p == factoryBase+"/queryPipelineRuns" && r.Method == http.MethodPost:
		raw, _ := json.Marshal(map[string]any{"value": f.runs})
		writeJSON(w, 200, string(raw))
	case p == factoryBase+"/triggers/daily" && r.Method == http.MethodGet:
		writeJSON(w, 200, `{"name":"daily","etag":"`+f.triggerEtag+`","properties":{"type":"ScheduleTrigger","runtimeState":"`+f.triggerState+`"}}`)
	case (p == factoryBase+"/triggers/daily/start" || p == factoryBase+"/triggers/daily/stop") && r.Method == http.MethodPost:
		f.triggerCalls = append(f.triggerCalls, p[strings.LastIndex(p, "/")+1:])
		writeJSON(w, 200, ``)
	default:
		writeJSON(w, 404, `{"error":{"code":"NotFound","message":"no route `+r.Method+` `+p+`"}}`)
	}
}

const factoryFixture = `{
  "name": "sales-adf",
  "id": "/subscriptions/12345678-1234-1234-1234-123456789012/resourceGroups/rg-data/providers/Microsoft.DataFactory/factories/sales-adf",
  "type": "Microsoft.DataFactory/factories",
  "eTag": "\"00004004-0000-0000-0000-5b28979e0000\"",
  "location": "westeurope",
  "properties": {
    "createTime": "2026-01-04T08:00:00.0041314Z",
    "provisioningState": "Succeeded",
    "version": "2018-06-01",
    "repoConfiguration": {"type": "FactoryGitHubConfiguration", "accountName": "example-org", "repositoryName": "adf", "collaborationBranch": "main", "rootFolder": "/", "lastCommitId": "abc123"}
  },
  "tags": {"team": "data"}
}`

const linkedServicesFixture = `[
  {"name": "ls_sql", "properties": {"type": "AzureSqlDatabase", "typeProperties": {"server": "sales-sql.database.windows.net", "database": "sales", "authenticationType": "SystemAssignedManagedIdentity", "password": {"type": "AzureKeyVaultSecret", "store": {"referenceName": "kv", "type": "LinkedServiceReference"}, "secretName": "sql-password"}}, "connectVia": {"referenceName": "AutoResolveIntegrationRuntime", "type": "IntegrationRuntimeReference"}}},
  {"name": "ls_blob", "properties": {"type": "AzureBlobStorage", "typeProperties": {"serviceEndpoint": "https://saleslanding.blob.core.windows.net/", "accountKind": "StorageV2", "sasToken": {"type": "SecureString", "value": "**********"}}}},
  {"name": "ls_snowflake", "properties": {"type": "SnowflakeV2", "typeProperties": {"accountIdentifier": "xy12345.west-europe.azure", "database": "ANALYTICS", "warehouse": "TRANSFORM_WH", "user": "adf", "password": {"type": "SecureString", "value": "**********"}}}},
  {"name": "ls_legacy_sql", "properties": {"type": "SqlServer", "description": "On-premises warehouse", "typeProperties": {"connectionString": "Data Source=tcp:dw01.corp.example.com,1444;Initial Catalog=dw;Integrated Security=False;User ID=adf;Password=Secr3t"}}},
  {"name": "ls_rest", "properties": {"type": "RestService", "typeProperties": {"url": "https://api.example.com/v1", "authenticationType": "Anonymous"}}}
]`

const datasetsFixture = `[
  {"name": "ds_orders_sql", "properties": {"type": "AzureSqlTable", "description": "Orders in Azure SQL", "linkedServiceName": {"referenceName": "ls_sql", "type": "LinkedServiceReference"}, "typeProperties": {"schema": "dbo", "table": "orders"}, "schema": [{"name": "order_id", "type": "int"}, {"name": "amount", "type": "decimal", "precision": 18, "scale": 2}], "folder": {"name": "sql"}}},
  {"name": "ds_orders_csv", "properties": {"type": "DelimitedText", "linkedServiceName": {"referenceName": "ls_blob", "type": "LinkedServiceReference"}, "typeProperties": {"location": {"type": "AzureBlobStorageLocation", "container": "landing", "folderPath": "orders", "fileName": "orders.csv"}, "columnDelimiter": ","}}},
  {"name": "ds_orders_sf", "properties": {"type": "SnowflakeV2Table", "linkedServiceName": {"referenceName": "ls_snowflake", "type": "LinkedServiceReference"}, "typeProperties": {"schema": "RAW", "table": "ORDERS"}}},
  {"name": "ds_export", "properties": {"type": "Parquet", "linkedServiceName": {"referenceName": "ls_blob", "type": "LinkedServiceReference"}, "parameters": {"container": {"type": "String", "defaultValue": "exports"}, "file": {"type": "String"}}, "typeProperties": {"location": {"type": "AzureBlobStorageLocation", "container": {"value": "@dataset().container", "type": "Expression"}, "fileName": {"value": "@dataset().file", "type": "Expression"}}}}},
  {"name": "ds_dw_orders", "properties": {"type": "SqlServerTable", "linkedServiceName": {"referenceName": "ls_legacy_sql", "type": "LinkedServiceReference"}, "typeProperties": {"tableName": "[mart].[orders]"}}},
  {"name": "ds_api", "properties": {"type": "RestResource", "linkedServiceName": {"referenceName": "ls_rest", "type": "LinkedServiceReference"}, "typeProperties": {"relativeUrl": "/orders"}}}
]`

const pipelinesFixture = `[
  {"name": "load_orders", "properties": {
    "description": "Loads orders into the warehouse",
    "parameters": {"run_date": {"type": "String"}, "batch_size": {"type": "Int", "defaultValue": 1000}},
    "folder": {"name": "ingest"},
    "concurrency": 1,
    "annotations": ["finance"],
    "activities": [
      {"name": "CopyToLanding", "type": "Copy", "inputs": [{"referenceName": "ds_orders_sql", "type": "DatasetReference"}], "outputs": [{"referenceName": "ds_orders_csv", "type": "DatasetReference"}], "typeProperties": {"source": {"type": "AzureSqlSource"}, "sink": {"type": "DelimitedTextSink"}}},
      {"name": "PerRegion", "type": "ForEach", "typeProperties": {"items": {"value": "@pipeline().parameters.regions", "type": "Expression"}, "activities": [
        {"name": "CopyToSnowflake", "type": "Copy", "inputs": [{"referenceName": "ds_orders_csv", "type": "DatasetReference"}], "outputs": [{"referenceName": "ds_orders_sf", "type": "DatasetReference"}], "typeProperties": {"source": {"type": "DelimitedTextSource"}, "sink": {"type": "SnowflakeV2Sink"}}},
        {"name": "Check", "type": "IfCondition", "typeProperties": {"expression": {"value": "@true", "type": "Expression"}, "ifTrueActivities": [{"name": "LookupApi", "type": "Lookup", "typeProperties": {"source": {"type": "RestSource"}, "dataset": {"referenceName": "ds_api", "type": "DatasetReference"}}}]}}
      ]}},
      {"name": "OldCopy", "type": "Copy", "state": "Inactive", "onInactiveMarkAs": "Succeeded", "inputs": [{"referenceName": "ds_dw_orders", "type": "DatasetReference"}], "outputs": [{"referenceName": "ds_orders_csv", "type": "DatasetReference"}], "typeProperties": {}},
      {"name": "Dedupe", "type": "ExecuteDataFlow", "typeProperties": {"dataFlow": {"referenceName": "df_customers", "type": "DataFlowReference"}}},
      {"name": "Export", "type": "ExecutePipeline", "typeProperties": {"pipeline": {"referenceName": "EXPORT_ORDERS", "type": "PipelineReference"}, "waitOnCompletion": true}}
    ]}},
  {"name": "export_orders", "properties": {
    "activities": [
      {"name": "CopyOut", "type": "Copy", "inputs": [{"referenceName": "ds_orders_sf", "type": "DatasetReference"}], "outputs": [{"referenceName": "ds_export", "type": "DatasetReference", "parameters": {"container": "curated", "file": {"value": "@utcNow()", "type": "Expression"}}}], "typeProperties": {}},
      {"name": "CopyDefault", "type": "Copy", "inputs": [{"referenceName": "ds_dw_orders", "type": "DatasetReference"}], "outputs": [{"referenceName": "ds_export", "type": "DatasetReference"}], "typeProperties": {}}
    ]}}
]`

const dataFlowsFixture = `[
  {"name": "df_customers", "properties": {"type": "MappingDataFlow", "description": "Deduplicates customers", "typeProperties": {
    "sources": [{"name": "fromSql", "dataset": {"referenceName": "ds_orders_sql", "type": "DatasetReference"}}],
    "sinks": [{"name": "toDw", "dataset": {"referenceName": "ds_dw_orders", "type": "DatasetReference"}}, {"name": "inline", "linkedService": {"referenceName": "ls_blob", "type": "LinkedServiceReference"}}],
    "transformations": [{"name": "dedupe"}],
    "scriptLines": ["source(allowSchemaDrift: true) ~> fromSql", "fromSql aggregate(groupBy(order_id)) ~> dedupe", "dedupe sink() ~> toDw"]
  }}}
]`

const triggersFixture = `[
  {"name": "daily", "properties": {"type": "ScheduleTrigger", "description": "Every morning", "runtimeState": "Started", "pipelines": [{"pipelineReference": {"referenceName": "load_orders", "type": "PipelineReference"}, "parameters": {"run_date": "@trigger().scheduledTime"}}], "typeProperties": {"recurrence": {"frequency": "Day", "interval": 1, "startTime": "2026-01-01T06:00:00Z", "timeZone": "UTC"}}}},
  {"name": "hourly_window", "properties": {"type": "TumblingWindowTrigger", "runtimeState": "Stopped", "pipeline": {"pipelineReference": {"referenceName": "export_orders", "type": "PipelineReference"}}, "typeProperties": {"frequency": "Hour", "interval": 1, "startTime": "2026-01-01T00:00:00Z", "maxConcurrency": 1}}}
]`

const activityRunsFixture = `{"value": [
  {"activityName": "CopyToLanding", "activityType": "Copy", "activityRunId": "f30c5514-fb85-43ed-9fa4-768d42e58680", "pipelineName": "load_orders", "pipelineRunId": "2f7fdb90-5df1-4b8e-ac2f-064cfa58202b", "status": "Succeeded", "activityRunStart": "2026-12-20T08:00:05Z", "activityRunEnd": "2026-12-20T08:01:05Z", "durationInMs": 60000, "input": {"source": {"sqlReaderQuery": "select * from orders", "password": "leaked"}}, "output": {"rowsRead": 10}, "error": {"errorCode": "", "failureType": "", "message": "", "target": "CopyToLanding"}},
  {"activityName": "CopyToSnowflake", "activityType": "Copy", "activityRunId": "a96678c8-7167-4f00-b629-afccfbad4e51", "status": "Failed", "activityRunStart": "2026-12-20T08:01:06Z", "activityRunEnd": "2026-12-20T08:01:30Z", "durationInMs": 24000, "error": {"errorCode": "2200", "failureType": "UserError", "message": "Snowflake rejected the load", "target": "CopyToSnowflake"}}
]}`
