package fabric

import (
	"encoding/base64"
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

// The fake answers the Entra ID token endpoint and the Fabric REST routes the plugin calls, in the shapes of the published Fabric REST API specs (microsoft/fabric-rest-api-specs).

const (
	testTenant = "0b7a3c5e-1111-4222-8333-944455556666"
	testClient = "6f1d2e3c-aaaa-4bbb-8ccc-ddddeeeeffff"
	testSecret = "s3cr3t-value"
	testToken  = "eyJ.fake.token"

	testWS       = "11111111-1111-4111-8111-000000000001"
	testLake     = "22222222-2222-4222-8222-000000000001"
	testLakeSQL  = "22222222-2222-4222-8222-000000000002"
	testWH       = "22222222-2222-4222-8222-000000000003"
	testNotebook = "22222222-2222-4222-8222-000000000004"
	testPipeline = "22222222-2222-4222-8222-000000000005"
	testSJD      = "22222222-2222-4222-8222-000000000006"
	testEH       = "22222222-2222-4222-8222-000000000007"
	testKQL      = "22222222-2222-4222-8222-000000000008"
	testES       = "22222222-2222-4222-8222-000000000009"
	testMirror   = "22222222-2222-4222-8222-00000000000a"
	testMirSQL   = "22222222-2222-4222-8222-00000000000b"
	testEnv      = "22222222-2222-4222-8222-00000000000c"
	testModel    = "22222222-2222-4222-8222-00000000000d"
	testOp       = "33333333-3333-4333-8333-000000000001"
	testJob      = "44444444-4444-4444-8444-000000000001"
	testNewJob   = "44444444-4444-4444-8444-000000000009"
)

type fake struct {
	t   *testing.T
	srv *httptest.Server

	mu           sync.Mutex
	requests     []string
	agents       []string
	tokenCalls   int
	throttleOnce bool
	opPolls      int
	failTables   bool
	jobs         []jobInstance
	runs         []recordedRun
	cancelled    []string
	refreshed    []string
}

type recordedRun struct {
	Path string
	Body map[string]any
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) source() *Source {
	return &Source{loginBase: f.srv.URL + "/login", apiBase: f.srv.URL + "/v1", pollInterval: time.Millisecond, watchInterval: 5 * time.Millisecond}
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

func b64(s string) string { return base64.StdEncoding.EncodeToString([]byte(s)) }

func definitionBody(path, content string) string {
	return `{"definition":{"parts":[{"path":"` + path + `","payload":"` + b64(content) + `","payloadType":"InlineBase64"},{"path":".platform","payload":"` + b64("{}") + `","payloadType":"InlineBase64"}]}}`
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r.Method+" "+r.URL.Path+"?"+r.URL.RawQuery)
	if r.URL.Path == "/login/"+testTenant+"/oauth2/v2.0/token" {
		f.tokenCalls++
		_ = r.ParseForm()
		if r.PostForm.Get("client_secret") != testSecret || r.PostForm.Get("client_id") != testClient ||
			r.PostForm.Get("grant_type") != "client_credentials" || r.PostForm.Get("scope") != fabricScope {
			writeJSON(w, 401, `{"error":"invalid_client","error_description":"AADSTS7000215: Invalid client secret provided. secret=`+r.PostForm.Get("client_secret")+`"}`)
			return
		}
		writeJSON(w, 200, `{"token_type":"Bearer","expires_in":3599,"access_token":"`+testToken+`"}`)
		return
	}
	f.agents = append(f.agents, r.Header.Get("User-Agent"))
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		writeJSON(w, 401, `{"errorCode":"TokenExpired","message":"Access token has expired"}`)
		return
	}
	api := strings.TrimPrefix(r.URL.Path, "/v1")
	ws := "/workspaces/" + testWS
	q := r.URL.Query()
	switch {
	case r.Method == "GET" && api == "/workspaces":
		if q.Get("continuationToken") == "" {
			writeJSON(w, 200, `{"value":[{"id":"`+testWS+`","displayName":"Data engineering","description":"Lake and pipelines","type":"Workspace","capacityId":"55555555-5555-4555-8555-000000000001","capacityRegion":"West Europe"}],"continuationToken":"page2","continuationUri":"https://elsewhere.example.com/v1/workspaces?continuationToken=page2"}`)
			return
		}
		writeJSON(w, 200, `{"value":[]}`)
	case r.Method == "GET" && api == ws:
		writeJSON(w, 200, `{"id":"`+testWS+`","displayName":"Data engineering","description":"Lake and pipelines","type":"Workspace","capacityId":"55555555-5555-4555-8555-000000000001","capacityRegion":"West Europe"}`)
	case r.Method == "GET" && api == ws+"/items":
		if f.throttleOnce {
			f.throttleOnce = false
			w.Header().Set("Retry-After", "0")
			writeJSON(w, 429, `{"errorCode":"RequestBlocked","message":"slow down"}`)
			return
		}
		writeJSON(w, 200, itemsFixture)
	case r.Method == "GET" && api == ws+"/lakehouses":
		writeJSON(w, 200, `{"value":[{"id":"`+testLake+`","displayName":"sales_lake","type":"Lakehouse","workspaceId":"`+testWS+`","properties":{"oneLakeTablesPath":"https://onelake.dfs.fabric.microsoft.com/`+testWS+`/`+testLake+`/Tables","oneLakeFilesPath":"https://onelake.dfs.fabric.microsoft.com/`+testWS+`/`+testLake+`/Files","sqlEndpointProperties":{"connectionString":"abc.datawarehouse.fabric.microsoft.com","id":"`+testLakeSQL+`","provisioningStatus":"Success"}},"sensitivityLabel":{"id":"B7B4F4D9-3F0D-4B3E-8F3D-4F6D3F4F3F4F"}}]}`)
	case r.Method == "GET" && api == ws+"/warehouses":
		writeJSON(w, 200, `{"value":[{"id":"`+testWH+`","displayName":"finance_wh","type":"Warehouse","workspaceId":"`+testWS+`","properties":{"connectionString":"abc.datawarehouse.fabric.microsoft.com","createdDate":"2026-01-04T08:00:00.00","lastUpdatedTime":"2026-12-19T22:56:33.283","collationType":"Latin1_General_100_BIN2_UTF8"}}]}`)
	case r.Method == "GET" && api == ws+"/mirroredDatabases":
		writeJSON(w, 200, `{"value":[{"id":"`+testMirror+`","displayName":"snow_mirror","type":"MirroredDatabase","workspaceId":"`+testWS+`","properties":{"oneLakeTablesPath":"https://onelake.dfs.fabric.microsoft.com/`+testWS+`/`+testMirror+`/Tables","sqlEndpointProperties":{"connectionString":"abc.datawarehouse.fabric.microsoft.com","id":"`+testMirSQL+`","provisioningStatus":"Success"},"defaultSchema":"dbo"}}]}`)
	case r.Method == "GET" && api == ws+"/eventhouses":
		writeJSON(w, 200, `{"value":[{"id":"`+testEH+`","displayName":"telemetry","type":"Eventhouse","workspaceId":"`+testWS+`","properties":{"queryServiceUri":"https://trd-1.z5.kusto.fabric.microsoft.com","ingestionServiceUri":"https://ingest-trd-1.z5.kusto.fabric.microsoft.com","databasesItemIds":["`+testKQL+`"],"minimumConsumptionUnits":2.25}}]}`)
	case r.Method == "GET" && api == ws+"/kqlDatabases":
		writeJSON(w, 200, `{"value":[{"id":"`+testKQL+`","displayName":"telemetry","type":"KQLDatabase","workspaceId":"`+testWS+`","properties":{"parentEventhouseItemId":"`+testEH+`","queryServiceUri":"https://trd-1.z5.kusto.fabric.microsoft.com","ingestionServiceUri":"https://ingest-trd-1.z5.kusto.fabric.microsoft.com","databaseType":"ReadWrite"}}]}`)
	case r.Method == "GET" && api == ws+"/lakehouses/"+testLake+"/tables":
		if f.failTables {
			writeJSON(w, 403, `{"errorCode":"InsufficientPrivileges","message":"no access"}`)
			return
		}
		if q.Get("continuationToken") == "" {
			writeJSON(w, 200, `{"data":[{"type":"Managed","name":"orders","location":"abfss://`+testWS+`@onelake.dfs.fabric.microsoft.com/`+testLake+`/Tables/orders","format":"Delta"}],"continuationToken":"t2"}`)
			return
		}
		writeJSON(w, 200, `{"data":[{"type":"External","name":"customers","location":"abfss://`+testWS+`@onelake.dfs.fabric.microsoft.com/`+testLake+`/Tables/customers","format":"Delta"}]}`)
	case r.Method == "GET" && api == ws+"/items/"+testLake+"/shortcuts":
		writeJSON(w, 200, `{"value":[
		  {"path":"Tables","name":"customers","target":{"type":"AdlsGen2","adlsGen2":{"location":"https://contosolake.dfs.core.windows.net","subpath":"/raw/customers","connectionId":"91324db9-8dc4-4730-a1e5-bafabf1fb91e"}}},
		  {"path":"Files/landing","name":"s3drop","target":{"type":"AmazonS3","amazonS3":{"location":"https://my-bucket.s3.us-west-2.amazonaws.com","subpath":"/drop","connectionId":"cf480513-2c1c-46b2-958a-42556ee584c3"}}},
		  {"path":"Files","name":"wh_files","target":{"type":"OneLake","oneLake":{"workspaceId":"`+testWS+`","itemId":"`+testWH+`","path":"Files/exports"}}},
		  {"path":"Files","name":"other_table","target":{"type":"OneLake","oneLake":{"workspaceId":"`+testWS+`","itemId":"`+testWH+`","path":"Tables/sales/ledger"}}},
		  {"path":"Files","name":"share","target":{"type":"ExternalDataShare"}}
		]}`)
	case r.Method == "POST" && api == ws+"/mirroredDatabases/"+testMirror+"/getTablesMirroringStatus":
		writeJSON(w, 200, `{"data":[{"sourceObjectType":"Table","sourceSchemaName":"PUBLIC","sourceTableName":"CUSTOMERS","status":"Replicating","metrics":{"processedBytes":1247,"processedRows":6,"lastSyncDateTime":"2026-12-19T05:07:11Z"}}]}`)
	case r.Method == "POST" && api == ws+"/items/"+testPipeline+"/getDefinition":
		// The first definition is prepared asynchronously.
		w.Header().Set("x-ms-operation-id", testOp)
		w.Header().Set("Location", "https://elsewhere.example.com/v1/operations/"+testOp)
		w.Header().Set("Retry-After", "0")
		w.WriteHeader(202)
	case r.Method == "GET" && api == "/operations/"+testOp:
		f.opPolls++
		if f.opPolls == 1 {
			writeJSON(w, 200, `{"status":"Running","percentComplete":50}`)
			return
		}
		writeJSON(w, 200, `{"status":"Succeeded","percentComplete":100}`)
	case r.Method == "GET" && api == "/operations/"+testOp+"/result":
		writeJSON(w, 200, definitionBody("pipeline-content.json", pipelineContent))
	case r.Method == "POST" && api == ws+"/items/"+testMirror+"/getDefinition":
		writeJSON(w, 200, definitionBody("mirroring.json", `{"properties":{"source":{"type":"Snowflake","typeProperties":{"connection":"a0a0a0a0-bbbb-4ccc-8ddd-e1e1e1e1e1e1","database":"SALES"}},"target":{"type":"MountedRelationalDatabase","typeProperties":{"defaultSchema":"dbo","format":"Delta"}}}}`))
	case r.Method == "GET" && strings.HasPrefix(api, ws+"/items/") && strings.HasSuffix(api, "/jobs/instances"):
		raw, _ := json.Marshal(map[string]any{"value": f.jobs})
		writeJSON(w, 200, string(raw))
	case r.Method == "GET" && strings.Contains(api, "/jobs/instances/"):
		id := api[strings.LastIndex(api, "/")+1:]
		for _, j := range f.jobs {
			if j.ID == id {
				raw, _ := json.Marshal(j)
				writeJSON(w, 200, string(raw))
				return
			}
		}
		writeJSON(w, 404, `{"errorCode":"ItemNotFound","message":"no job"}`)
	case r.Method == "POST" && strings.HasSuffix(api, "/cancel"):
		f.cancelled = append(f.cancelled, api)
		w.WriteHeader(202)
	case r.Method == "POST" && (strings.HasSuffix(api, "/jobs/Pipeline/instances") || strings.HasSuffix(api, "/jobs/execute/instances") || strings.HasSuffix(api, "/jobs/sparkjob/instances")):
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.runs = append(f.runs, recordedRun{Path: api + "?" + r.URL.RawQuery, Body: body})
		w.Header().Set("Location", "https://api.fabric.microsoft.com/v1/workspaces/"+testWS+"/items/x/jobs/instances/"+testNewJob)
		w.WriteHeader(202)
	case r.Method == "POST" && strings.HasSuffix(api, "/refreshMetadata"):
		f.refreshed = append(f.refreshed, api)
		w.Header().Set("x-ms-operation-id", testOp)
		w.WriteHeader(202)
	case r.Method == "GET" && strings.HasPrefix(api, ws+"/items/"):
		id := strings.TrimPrefix(api, ws+"/items/")
		var all struct {
			Value []itemInfo `json:"value"`
		}
		_ = json.Unmarshal([]byte(itemsFixture), &all)
		for _, it := range all.Value {
			if it.ID == id {
				raw, _ := json.Marshal(it)
				writeJSON(w, 200, string(raw))
				return
			}
		}
		writeJSON(w, 404, `{"errorCode":"ItemNotFound","message":"no item"}`)
	default:
		writeJSON(w, 404, `{"errorCode":"NotFound","message":"no route `+url.PathEscape(api)+`"}`)
	}
}

// itemsFixture is one workspace holding one item of each type the plugin catalogues and a semantic model it leaves to the powerbi plugin.
const itemsFixture = `{"value":[
  {"id":"` + testLake + `","displayName":"sales_lake","description":"Raw and curated sales","type":"Lakehouse","workspaceId":"` + testWS + `"},
  {"id":"` + testLakeSQL + `","displayName":"sales_lake","type":"SQLEndpoint","workspaceId":"` + testWS + `"},
  {"id":"` + testWH + `","displayName":"finance_wh","type":"Warehouse","workspaceId":"` + testWS + `"},
  {"id":"` + testNotebook + `","displayName":"clean_orders","type":"Notebook","workspaceId":"` + testWS + `"},
  {"id":"` + testPipeline + `","displayName":"nightly","description":"Nightly load","type":"DataPipeline","workspaceId":"` + testWS + `"},
  {"id":"` + testSJD + `","displayName":"aggregate","type":"SparkJobDefinition","workspaceId":"` + testWS + `"},
  {"id":"` + testEH + `","displayName":"telemetry","type":"Eventhouse","workspaceId":"` + testWS + `"},
  {"id":"` + testKQL + `","displayName":"telemetry","type":"KQLDatabase","workspaceId":"` + testWS + `"},
  {"id":"` + testES + `","displayName":"clicks","type":"Eventstream","workspaceId":"` + testWS + `"},
  {"id":"` + testMirror + `","displayName":"snow_mirror","type":"MirroredDatabase","workspaceId":"` + testWS + `"},
  {"id":"` + testMirSQL + `","displayName":"snow_mirror","type":"SQLEndpoint","workspaceId":"` + testWS + `"},
  {"id":"` + testEnv + `","displayName":"spark_env","type":"Environment","workspaceId":"` + testWS + `"},
  {"id":"` + testModel + `","displayName":"sales_model","type":"SemanticModel","workspaceId":"` + testWS + `"}
]}`

// pipelineContent runs the notebook, then in a ForEach the Spark job definition, then refreshes the semantic model; a Wait and a notebook named by an expression add nothing.
const pipelineContent = `{"properties":{"activities":[
  {"name":"Clean","type":"TridentNotebook","typeProperties":{"notebookId":"` + testNotebook + `","workspaceId":"` + testWS + `"}},
  {"name":"Each","type":"ForEach","typeProperties":{"items":{"value":"@pipeline().parameters.days","type":"Expression"},"activities":[
    {"name":"Aggregate","type":"SparkJobDefinition","typeProperties":{"sparkJobDefinitionId":"` + testSJD + `","workspaceId":"` + testWS + `"}}
  ]}},
  {"name":"Dynamic","type":"TridentNotebook","typeProperties":{"notebookId":{"value":"@variables('nb')","type":"Expression"}}},
  {"name":"Pause","type":"Wait","typeProperties":{"waitTimeInSeconds":1}},
  {"name":"Refresh","type":"PBISemanticModelRefresh","typeProperties":{"groupId":"` + testWS + `","datasetId":"` + testModel + `"}}
]}}`
