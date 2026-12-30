package rabbitmq

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// fake is a management API serving canned answers keyed by "METHOD /escaped/path". The shapes follow the RabbitMQ management HTTP API reference (https://www.rabbitmq.com/docs/http-api-reference) and answers recorded from rabbitmq:4.4.2-management-alpine.
type fake struct {
	t      *testing.T
	srv    *httptest.Server
	mu     sync.Mutex
	routes map[string]fakeResponse
	log    []string
	auth   []string
}

type fakeResponse struct {
	status int
	body   any
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, routes: map[string]fakeResponse{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	for k, v := range fixture() {
		f.routes[k] = fakeResponse{status: http.StatusOK, body: v}
	}
	return f
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	key := r.Method + " " + r.URL.EscapedPath()
	f.log = append(f.log, key)
	f.auth = append(f.auth, r.Header.Get("Authorization"))
	resp, ok := f.routes[key]
	f.mu.Unlock()
	if !ok {
		if r.Method == http.MethodGet {
			resp = fakeResponse{status: http.StatusNotFound, body: map[string]any{"error": "Object Not Found", "reason": "Not Found"}}
		} else {
			resp = fakeResponse{status: http.StatusNoContent}
		}
	}
	// Recorded from RabbitMQ 3.13.7 and 4.4.2: a purge offers no JSON, so a request that accepts nothing else is refused before it runs.
	if r.Method == http.MethodDelete && strings.HasSuffix(key, "/contents") && !strings.Contains(r.Header.Get("Accept"), "*/*") {
		w.WriteHeader(http.StatusNotAcceptable)
		return
	}
	// Listings the client pages through come back as one page, as the API does with page_size above the count.
	if r.URL.Query().Get("page") != "" && resp.status == http.StatusOK {
		if items, ok := resp.body.([]any); ok {
			resp.body = map[string]any{"items": items, "page": 1, "page_count": 1, "page_size": 500, "total_count": len(items)}
		}
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(resp.status)
	if resp.body != nil {
		_ = json.NewEncoder(w).Encode(resp.body)
	}
}

func (f *fake) set(key string, status int, body any) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.routes[key] = fakeResponse{status: status, body: body}
}

func (f *fake) calls(key string) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, k := range f.log {
		if k == key {
			n++
		}
	}
	return n
}

func (f *fake) writes() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, k := range f.log {
		if !strings.HasPrefix(k, "GET ") {
			out = append(out, k)
		}
	}
	return out
}

func (f *fake) config(extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"url": f.srv.URL, "username": "marmot", "password": "secret"}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

// decode turns a JSON literal into the generic shape the fake serves.
func decode(s string) any {
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		panic(err)
	}
	return v
}

// fixture is one broker with the default virtual host and a "billing" virtual host: a topic exchange bound to a quorum queue twice and to a classic queue, an exchange-to-exchange binding, an alternate exchange, a dead letter exchange set by policy, a stream, an exclusive queue, built-in exchanges, a local shovel and an exchange federated from another broker.
func fixture() map[string]any {
	return map[string]any{
		"GET /api/vhosts": decode(`[
			{"name":"/","description":"Default virtual host","tags":[],"default_queue_type":"classic","tracing":false,"protected_from_deletion":false,"metadata":{"description":"Default virtual host","tags":[],"default_queue_type":"classic"},"cluster_state":{"rabbit@a":"running"}},
			{"name":"billing","description":"","tags":["finance"],"default_queue_type":"quorum","tracing":false,"metadata":{"description":"","tags":["finance"],"default_queue_type":"quorum"}}
		]`),
		"GET /api/exchanges/%2F": decode(`[
			{"name":"","vhost":"/","type":"direct","durable":true,"auto_delete":false,"internal":false,"arguments":{}},
			{"name":"amq.topic","vhost":"/","type":"topic","durable":true,"auto_delete":false,"internal":false,"arguments":{}},
			{"name":"orders","vhost":"/","type":"topic","durable":true,"auto_delete":false,"internal":false,"arguments":{"alternate-exchange":"unrouted"}},
			{"name":"orders.audit","vhost":"/","type":"fanout","durable":true,"auto_delete":false,"internal":true,"arguments":{}},
			{"name":"unrouted","vhost":"/","type":"fanout","durable":true,"auto_delete":false,"internal":false,"arguments":{}},
			{"name":"dlx","vhost":"/","type":"fanout","durable":true,"auto_delete":false,"internal":false,"arguments":{}},
			{"name":"partners","vhost":"/","type":"topic","durable":true,"auto_delete":false,"internal":false,"arguments":{},"policy":"federate-partners"}
		]`),
		"GET /api/queues/%2F": decode(`[
			{"name":"orders.created","vhost":"/","type":"quorum","durable":true,"auto_delete":false,"exclusive":false,"internal":false,"arguments":{"x-queue-type":"quorum"},"policy":"orders-ttl","operator_policy":null,"effective_policy_definition":{"dead-letter-exchange":"dlx","message-ttl":60000}},
			{"name":"audit","vhost":"/","type":"classic","durable":true,"auto_delete":false,"exclusive":false,"internal":false,"arguments":{},"policy":null,"operator_policy":null,"effective_policy_definition":{}},
			{"name":"orders.dead","vhost":"/","type":"classic","durable":true,"auto_delete":false,"exclusive":false,"internal":false,"arguments":{},"policy":null,"operator_policy":null,"effective_policy_definition":{}},
			{"name":"events","vhost":"/","type":"stream","durable":true,"auto_delete":false,"exclusive":false,"internal":false,"arguments":{"x-queue-type":"stream"},"policy":null,"operator_policy":null,"effective_policy_definition":{}},
			{"name":"amq.gen-abc","vhost":"/","type":"classic","durable":false,"auto_delete":true,"exclusive":true,"internal":false,"arguments":{},"policy":null,"operator_policy":null,"effective_policy_definition":{}}
		]`),
		"GET /api/bindings/%2F": decode(`[
			{"source":"","vhost":"/","destination":"orders.created","destination_type":"queue","routing_key":"orders.created","arguments":{},"properties_key":"orders.created"},
			{"source":"orders","vhost":"/","destination":"orders.created","destination_type":"queue","routing_key":"order.created","arguments":{},"properties_key":"order.created"},
			{"source":"orders","vhost":"/","destination":"orders.created","destination_type":"queue","routing_key":"order.*.eu","arguments":{},"properties_key":"order.*.eu"},
			{"source":"orders","vhost":"/","destination":"orders.audit","destination_type":"exchange","routing_key":"#","arguments":{},"properties_key":"%23"},
			{"source":"orders.audit","vhost":"/","destination":"audit","destination_type":"queue","routing_key":"","arguments":{},"properties_key":"~"},
			{"source":"dlx","vhost":"/","destination":"orders.dead","destination_type":"queue","routing_key":"","arguments":{},"properties_key":"~"},
			{"source":"amq.topic","vhost":"/","destination":"audit","destination_type":"queue","routing_key":"x","arguments":{},"properties_key":"x"},
			{"source":"orders","vhost":"/","destination":"amq.gen-abc","destination_type":"queue","routing_key":"#","arguments":{},"properties_key":"%23"}
		]`),
		"GET /api/policies/%2F": decode(`[
			{"vhost":"/","name":"orders-ttl","pattern":"^orders\\.","apply-to":"queues","definition":{"message-ttl":60000,"dead-letter-exchange":"dlx"},"priority":1},
			{"vhost":"/","name":"federate-partners","pattern":"^partners$","apply-to":"exchanges","definition":{"federation-upstream-set":"all"},"priority":0}
		]`),
		"GET /api/parameters/shovel/%2F": decode(`[
			{"vhost":"/","component":"shovel","name":"dead-to-billing","value":{"src-uri":"amqp://","src-queue":"orders.dead","dest-uri":"amqp:///billing","dest-queue":"invoices"}},
			{"vhost":"/","component":"shovel","name":"to-partner","value":{"src-uri":["amqp://shovel:hunter2@localhost"],"src-exchange":"orders","src-exchange-key":"#","dest-uri":"amqps://shovel:hunter2@partner.example.com/partners?cacertfile=/etc/ca.pem","dest-exchange":"inbound"}},
			{"vhost":"/","component":"shovel","name":"to-amqp10","value":{"src-uri":"amqp://","src-queue":"audit","src-protocol":"amqp091","dest-uri":"amqp://other.example.com","dest-protocol":"amqp10","dest-address":"/queues/audit"}}
		]`),
		"GET /api/parameters/federation-upstream/%2F": decode(`[
			{"vhost":"/","component":"federation-upstream","name":"partner-eu","value":{"uri":"amqp://fed:pw@eu.partner.example.com:5673/shared","exchange":"partner.events"}}
		]`),
		"GET /api/parameters/federation-upstream-set/%2F": decode(`[]`),
		"GET /api/exchanges/billing":                      decode(`[{"name":"","vhost":"billing","type":"direct","durable":true,"auto_delete":false,"internal":false,"arguments":{}}]`),
		"GET /api/queues/billing": decode(`[
			{"name":"invoices","vhost":"billing","type":"quorum","durable":true,"auto_delete":false,"exclusive":false,"internal":false,"arguments":{"x-queue-type":"quorum"},"policy":null,"operator_policy":"cap","effective_policy_definition":{"max-length":100000}}
		]`),
		"GET /api/bindings/billing": decode(`[]`),
		"GET /api/policies/billing": decode(`[]`),
	}
}
