package powerbi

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

// The fake answers the Entra ID token endpoint and the Power BI REST routes the plugin calls, in the shapes Microsoft's REST reference documents.

const (
	testTenant   = "0b7a3c5e-1111-4222-8333-944455556666"
	testClient   = "6f1d2e3c-aaaa-4bbb-8ccc-ddddeeeeffff"
	testSecret   = "s3cr3t-value"
	testToken    = "eyJ.fake.token"
	testWS       = "d507422c-8d6d-4361-ac7a-30074a8cd0a1"
	testDataset  = "e7e8a355-e77b-4418-a7b8-ae5972fdaa03"
	testScanID   = "e7d03602-4873-4760-b37e-1563ef5358e3"
	testRefresh  = "9399bb89-25d1-44f8-8576-136d7e9014b1"
	testDataflow = "a842dbb1-32ca-46b0-9648-498b2c2d5e38"
)

type fake struct {
	t   *testing.T
	srv *httptest.Server

	mu           sync.Mutex
	requests     []string
	auths        []string
	agents       []string
	tokenCalls   int
	scanBodies   []map[string]any
	statuses     []string // scan statuses to answer in turn; the last one repeats
	scanResult   string
	workspaces   []string
	throttleOnce bool
	history      []refresh
	schedule     schedule
	refreshCalls int
	cancelled    []string
	patches      []map[string]any
	datasets     []watchedDataset
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, statuses: []string{"Running", "Succeeded"}, scanResult: scanFixture, workspaces: []string{testWS}}
	f.schedule = schedule{Days: []string{"Monday"}, Times: []string{"07:00"}, Enabled: true, LocalTimeZoneID: "UTC", NotifyOption: "NoNotification"}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) source() *Source {
	return &Source{loginBase: f.srv.URL + "/login", apiBase: f.srv.URL + "/v1.0/myorg", pollInterval: time.Millisecond, watchInterval: 5 * time.Millisecond}
}

func secretConfig(extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"tenant_id": testTenant, "client_id": testClient, "client_secret": testSecret}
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

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
	if r.URL.Path == "/login/"+testTenant+"/oauth2/v2.0/token" {
		f.tokenCalls++
		_ = r.ParseForm()
		if r.PostForm.Get("client_secret") != testSecret || r.PostForm.Get("client_id") != testClient ||
			r.PostForm.Get("grant_type") != "client_credentials" || r.PostForm.Get("scope") != powerBIScope {
			writeJSON(w, 401, `{"error":"invalid_client","error_description":"AADSTS7000215: Invalid client secret provided. secret=`+r.PostForm.Get("client_secret")+`"}`)
			return
		}
		writeJSON(w, 200, `{"token_type":"Bearer","expires_in":3599,"access_token":"`+testToken+`"}`)
		return
	}
	f.auths = append(f.auths, r.Header.Get("Authorization"))
	f.agents = append(f.agents, r.Header.Get("User-Agent"))
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		writeJSON(w, 403, `{"error":{"code":"PowerBINotAuthorizedException","message":"not authorised"}}`)
		return
	}
	api := strings.TrimPrefix(r.URL.Path, "/v1.0/myorg")
	ds := "/groups/" + testWS + "/datasets/" + testDataset
	switch {
	case r.Method == "GET" && api == "/admin/workspaces/modified":
		ids := make([]string, 0, len(f.workspaces))
		for _, id := range f.workspaces {
			ids = append(ids, `{"id":"`+id+`"}`)
		}
		writeJSON(w, 200, "["+strings.Join(ids, ",")+"]")
	case r.Method == "POST" && api == "/admin/workspaces/getInfo":
		if f.throttleOnce {
			f.throttleOnce = false
			w.Header().Set("Retry-After", "0")
			writeJSON(w, 429, `{"error":{"code":"TooManyRequests","message":"slow down"}}`)
			return
		}
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.scanBodies = append(f.scanBodies, body)
		writeJSON(w, 202, `{"id":"`+testScanID+`","createdDateTime":"2020-06-15T16:46:28.0487687Z","status":"NotStarted"}`)
	case r.Method == "GET" && api == "/admin/workspaces/scanStatus/"+testScanID:
		st := f.statuses[0]
		if len(f.statuses) > 1 {
			f.statuses = f.statuses[1:]
		}
		body := `{"id":"` + testScanID + `","createdDateTime":"2020-06-15T16:46:28.0487687Z","status":"` + st + `"`
		if st == "Failed" {
			body += `,"error":{"code":"ScanFailed","message":"the scan could not finish"}`
		}
		writeJSON(w, 200, body+"}")
	case r.Method == "GET" && api == "/admin/workspaces/scanResult/"+testScanID:
		writeJSON(w, 200, f.scanResult)
	case r.Method == "GET" && api == ds+"/refreshes":
		top := r.URL.Query().Get("$top")
		raw, _ := json.Marshal(map[string]any{"value": f.history})
		_ = top
		writeJSON(w, 200, string(raw))
	case r.Method == "POST" && api == ds+"/refreshes":
		f.refreshCalls++
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body["notifyOption"] != "NoNotification" {
			writeJSON(w, 400, `{"error":{"code":"InvalidRequest","message":"notifyOption"}}`)
			return
		}
		w.Header().Set("x-ms-request-id", "87f31ef7-1e3a-4006-9b0b-191693e79e9e")
		w.Header().Set("Location", f.srv.URL+"/v1.0/myorg"+ds+"/refreshes/87f31ef7-1e3a-4006-9b0b-191693e79e9e")
		w.WriteHeader(202)
	case r.Method == "DELETE" && strings.HasPrefix(api, ds+"/refreshes/"):
		f.cancelled = append(f.cancelled, strings.TrimPrefix(api, ds+"/refreshes/"))
		w.WriteHeader(200)
	case r.Method == "GET" && api == ds+"/refreshSchedule":
		raw, _ := json.Marshal(f.schedule)
		writeJSON(w, 200, string(raw))
	case r.Method == "PATCH" && api == ds+"/refreshSchedule":
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.patches = append(f.patches, body)
		if v, ok := body["value"].(map[string]any); ok {
			if e, ok := v["enabled"].(bool); ok {
				f.schedule.Enabled = e
			}
		}
		w.WriteHeader(200)
	case r.Method == "GET" && api == "/groups/"+testWS+"/datasets":
		raw, _ := json.Marshal(map[string]any{"value": f.datasets})
		writeJSON(w, 200, string(raw))
	default:
		writeJSON(w, 404, `{"error":{"code":"NotFound","message":"no route `+url.PathEscape(api)+`"}}`)
	}
}

// scanFixture is one workspace with a semantic model whose tables read SQL Server (through a shared expression, as the reference's sample does), Snowflake and Databricks, an auto date table, a report on the model, a dashboard with a tile of the report and a tile of the model alone, a dataflow feeding the model from a SQL Server database, a datamart and a Lakehouse array as a Fabric scan returns it.
const scanFixture = `{
  "workspaces": [{
    "id": "` + testWS + `", "name": "Sales", "type": "Workspace", "state": "Active",
    "isOnDedicatedCapacity": true, "capacityId": "0f084df7-c13d-451b-af5f-ed0c466403b2", "defaultDatasetStorageFormat": "Small",
    "reports": [{
      "id": "c6d072d1-ed20-4b60-8329-16c4b934203b", "name": "Revenue report", "datasetId": "` + testDataset + `",
      "createdDateTime": "2020-06-16T08:22:49.14", "modifiedDateTime": "2020-06-16T08:22:49.14", "modifiedBy": "john@contoso.com",
      "reportType": "PowerBIReport", "endorsementDetails": {"endorsement": "Certified", "certifiedBy": "john@contoso.com"},
      "sensitivityLabel": {"labelId": "85b38049-4259-43a2-8feb-244e222d96c0"}
    }],
    "dashboards": [{
      "id": "80814ece-9302-49e3-b6bc-bad2f7a86c1a", "displayName": "Revenue dashboard", "isReadOnly": false,
      "tiles": [
        {"id": "e687cc21-5b32-48f5-8c5e-4b844f190579", "title": "Revenue", "reportId": "c6d072d1-ed20-4b60-8329-16c4b934203b", "datasetId": "` + testDataset + `"},
        {"id": "f687cc21-5b32-48f5-8c5e-4b844f190579", "title": "Q&A", "datasetId": "` + testDataset + `"}
      ]
    }],
    "datasets": [{
      "id": "` + testDataset + `", "name": "Revenue", "configuredBy": "john@contoso.com", "targetStorageMode": "Abf",
      "createdDate": "2020-06-10T10:00:00.000Z",
      "tables": [
        {"name": "DW_Revenues", "isHidden": false, "description": "My table",
         "columns": [{"name": "Amount", "dataType": "Double", "isHidden": false, "formatString": "0.00"}, {"name": "RowNumber-2662979B", "dataType": "Int64", "isHidden": true}],
         "measures": [{"name": "Total", "expression": "SUM(DW_Revenues[Amount])", "description": "Total revenue", "isHidden": false}],
         "source": [{"expression": "let\n    Source = Revenues,\n    Param = RevenuesParam\nin\n    Source"}]},
        {"name": "Customers", "isHidden": false,
         "columns": [{"name": "ID", "dataType": "String"}],
         "source": [{"expression": "let\n    Source = Snowflake.Databases(\"xy12345.snowflakecomputing.com\",\"COMPUTE_WH\"),\n    SALES_Database = Source{[Name=\"SALES\",Kind=\"Database\"]}[Data],\n    PUBLIC_Schema = SALES_Database{[Name=\"PUBLIC\",Kind=\"Schema\"]}[Data],\n    CUSTOMERS_Table = PUBLIC_Schema{[Name=\"CUSTOMERS\",Kind=\"Table\"]}[Data]\nin\n    CUSTOMERS_Table"}]},
        {"name": "Orders",
         "columns": [{"name": "order_id", "dataType": "Int64"}],
         "source": [{"expression": "let\n    Source = Databricks.Catalogs(\"adb-1.azuredatabricks.net\", \"/sql/1.0/warehouses/abc\", [Catalog=null, Database=null]),\n    main_Database = Source{[Name=\"main\",Kind=\"Database\"]}[Data],\n    sales_Schema = main_Database{[Name=\"sales\",Kind=\"Schema\"]}[Data],\n    orders_Table = sales_Schema{[Name=\"orders\",Kind=\"Table\"]}[Data]\nin\n    orders_Table"}]},
        {"name": "LocalDateTable_0b6f3a", "isHidden": true, "columns": [{"name": "Date", "dataType": "DateTime"}]}
      ],
      "expressions": [
        {"name": "Revenues", "expression": "let\n    Source = Sql.Database(\"sqlserver.database.windows.net\", \"DB\"),\n    RevenuesTable = Source{[Schema=\"DB_SCHEMA\",Item=\"DB_SCHEMA_ITEM\"]}[Data]\nin\n    RevenuesTable"},
        {"name": "RevenuesParam", "expression": "\"revenues param value\" meta [IsParameterQuery=true, Type=\"Text\", IsParameterQueryRequired=true]"}
      ],
      "upstreamDataflows": [{"targetDataflowId": "` + testDataflow + `", "groupId": "` + testWS + `"}],
      "datasourceUsages": [{"datasourceInstanceId": "c79ad907-df19-43fe-a0f7-d9f365d67070"}]
    }],
    "dataflows": [{
      "objectId": "` + testDataflow + `", "name": "Azure SQL", "description": "Azure SQL dataflow", "configuredBy": "john@contoso.com",
      "modifiedBy": "john@contoso.com", "modifiedDateTime": "2020-06-16T08:27:47.783Z",
      "datasourceUsages": [{"datasourceInstanceId": "c79ad907-df19-43fe-a0f7-d9f365d67070"}]
    }],
    "datamarts": [{
      "id": "9df8d63c-db5b-44c3-a8e3-9f8c8ec1eec2", "name": "MyDatamart", "description": "SQL datamart", "type": "Sql",
      "UpstreamDataflows": [{"targetDataflowId": "` + testDataflow + `", "groupId": "` + testWS + `"}]
    }],
    "Lakehouse": [{"id": "1a2b3c4d-0000-4000-8000-000000000001", "name": "lake", "description": "Raw files", "state": "Active"}],
    "users": [{"displayName": "John Nick", "identifier": "john@contoso.com", "principalType": "User"}]
  }],
  "datasourceInstances": [{
    "datasourceType": "Sql", "connectionDetails": {"server": "sqlserver.database.windows.net", "database": "DB"},
    "datasourceId": "c79ad907-df19-43fe-a0f7-d9f365d67070", "gatewayId": "e820592e-f8cf-4a6f-b1ed-566799d29565"
  }]
}`
