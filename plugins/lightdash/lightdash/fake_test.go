package lightdash

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

const (
	testToken   = "ldpat_e2e_token"
	orgUUID     = "0f1a2b3c-0000-4000-8000-000000000001"
	projUUID    = "3675b69e-8324-4110-bdca-059031aa8da3"
	previewUUID = "3675b69e-8324-4110-bdca-0590310000ff"
	sharedUUID  = "5a000000-0000-4000-8000-000000000001"
	financeUUID = "5a000000-0000-4000-8000-000000000002"
	ordersChart = "c0000000-0000-4000-8000-000000000001"
	custChart   = "c0000000-0000-4000-8000-000000000002"
	sqlChart    = "c0000000-0000-4000-8000-000000000003"
	tileChart   = "c0000000-0000-4000-8000-000000000004"
	dashUUID    = "d0000000-0000-4000-8000-000000000001"
	schedUUID   = "e0000000-0000-4000-8000-000000000001"
	queryUUID   = "f0000000-0000-4000-8000-000000000001"
)

// fake is an in-process Lightdash API holding one organization: a PostgreSQL project built from a GitHub dbt project with a preview copy, two spaces, three explores (one failing to compile), saved charts, a dashboard and a scheduled delivery. Writes change its state, so tools can be planned, run and undone against it.
type fake struct {
	mu       sync.Mutex
	srv      *httptest.Server
	routes   map[string]any
	fail     map[string]int
	requests []string
	bodies   map[string]string
}

func j(s string) any {
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		panic(err)
	}
	return v
}

func newFake(t *testing.T) *fake {
	t.Helper()
	f := &fake{routes: map[string]any{}, fail: map[string]int{}, bodies: map[string]string{}}
	f.routes["GET /api/v1/org"] = j(`{"organizationUuid":"` + orgUUID + `","name":"Jaffle Co","chartColors":["#000"]}`)
	f.routes["GET /api/v1/org/projects"] = j(`[
		{"projectUuid":"` + projUUID + `","name":"Jaffle shop","type":"DEFAULT","warehouseType":"postgres","createdByUserName":"Ada Lovelace","createdAt":"2026-01-01T00:00:00.000Z"},
		{"projectUuid":"` + previewUUID + `","name":"Jaffle shop preview","type":"PREVIEW","warehouseType":"postgres","createdByUserName":"Ada Lovelace"}
	]`)
	f.routes["GET /api/v1/projects/"+projUUID] = j(`{
		"organizationUuid":"` + orgUUID + `","projectUuid":"` + projUUID + `","name":"Jaffle shop","type":"DEFAULT","dbtVersion":"v1.9",
		"warehouseConnection":{"type":"postgres","host":"PG.e2e.internal","port":5432,"dbname":"jaffle","schema":"public","threads":4},
		"dbtConnection":{"type":"github","authorization_method":"installation_id","repository":"jaffle-co/analytics","branch":"main","project_sub_path":"/dbt","target":"prod"}
	}`)
	f.routes["GET /api/v1/projects/"+projUUID+"/explores"] = j(`[
		{"name":"broken","label":"Broken","tags":[],"errors":[{"type":"FIELD_ERROR","message":"Dimension amount references a missing column"}]},
		{"name":"customers","label":"Customers","tags":[],"databaseName":"jaffle","schemaName":"marts","description":"One row per customer"},
		{"name":"orders","label":"Orders","tags":[],"groupLabel":"Sales","databaseName":"jaffle","schemaName":"marts","description":"One row per order"}
	]`)
	f.routes["GET /api/v1/projects/"+projUUID+"/explores/orders"] = j(`{
		"name":"orders","label":"Orders","type":"default","groupLabel":"Sales","baseTable":"orders","targetDatabase":"postgres","ymlPath":"models/marts/orders.yml","sqlPath":"models/marts/orders.sql",
		"joinedTables":[{"table":"customers","sqlOn":"${orders.customer_id} = ${customers.customer_id}","compiledSqlOn":"x"}],
		"tables":{
			"orders":{"name":"orders","label":"Orders","database":"jaffle","schema":"marts","sqlTable":"\"jaffle\".\"marts\".\"fct_orders\"","description":"One row per order","dbtModelUniqueId":"model.jaffle.orders","primaryKey":["order_id"],
				"dimensions":{
					"status":{"fieldType":"dimension","name":"status","label":"Status","type":"string","table":"orders","tableLabel":"Orders","sql":"x","hidden":false,"description":"Order status"},
					"order_id":{"fieldType":"dimension","name":"order_id","label":"Order ID","type":"number","table":"orders","tableLabel":"Orders","sql":"x","hidden":false},
					"ordered_at":{"fieldType":"dimension","name":"ordered_at","label":"Ordered at","type":"timestamp","table":"orders","tableLabel":"Orders","sql":"x","hidden":false},
					"ordered_at_day":{"fieldType":"dimension","name":"ordered_at_day","label":"Ordered at day","type":"date","table":"orders","tableLabel":"Orders","sql":"x","hidden":false,"timeInterval":"DAY","timeIntervalBaseDimensionName":"ordered_at"}
				},
				"metrics":{"total_revenue":{"fieldType":"metric","name":"total_revenue","label":"Total revenue","type":"sum","table":"orders","tableLabel":"Orders","sql":"x","hidden":false}},
				"lineageGraph":{}},
			"customers":{"name":"customers","label":"Customers","database":"jaffle","schema":"marts","sqlTable":"\"jaffle\".\"marts\".\"customers\"","dbtModelUniqueId":"model.jaffle.customers",
				"dimensions":{"customer_name":{"fieldType":"dimension","name":"customer_name","label":"Name","type":"string","table":"customers","tableLabel":"Customers","sql":"x","hidden":true}},
				"metrics":{},"lineageGraph":{}}
		}
	}`)
	f.routes["GET /api/v1/projects/"+projUUID+"/explores/customers"] = j(`{
		"name":"customers","label":"Customers","type":"default","baseTable":"customers","targetDatabase":"postgres","joinedTables":[],
		"tables":{"customers":{"name":"customers","label":"Customers","database":"jaffle","schema":"marts","sqlTable":"\"jaffle\".\"marts\".\"customers\"","description":"One row per customer","dbtModelUniqueId":"model.jaffle.customers",
			"dimensions":{"customer_name":{"fieldType":"dimension","name":"customer_name","label":"Name","type":"string","table":"customers","tableLabel":"Customers","sql":"x","hidden":true}},
			"metrics":{"customer_count":{"fieldType":"metric","name":"customer_count","label":"Customers","type":"count_distinct","table":"customers","tableLabel":"Customers","sql":"x","hidden":false}},"lineageGraph":{}}}
	}`)
	f.routes["GET /api/v1/projects/"+projUUID+"/spaces"] = j(`[
		{"uuid":"` + financeUUID + `","name":"Finance","projectUuid":"` + projUUID + `","parentSpaceUuid":"` + sharedUUID + `","path":"shared.finance","chartCount":1,"dashboardCount":0},
		{"uuid":"` + sharedUUID + `","name":"Shared","projectUuid":"` + projUUID + `","parentSpaceUuid":null,"path":"shared","chartCount":1,"dashboardCount":1}
	]`)
	f.routes["GET /api/v1/projects/"+projUUID+"/spaces/"+sharedUUID] = j(`{"uuid":"` + sharedUUID + `","name":"Shared","projectUuid":"` + projUUID + `","parentSpaceUuid":null}`)
	f.routes["GET /api/v1/projects/"+projUUID+"/spaces/"+financeUUID] = j(`{"uuid":"` + financeUUID + `","name":"Finance","projectUuid":"` + projUUID + `","parentSpaceUuid":"` + sharedUUID + `"}`)
	f.routes["GET /api/v1/projects/"+projUUID+"/charts"] = j(`[
		{"uuid":"` + ordersChart + `","name":"Orders by status","spaceUuid":"` + financeUUID + `","dashboardUuid":null,"source":"dbt_explore","chartKind":"vertical_bar","views":12},
		{"uuid":"` + custChart + `","name":"Customer count","spaceUuid":"` + sharedUUID + `","dashboardUuid":null,"source":"dbt_explore","chartKind":"big_number","views":3},
		{"uuid":"` + sqlChart + `","name":"Raw SQL","spaceUuid":"` + sharedUUID + `","dashboardUuid":null,"source":"sql","chartKind":"table"}
	]`)
	f.routes["GET /api/v2/projects/"+projUUID+"/saved/"+ordersChart] = j(`{"uuid":"` + ordersChart + `","name":"Orders by status","description":"Weekly order mix","slug":"orders-by-status","projectUuid":"` + projUUID + `","spaceUuid":"` + financeUUID + `","spaceName":"Finance","dashboardUuid":null,"tableName":"orders",
		"metricQuery":{"exploreName":"orders","dimensions":["orders_status"],"metrics":["orders_total_revenue"],"filters":{},"sorts":[],"limit":500,"tableCalculations":[]},
		"chartConfig":{"type":"cartesian"},"createdAt":"2026-02-01T10:00:00.000Z","updatedAt":"2026-03-01T10:00:00.000Z","updatedByUser":{"userUuid":"u1","firstName":"Ada","lastName":"Lovelace"}}`)
	f.routes["GET /api/v2/projects/"+projUUID+"/saved/"+custChart] = j(`{"uuid":"` + custChart + `","name":"Customer count","slug":"customer-count","projectUuid":"` + projUUID + `","spaceUuid":"` + sharedUUID + `","spaceName":"Shared","dashboardUuid":null,"tableName":"customers",
		"metricQuery":{"exploreName":"customers","dimensions":[],"metrics":["customers_customer_count"]},"chartConfig":{"type":"big_number"},"updatedAt":"2026-03-02T10:00:00.000Z"}`)
	f.routes["GET /api/v2/projects/"+projUUID+"/saved/"+tileChart] = j(`{"uuid":"` + tileChart + `","name":"Revenue tile","slug":"revenue-tile","projectUuid":"` + projUUID + `","spaceUuid":"` + sharedUUID + `","spaceName":"Shared","dashboardUuid":"` + dashUUID + `","tableName":"orders",
		"metricQuery":{"exploreName":"orders","dimensions":[],"metrics":["orders_total_revenue"]},"chartConfig":{"type":"big_number"},"updatedAt":"2026-03-03T10:00:00.000Z"}`)
	f.routes["GET /api/v1/projects/"+projUUID+"/dashboards"] = j(`[{"uuid":"` + dashUUID + `","name":"Overview","spaceUuid":"` + sharedUUID + `","views":40,"tileTypes":["saved_chart","markdown"]}]`)
	f.routes["GET /api/v2/projects/"+projUUID+"/dashboards/"+dashUUID] = j(`{"uuid":"` + dashUUID + `","name":"Overview","description":"Company overview","slug":"overview","projectUuid":"` + projUUID + `","spaceUuid":"` + sharedUUID + `","spaceName":"Shared","views":40,
		"tiles":[
			{"uuid":"t1","type":"saved_chart","x":0,"y":0,"h":3,"w":6,"properties":{"savedChartUuid":"` + ordersChart + `","title":"Orders"}},
			{"uuid":"t2","type":"saved_chart","x":6,"y":0,"h":3,"w":6,"properties":{"savedChartUuid":"` + tileChart + `","belongsToDashboard":true}},
			{"uuid":"t3","type":"markdown","x":0,"y":3,"h":1,"w":12,"properties":{"title":"Notes","content":"hello"}}
		],
		"createdAt":"2026-02-02T10:00:00.000Z","updatedAt":"2026-03-04T10:00:00.000Z","updatedByUser":{"userUuid":"u2","firstName":"Grace","lastName":"Hopper"},
		"owner":{"userUuid":"u2","firstName":"Grace","lastName":"Hopper","email":"grace@example.com"}}`)
	f.routes["GET /api/v1/projects/"+projUUID+"/validate"] = j(`[]`)
	f.routes["GET /api/v1/schedulers/"+projUUID+"/runs"] = j(`{"data":[],"pagination":{"page":1,"pageSize":100,"totalResults":0,"totalPageCount":0}}`)
	f.routes["GET /api/v1/schedulers/"+schedUUID] = j(`{"schedulerUuid":"` + schedUUID + `","name":"Weekly orders","projectUuid":"` + projUUID + `","enabled":true,"format":"csv","cron":"0 9 * * 1","updatedAt":"2026-03-05T10:00:00.000Z","createdBy":"u1","savedChartUuid":"` + ordersChart + `","dashboardUuid":null,
		"targets":[{"recipient":"finance@example.com","schedulerUuid":"` + schedUUID + `"},{"channel":"C123","schedulerUuid":"` + schedUUID + `"},{"webhook":"https://outlook.example.com/webhook/secret","schedulerUuid":"` + schedUUID + `"}]}`)

	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	key := r.Method + " " + r.URL.Path
	full := key
	if r.URL.RawQuery != "" {
		full += "?" + r.URL.RawQuery
	}
	f.requests = append(f.requests, full)
	body, _ := io.ReadAll(r.Body)
	if len(body) > 0 {
		f.bodies[key] = string(body)
	}
	w.Header().Set("Content-Type", "application/json")
	if r.Header.Get("Authorization") != "ApiKey "+testToken && r.Header.Get("Authorization") != "Bearer "+testToken {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"status":"error","error":{"name":"AuthorizationError","statusCode":401,"message":"Invalid token"}}`))
		return
	}
	if code, ok := f.fail[key]; ok {
		w.WriteHeader(code)
		_, _ = w.Write([]byte(`{"status":"error","error":{"name":"Error","statusCode":500,"message":"failure"}}`))
		return
	}
	switch {
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/move"):
		var in struct {
			Action struct {
				TargetSpaceUUID string `json:"targetSpaceUuid"`
			} `json:"action"`
			Item struct {
				ContentType string `json:"contentType"`
				UUID        string `json:"uuid"`
			} `json:"item"`
		}
		_ = json.Unmarshal(body, &in)
		path := "GET /api/v2/projects/" + projUUID + "/saved/" + in.Item.UUID
		if in.Item.ContentType == "dashboard" {
			path = "GET /api/v2/projects/" + projUUID + "/dashboards/" + in.Item.UUID
		}
		obj, _ := f.routes[path].(map[string]any)
		obj["spaceUuid"] = in.Action.TargetSpaceUUID
		_, _ = w.Write([]byte(`{"status":"ok"}`))
		return
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/send"):
		_, _ = w.Write([]byte(`{"status":"ok","results":{"jobId":"job-1"}}`))
		return
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/refresh"):
		_, _ = w.Write([]byte(`{"status":"ok","results":{"jobUuid":"job-2"}}`))
		return
	case r.Method == http.MethodPost && strings.HasSuffix(r.URL.Path, "/query/chart"):
		_, _ = w.Write([]byte(`{"status":"ok","results":{"queryUuid":"` + queryUUID + `"}}`))
		return
	}
	v, ok := f.routes[key]
	if !ok {
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"status":"error","error":{"name":"NotFoundError","statusCode":404,"message":"not found"}}`))
		return
	}
	if s, ok := v.(rawBody); ok {
		_, _ = w.Write([]byte(s))
		return
	}
	out, _ := json.Marshal(map[string]any{"status": "ok", "results": v})
	_, _ = w.Write(out)
}

// rawBody is a whole response body served as it is.
type rawBody string

func (f *fake) set(key string, v any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes[key] = v
}

func (f *fake) failWith(key string, code int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail[key] = code
}

func (f *fake) count(request string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.requests {
		if r == request {
			n++
		}
	}
	return n
}

func (f *fake) source() *Source {
	return &Source{httpClient: f.srv.Client()}
}

func (f *fake) config(extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"base_url": f.srv.URL, "api_token": testToken, "zone": "prod", "tags": []any{"bi"}}
	for k, v := range extra {
		c[k] = v
	}
	return c
}
