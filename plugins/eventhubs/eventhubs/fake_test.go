package eventhubs

import (
	"context"
	"fmt"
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

// The fake answers the Entra ID token endpoint, the Azure Resource Manager routes the plugin calls, in the shapes of the Microsoft.EventHub 2024-01-01 REST API examples, and the schema registry data plane in the shapes of its 2023-07-01 examples.

const (
	testTenant = "0b7a3c5e-1111-4222-8333-944455556666"
	testClient = "6f1d2e3c-aaaa-4bbb-8ccc-ddddeeeeffff"
	testSecret = "s3cr3t-value"
	testToken  = "eyJ.fake.arm"
	testDPTok  = "eyJ.fake.dataplane"
	testSub    = "12345678-1234-1234-1234-123456789012"
	testRG     = "rg-streaming"
	testNS     = "Sales-EH"
)

var nsBase = "/subscriptions/" + testSub + "/resourceGroups/" + testRG + "/providers/Microsoft.EventHub/namespaces/" + testNS

const salesNS = `{"sku":{"name":"Standard","tier":"Standard","capacity":2},"id":"/subscriptions/` + testSub + `/resourceGroups/` + testRG + `/providers/Microsoft.EventHub/namespaces/Sales-EH","name":"Sales-EH","type":"Microsoft.EventHub/Namespaces","location":"West Europe","tags":{},
"properties":{"isAutoInflateEnabled":true,"maximumThroughputUnits":10,"kafkaEnabled":true,"zoneRedundant":true,"disableLocalAuth":false,"minimumTlsVersion":"1.2","publicNetworkAccess":"Enabled","provisioningState":"Succeeded","status":"Active","metricId":"x:sales-eh","createdAt":"2026-03-01T10:00:00.000Z","updatedAt":"2026-12-19T10:00:00.000Z","serviceBusEndpoint":"https://Sales-EH.servicebus.windows.net:443/"}}`

const basicNS = `{"sku":{"name":"Basic","tier":"Basic","capacity":1},"id":"/subscriptions/` + testSub + `/resourceGroups/rg-other/providers/Microsoft.EventHub/namespaces/basic-eh","name":"basic-eh","location":"West Europe","properties":{"status":"Active","serviceBusEndpoint":"https://basic-eh.servicebus.windows.net:443/"}}`

const namespacesJSON = `{"value":[` + salesNS + `,` + basicNS + `]}`

const hubsJSON = `{"value":[{"id":"` + "%s" + `/eventhubs/orders","name":"orders","type":"Microsoft.EventHub/Namespaces/EventHubs","properties":{"messageRetentionInDays":4,"partitionCount":4,"status":"Active","createdAt":"2026-03-02T02:45:55.877Z","updatedAt":"2026-12-02T02:46:05.877Z","partitionIds":["0","1","2","3"],
"captureDescription":{"enabled":true,"encoding":"Avro","destination":{"name":"EventHubArchive.AzureBlockBlob","properties":{"storageAccountResourceId":"/subscriptions/` + testSub + `/resourceGroups/rg-lake/providers/Microsoft.Storage/storageAccounts/SalesLake","blobContainer":"eh-capture","archiveNameFormat":"{Namespace}/{EventHub}/{PartitionId}/{Year}/{Month}/{Day}/{Hour}/{Minute}/{Second}"}},"intervalInSeconds":120,"sizeLimitInBytes":10485763,"skipEmptyArchives":true},
"retentionDescription":{"cleanupPolicy":"Delete","retentionTimeInHours":96,"tombstoneRetentionTimeInHours":1}}},
{"id":"%s/eventhubs/clicks.v1","name":"clicks.v1","properties":{"partitionCount":2,"partitionIds":["0","1"],"status":"Active","createdAt":"2026-03-03T00:00:00Z","messageRetentionInDays":1,"captureDescription":{"enabled":false}}}]}`

type fake struct {
	t   *testing.T
	srv *httptest.Server

	mu         sync.Mutex
	requests   []string
	agents     []string
	failPath   string
	schemaHits int
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) source() *Source {
	return &Source{loginBase: f.srv.URL + "/login", apiBase: f.srv.URL, schemaBase: f.srv.URL + "/registry", now: func() time.Time { return time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC) }}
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

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r.Method+" "+r.URL.Path)
	if r.URL.Path == "/login/"+testTenant+"/oauth2/v2.0/token" {
		body, _ := io.ReadAll(r.Body)
		form, _ := url.ParseQuery(string(body))
		if form.Get("client_secret") != testSecret || form.Get("client_id") != testClient || form.Get("grant_type") != "client_credentials" {
			writeJSON(w, 401, `{"error":"invalid_client","error_description":"bad secret `+form.Get("client_secret")+`"}`)
			return
		}
		switch form.Get("scope") {
		case armScope:
			writeJSON(w, 200, `{"token_type":"Bearer","expires_in":3599,"access_token":"`+testToken+`"}`)
		case dataPlaneScope:
			writeJSON(w, 200, `{"token_type":"Bearer","expires_in":3599,"access_token":"`+testDPTok+`"}`)
		default:
			writeJSON(w, 400, `{"error":"invalid_scope"}`)
		}
		return
	}
	if strings.HasPrefix(r.URL.Path, "/registry/") {
		f.serveRegistry(w, r)
		return
	}
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		writeJSON(w, 401, `{"error":{"code":"InvalidAuthenticationToken","message":"The access token is invalid."}}`)
		return
	}
	if r.URL.Query().Get("api-version") != apiVersion {
		writeJSON(w, 400, `{"error":{"code":"InvalidApiVersionParameter","message":"bad api-version"}}`)
		return
	}
	f.agents = append(f.agents, r.Header.Get("User-Agent"))
	if f.failPath != "" && r.URL.Path == f.failPath {
		writeJSON(w, 403, `{"error":{"code":"AuthorizationFailed","message":"no access"}}`)
		return
	}
	switch r.URL.Path {
	case "/subscriptions/" + testSub + "/providers/Microsoft.EventHub/namespaces":
		writeJSON(w, 200, namespacesJSON)
	case "/subscriptions/" + testSub + "/resourceGroups/" + testRG + "/providers/Microsoft.EventHub/namespaces":
		writeJSON(w, 200, `{"value":[`+salesNS+`]}`)
	case nsBase + "/eventhubs":
		writeJSON(w, 200, fmt.Sprintf(hubsJSON, nsBase, nsBase))
	case nsBase + "/eventhubs/orders/consumergroups":
		writeJSON(w, 200, `{"value":[{"name":"$Default","properties":{"createdAt":"2026-03-02T02:45:55.877Z","updatedAt":"2026-03-02T02:45:55.877Z"}},{"name":"billing","properties":{"createdAt":"2026-03-05T00:00:00Z","userMetadata":"owned by billing"}}]}`)
	case nsBase + "/eventhubs/clicks.v1/consumergroups":
		writeJSON(w, 200, `{"value":[{"name":"$Default","properties":{"createdAt":"2026-03-03T00:00:00Z"}}]}`)
	case nsBase + "/schemagroups":
		writeJSON(w, 200, `{"value":[{"name":"payments","properties":{"updatedAtUtc":"2026-10-13T03:08:11Z","createdAtUtc":"2026-10-13T03:08:11.1671879Z","eTag":"51dd","groupProperties":{},"schemaCompatibility":"Forward","schemaType":"Avro"}}]}`)
	case "/subscriptions/" + testSub + "/resourceGroups/rg-other/providers/Microsoft.EventHub/namespaces/basic-eh/eventhubs":
		writeJSON(w, 200, `{"value":[]}`)
	default:
		writeJSON(w, 404, `{"error":{"code":"NotFound","message":"no route `+r.URL.Path+`"}}`)
	}
}

const paymentSchema = `{"type":"record","name":"Payment","namespace":"com.example","fields":[{"name":"id","type":"string","doc":"Payment ID"},{"name":"amount","type":{"type":"bytes","logicalType":"decimal","precision":10,"scale":2}},{"name":"note","type":["null","string"],"default":null},{"name":"payer","type":{"type":"record","name":"Payer","fields":[{"name":"email","type":"string"}]}},{"name":"tags","type":{"type":"array","items":"string"}}]}`

func (f *fake) serveRegistry(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("Authorization") != "Bearer "+testDPTok {
		writeJSON(w, 401, `{"error":{"code":"Unauthorized","message":"bad token"}}`)
		return
	}
	if r.URL.Query().Get("api-version") != schemaRegistryVersion {
		writeJSON(w, 400, `{"error":{"code":"BadRequest","message":"bad api-version"}}`)
		return
	}
	f.schemaHits++
	switch r.URL.EscapedPath() {
	case "/registry/$schemaGroups/payments/schemas/payment":
		w.Header().Set("Content-Type", "application/json; serialization=Avro")
		w.Header().Set("Schema-Id", "b489dc4916744e3db72dda8f9693f392")
		w.Header().Set("Schema-Version", "3")
		w.WriteHeader(200)
		_, _ = io.WriteString(w, paymentSchema)
	default:
		writeJSON(w, 404, `{"error":{"code":"ItemNotFound","message":"Schema not found"}}`)
	}
}

// fakeReader stands in for the AMQP management node.
type fakeReader struct {
	hubs       map[string]hubInfo
	partitions map[string]partitionInfo
	closed     bool
}

func (r *fakeReader) hub(_ context.Context, name string) (*hubInfo, error) {
	h, ok := r.hubs[name]
	if !ok {
		return nil, fmt.Errorf("reading event hub %s: amqp: not-found", name)
	}
	return &h, nil
}

func (r *fakeReader) partition(_ context.Context, hub, id string) (*partitionInfo, error) {
	p, ok := r.partitions[hub+"/"+id]
	if !ok {
		return nil, fmt.Errorf("reading partition %s of %s: not-found", id, hub)
	}
	return &p, nil
}

func (r *fakeReader) close(context.Context) { r.closed = true }

func newFakeReader() *fakeReader {
	return &fakeReader{
		hubs: map[string]hubInfo{
			"orders":    {Name: "orders", CreatedOn: time.Date(2026, 12, 20, 8, 0, 0, 0, time.UTC), PartitionIDs: []string{"0", "1"}},
			"clicks.v1": {Name: "clicks.v1", CreatedOn: time.Date(2026, 12, 20, 8, 0, 1, 0, time.UTC), PartitionIDs: []string{"0"}},
		},
		partitions: map[string]partitionInfo{
			"orders/0":    {PartitionID: "0", BeginningSequenceNumber: 10, LastEnqueuedSequenceNumber: 19, LastEnqueuedOffset: 4096, LastEnqueuedOn: time.Date(2026, 12, 20, 8, 30, 0, 0, time.UTC)},
			"orders/1":    {PartitionID: "1", BeginningSequenceNumber: -1, LastEnqueuedSequenceNumber: -1, LastEnqueuedOffset: -1, IsEmpty: true},
			"clicks.v1/0": {PartitionID: "0", BeginningSequenceNumber: 0, LastEnqueuedSequenceNumber: 4},
		},
	}
}

func readerSource(r *fakeReader, gotNS *string) *Source {
	return &Source{readers: func(_ *Config, _ *client, ns string) (hubReader, error) {
		if gotNS != nil {
			*gotNS = ns
		}
		return r, nil
	}, now: func() time.Time { return time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC) }}
}

const emulatorCS = "Endpoint=sb://localhost;SharedAccessKeyName=RootManageSharedAccessKey;SharedAccessKey=SAS_KEY_VALUE;UseDevelopmentEmulator=true;"
