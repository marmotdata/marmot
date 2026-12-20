package pulsar

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// fakePulsar serves the admin REST endpoints the plugin calls, in the shapes Pulsar 5.0 answers (recorded from apachepulsar/pulsar:5.0.1 standalone), from in-memory state.
type fakePulsar struct {
	mu          sync.Mutex
	t           *testing.T
	token       string
	tenants     map[string]tenantInfo
	namespaces  map[string]map[string]any // "tenant/ns" -> policies JSON
	topics      map[string][]string       // "persistent/tenant/ns" -> full names, partitions included
	partitioned map[string]int            // full name -> partitions
	subs        map[string][]string       // full name -> subscriptions
	schemas     map[string]map[string]any // "tenant/ns/topic" -> schema answer
	stats       map[string]topicStats     // full name -> stats
	components  map[string]map[string]any // "functions/tenant/ns/name" -> config
	status      map[string]*componentStatus
	noWorker    bool
	fail        map[string]int // path -> status to answer
	calls       []string
}

func newFake(t *testing.T) *fakePulsar {
	return &fakePulsar{
		t:           t,
		tenants:     map[string]tenantInfo{},
		namespaces:  map[string]map[string]any{},
		topics:      map[string][]string{},
		partitioned: map[string]int{},
		subs:        map[string][]string{},
		schemas:     map[string]map[string]any{},
		stats:       map[string]topicStats{},
		components:  map[string]map[string]any{},
		status:      map[string]*componentStatus{},
		fail:        map[string]int{},
	}
}

// seed fills the fake with a small shop cluster: two tenants, a namespace with policies, a plain and a partitioned topic, a schema, a function, a JDBC sink and a Kafka source.
func (f *fakePulsar) seed() {
	f.tenants["public"] = tenantInfo{AllowedClusters: []string{"standalone"}}
	f.tenants["pulsar"] = tenantInfo{AllowedClusters: []string{"standalone"}}
	f.tenants["shop"] = tenantInfo{AdminRoles: []string{"shop-admin"}, AllowedClusters: []string{"standalone"}}
	f.namespaces["public/default"] = map[string]any{"replication_clusters": []string{"standalone"}}
	f.namespaces["public/functions"] = map[string]any{"replication_clusters": []string{"standalone"}}
	f.namespaces["pulsar/system"] = map[string]any{}
	f.namespaces["shop/orders"] = map[string]any{
		"replication_clusters":          []string{"standalone"},
		"retention_policies":            map[string]any{"retentionTimeInMinutes": 1440, "retentionSizeInMB": 512},
		"message_ttl_in_seconds":        3600,
		"backlog_quota_map":             map[string]any{"destination_storage": map[string]any{"limit": 268435456, "limitSize": 268435456, "limitTime": -1, "policy": "producer_request_hold"}},
		"schema_compatibility_strategy": "BACKWARD",
		"is_allow_auto_update_schema":   true,
		"schema_validation_enforced":    false,
		"encryption_required":           false,
		"bundles":                       map[string]any{"numBundles": 32},
	}
	f.topics["persistent/public/functions"] = []string{"persistent://public/functions/assignments"}
	f.topics["persistent/shop/orders"] = []string{
		"persistent://shop/orders/created",
		"persistent://shop/orders/enriched",
		"persistent://shop/orders/__change_events",
		"persistent://shop/orders/events-partition-0",
		"persistent://shop/orders/events-partition-1",
	}
	f.partitioned["persistent://shop/orders/events"] = 2
	f.partitioned["non-persistent://shop/orders/clicks"] = 4
	f.subs["persistent://shop/orders/created"] = []string{"billing", "audit"}
	f.subs["persistent://shop/orders/events"] = []string{}
	f.subs["persistent://public/functions/assignments"] = []string{}
	f.subs["persistent://shop/orders/__change_events"] = []string{}
	f.subs["persistent://shop/orders/enriched"] = []string{}
	f.schemas["shop/orders/created"] = map[string]any{
		"version": 2, "type": "AVRO", "timestamp": 1797789840034,
		"data":       `{"type":"record","name":"Order","fields":[{"name":"id","type":"long"},{"name":"note","type":["null","string"],"default":null,"doc":"Free text"}]}`,
		"properties": map[string]string{},
	}
	f.components["functions/shop/orders/enrich"] = map[string]any{
		"tenant": "shop", "namespace": "orders", "name": "enrich", "className": "org.example.Enrich",
		"inputSpecs":           map[string]any{"persistent://shop/orders/created": map[string]any{"regexPattern": false}, "persistent://shop/orders/audit-.*": map[string]any{"regexPattern": true}},
		"output":               "persistent://shop/orders/enriched",
		"runtime":              "JAVA",
		"parallelism":          1,
		"processingGuarantees": "ATLEAST_ONCE",
		"jar":                  "https://builder:hunter2@artifacts.example.com/enrich.jar?sig=abc",
		"userConfig":           map[string]any{"region": "eu", "apiToken": "do-not-read"},
	}
	f.components["sinks/shop/orders/orders-to-pg"] = map[string]any{
		"tenant": "shop", "namespace": "orders", "name": "orders-to-pg",
		"className":  "org.apache.pulsar.io.jdbc.PostgresJdbcAutoSchemaSink",
		"archive":    "builtin://jdbc-postgres",
		"inputs":     []string{"persistent://shop/orders/enriched"},
		"configs":    map[string]any{"jdbcUrl": "jdbc:postgresql://PG.example.com:5432/shop?password=x", "tableName": "orders", "userName": "writer", "password": "secret"},
		"inputSpecs": map[string]any{},
	}
	f.components["sources/shop/orders/legacy"] = map[string]any{
		"tenant": "shop", "namespace": "orders", "name": "legacy",
		"className": "org.apache.pulsar.io.kafka.KafkaBytesSource",
		"archive":   "builtin://kafka",
		"topicName": "persistent://shop/orders/created",
		"configs":   map[string]any{"bootstrapServers": "kafka-1:9092,kafka-2:9092", "topic": "legacy.orders", "groupId": "pulsar"},
	}
	f.status["functions/shop/orders/enrich"] = &componentStatus{NumInstances: 1, NumRunning: 1, Instances: []componentInstance{{InstanceID: 0, Status: instanceStatus{Running: true}}}}
	f.status["sinks/shop/orders/orders-to-pg"] = &componentStatus{NumInstances: 1, NumRunning: 1, Instances: []componentInstance{{InstanceID: 0, Status: instanceStatus{Running: true}}}}
	f.status["sources/shop/orders/legacy"] = &componentStatus{NumInstances: 1, NumRunning: 0, Instances: []componentInstance{{InstanceID: 0, Status: instanceStatus{}}}}
	f.stats["persistent://shop/orders/created"] = topicStats{MsgRateIn: 12.5, Subscriptions: map[string]subscriptionStats{
		"billing": {MsgBacklog: 25000, BacklogSize: 1 << 20, Type: "Shared", Consumers: []any{map[string]any{"consumerName": "c1", "address": "/192.0.2.1:5000"}}},
		"audit":   {MsgBacklog: 3},
	}}
	f.stats["persistent://shop/orders/events"] = topicStats{Subscriptions: map[string]subscriptionStats{}}
	f.stats["persistent://shop/orders/enriched"] = topicStats{Subscriptions: map[string]subscriptionStats{}}
}

func (f *fakePulsar) serve() *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(f.handle))
	f.t.Cleanup(srv.Close)
	return srv
}

func (f *fakePulsar) reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if v != nil {
		_ = json.NewEncoder(w).Encode(v)
	}
}

func (f *fakePulsar) handle(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := r.URL.EscapedPath()
	f.calls = append(f.calls, r.Method+" "+path)
	if f.token != "" && r.Header.Get("Authorization") != "Bearer "+f.token {
		f.reply(w, http.StatusUnauthorized, map[string]string{"reason": "Authentication required"})
		return
	}
	if code, ok := f.fail[path]; ok {
		f.reply(w, code, map[string]string{"reason": "injected failure"})
		return
	}
	parts := strings.Split(strings.TrimPrefix(path, "/admin/"), "/")
	notFound := func(reason string) { f.reply(w, http.StatusNotFound, map[string]string{"reason": reason}) }

	switch {
	case len(parts) >= 2 && parts[0] == "v2" && parts[1] == "tenants":
		if len(parts) == 2 {
			names := []string{}
			for name := range f.tenants {
				names = append(names, name)
			}
			f.reply(w, 200, names)
			return
		}
		info, ok := f.tenants[parts[2]]
		if !ok {
			notFound("Tenant does not exist")
			return
		}
		f.reply(w, 200, info)
	case len(parts) >= 3 && parts[0] == "v2" && parts[1] == "namespaces":
		f.handleNamespace(w, r, parts[2:])
	case len(parts) >= 4 && parts[0] == "v2" && (parts[1] == persistent || parts[1] == nonPersistent):
		f.handleTopic(w, r, parts[1], parts[2:])
	case len(parts) == 6 && parts[0] == "v2" && parts[1] == "schemas" && parts[5] == "schema":
		s, ok := f.schemas[strings.Join(parts[2:5], "/")]
		if !ok {
			notFound("Schema not found")
			return
		}
		f.reply(w, 200, s)
	case len(parts) >= 4 && parts[0] == "v3":
		if f.noWorker {
			f.reply(w, http.StatusConflict, map[string]string{"reason": "This command requires the function worker service to be enabled"})
			return
		}
		f.handleComponent(w, r, parts[1], parts[2:])
	default:
		notFound("")
	}
}

func (f *fakePulsar) handleNamespace(w http.ResponseWriter, r *http.Request, parts []string) {
	if len(parts) == 1 {
		out := []string{}
		for ns := range f.namespaces {
			if strings.HasPrefix(ns, parts[0]+"/") {
				out = append(out, ns)
			}
		}
		f.reply(w, 200, out)
		return
	}
	key := parts[0] + "/" + parts[1]
	p, ok := f.namespaces[key]
	if !ok {
		f.reply(w, 404, map[string]string{"reason": "Namespace does not exist"})
		return
	}
	if len(parts) == 2 {
		f.reply(w, 200, p)
		return
	}
	field := map[string]string{"retention": "retention_policies", "messageTTL": "message_ttl_in_seconds"}[parts[2]]
	switch r.Method {
	case http.MethodGet:
		if v, ok := p[field]; ok {
			f.reply(w, 200, v)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	case http.MethodPost:
		var v any
		body, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(body, &v)
		p[field] = v
		w.WriteHeader(http.StatusNoContent)
	case http.MethodDelete:
		delete(p, field)
		w.WriteHeader(http.StatusNoContent)
	}
}

func (f *fakePulsar) handleTopic(w http.ResponseWriter, r *http.Request, persistence string, parts []string) {
	nsKey := persistence + "/" + parts[0] + "/" + parts[1]
	if len(parts) == 2 {
		f.reply(w, 200, nonNil(f.topics[nsKey]))
		return
	}
	if len(parts) == 3 && parts[2] == "partitioned" {
		out := []string{}
		prefix := persistence + "://" + parts[0] + "/" + parts[1] + "/"
		for name := range f.partitioned {
			if strings.HasPrefix(name, prefix) {
				out = append(out, name)
			}
		}
		f.reply(w, 200, out)
		return
	}
	full := persistence + "://" + parts[0] + "/" + parts[1] + "/" + parts[2]
	switch {
	case len(parts) == 4 && parts[3] == "partitions":
		f.reply(w, 200, map[string]any{"partitions": f.partitioned[full], "deleted": false})
	case len(parts) == 4 && parts[3] == "subscriptions":
		subs, ok := f.subs[full]
		if !ok {
			f.reply(w, 404, map[string]string{"reason": "Topic not found"})
			return
		}
		f.reply(w, 200, subs)
	case len(parts) == 4 && (parts[3] == "stats" || parts[3] == "partitioned-stats"):
		st, ok := f.stats[full]
		if !ok {
			f.reply(w, 404, map[string]string{"reason": "Topic not found"})
			return
		}
		f.reply(w, 200, st)
	case len(parts) == 7 && parts[3] == "subscription" && (parts[5] == "skip" || parts[5] == "resetcursor") && r.Method == http.MethodPost:
		n, _ := strconv.ParseInt(parts[6], 10, 64)
		st := f.stats[full]
		s := st.Subscriptions[parts[4]]
		if parts[5] == "skip" {
			s.MsgBacklog = max(s.MsgBacklog-n, 0)
		}
		st.Subscriptions[parts[4]] = s
		w.WriteHeader(http.StatusNoContent)
	default:
		f.reply(w, 404, map[string]string{"reason": "not found"})
	}
}

func (f *fakePulsar) handleComponent(w http.ResponseWriter, r *http.Request, kinds string, parts []string) {
	if len(parts) == 2 {
		out := []string{}
		prefix := kinds + "/" + parts[0] + "/" + parts[1] + "/"
		for key := range f.components {
			if name, ok := strings.CutPrefix(key, prefix); ok {
				out = append(out, name)
			}
		}
		f.reply(w, 200, out)
		return
	}
	key := kinds + "/" + parts[0] + "/" + parts[1] + "/" + parts[2]
	cfg, ok := f.components[key]
	if !ok {
		f.reply(w, 404, map[string]string{"reason": "Function " + parts[2] + " doesn't exist"})
		return
	}
	if len(parts) == 3 {
		f.reply(w, 200, cfg)
		return
	}
	st := f.status[key]
	switch parts[3] {
	case "status":
		f.reply(w, 200, st)
	case "stop", "start", "restart":
		for i := range st.Instances {
			st.Instances[i].Status.Running = parts[3] != "stop"
			st.Instances[i].Status.Error = ""
		}
		st.NumRunning = 0
		if parts[3] != "stop" {
			st.NumRunning = st.NumInstances
		}
		w.WriteHeader(http.StatusNoContent)
	default:
		f.reply(w, 404, nil)
	}
}

func (f *fakePulsar) source() *Source { return &Source{} }

func (f *fakePulsar) config(srv *httptest.Server, extra map[string]any) pluginsdk.RawConfig {
	cfg := pluginsdk.RawConfig{"admin_url": srv.URL, "zone": "prod"}
	for k, v := range extra {
		cfg[k] = v
	}
	return cfg
}
