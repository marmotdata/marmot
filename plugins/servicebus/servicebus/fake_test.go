package servicebus

import (
	"encoding/json"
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

// The fake answers the Entra ID token endpoint and the Azure Resource Manager routes the plugin calls, in the shapes of the Microsoft.ServiceBus 2024-01-01 REST API examples, and a namespace's Atom management endpoint, in the shapes of the Service Bus data plane 2021-05 specification and what the Service Bus emulator answers.

const (
	testTenant = "0b7a3c5e-1111-4222-8333-944455556666"
	testClient = "6f1d2e3c-aaaa-4bbb-8ccc-ddddeeeeffff"
	testSecret = "s3cr3t-value"
	testToken  = "eyJ.fake.arm"
	testSub    = "12345678-1234-1234-1234-123456789012"
	testRG     = "rg-messaging"
	testNS     = "Sales-SB"
	testKey    = "c2VjcmV0LWtleQ=="
)

var nsBase = "/subscriptions/" + testSub + "/resourceGroups/" + testRG + "/providers/Microsoft.ServiceBus/namespaces/" + testNS

const nsJSON = `{"value":[{"sku":{"name":"Premium","tier":"Premium"},"id":"/subscriptions/` + testSub + `/resourceGroups/` + testRG + `/providers/Microsoft.ServiceBus/namespaces/Sales-SB","name":"Sales-SB","type":"Microsoft.ServiceBus/Namespaces","location":"North Europe","tags":{},"properties":{"provisioningState":"Succeeded","status":"Active","createdAt":"2026-02-01T10:00:00Z","updatedAt":"2026-12-01T10:00:00Z","serviceBusEndpoint":"https://Sales-SB.servicebus.windows.net:443/","minimumTlsVersion":"1.2","disableLocalAuth":true,"zoneRedundant":true,"publicNetworkAccess":"Enabled"}}]}`

func armQueue(name, extra string) string {
	return `{"id":"` + nsBase + `/queues/` + name + `","name":"` + name + `","type":"Microsoft.ServiceBus/Namespaces/Queues","properties":{"lockDuration":"PT1M","maxSizeInMegabytes":1024,"maxMessageSizeInKilobytes":1024,"requiresDuplicateDetection":true,"requiresSession":false,"defaultMessageTimeToLive":"P14D","duplicateDetectionHistoryTimeWindow":"PT10M","maxDeliveryCount":5,"sizeInBytes":512,"messageCount":7,"status":"Active","autoDeleteOnIdle":"P10675199DT2H48M5.4775807S","enablePartitioning":false,"enableExpress":false,"deadLetteringOnMessageExpiration":true,"enableBatchedOperations":true,"createdAt":"2026-02-02T00:00:00Z","updatedAt":"2026-11-02T00:00:00Z","accessedAt":"2026-12-19T23:59:59Z","countDetails":{"activeMessageCount":5,"deadLetterMessageCount":2,"scheduledMessageCount":0,"transferMessageCount":0,"transferDeadLetterMessageCount":0}` + extra + `}}`
}

type fake struct {
	t   *testing.T
	srv *httptest.Server

	mu       sync.Mutex
	requests []string
	agents   []string
	failPath string
	// ordersStatus and ordersUpdated are the orders queue's status and last change, which PUT moves.
	ordersStatus  string
	ordersUpdated string
	puts          map[string]string
	putHeaders    map[string]http.Header
	// deadLetters is the dead-letter count the orders queue reports.
	deadLetters []int64
	polls       int
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, ordersStatus: "Active", ordersUpdated: "2026-11-02T00:00:00Z", puts: map[string]string{}, putHeaders: map[string]http.Header{}}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) source() *Source {
	return &Source{loginBase: f.srv.URL + "/login", apiBase: f.srv.URL, watchInterval: time.Millisecond, now: func() time.Time { return time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC) }}
}

func secretConfig(extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"tenant_id": testTenant, "client_id": testClient, "client_secret": testSecret, "subscription_id": testSub}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

// atomConfig points a connection string at the fake as the emulator would be addressed: plain HTTP on the management port.
func (f *fake) atomConfig(extra map[string]any) pluginsdk.RawConfig {
	host := strings.TrimPrefix(f.srv.URL, "http://")
	c := pluginsdk.RawConfig{"connection_string": "Endpoint=sb://" + host + ";SharedAccessKeyName=RootManageSharedAccessKey;SharedAccessKey=" + testKey + ";UseDevelopmentEmulator=true;", "namespace": "sbemulatorns"}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

func writeBody(w http.ResponseWriter, status int, contentType, body string) {
	w.Header().Set("Content-Type", contentType)
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body) //nolint:gosec // G705: a test fake writing its own fixtures
}

func writeJSON(w http.ResponseWriter, status int, body string) {
	writeBody(w, status, "application/json", body)
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests = append(f.requests, r.Method+" "+r.URL.Path)
	body, _ := io.ReadAll(r.Body)
	if r.URL.Path == "/login/"+testTenant+"/oauth2/v2.0/token" {
		form, _ := url.ParseQuery(string(body))
		if form.Get("client_secret") != testSecret || form.Get("client_id") != testClient || form.Get("scope") != armScope {
			writeJSON(w, 401, `{"error":"invalid_client","error_description":"bad secret `+form.Get("client_secret")+`"}`)
			return
		}
		writeJSON(w, 200, `{"token_type":"Bearer","expires_in":3599,"access_token":"`+testToken+`"}`)
		return
	}
	if strings.HasPrefix(r.URL.Path, "/subscriptions/") {
		f.serveARM(w, r, body)
		return
	}
	f.serveAtom(w, r, body)
}

func (f *fake) serveARM(w http.ResponseWriter, r *http.Request, body []byte) {
	if r.Header.Get("Authorization") != "Bearer "+testToken {
		writeJSON(w, 401, `{"error":{"code":"InvalidAuthenticationToken","message":"bad token"}}`)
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
	orders := func() string {
		dl := int64(2)
		if len(f.deadLetters) > 0 {
			dl = f.deadLetters[min(f.polls, len(f.deadLetters)-1)]
			f.polls++
		}
		q := armQueue("orders", `,"forwardDeadLetteredMessagesTo":"orders-dlq","newSetting":"kept"`)
		q = strings.Replace(q, `"deadLetterMessageCount":2`, fmt.Sprintf(`"deadLetterMessageCount":%d`, dl), 1)
		q = strings.Replace(q, `"status":"Active"`, `"status":"`+f.ordersStatus+`"`, 1)
		return strings.Replace(q, `"updatedAt":"2026-11-02T00:00:00Z"`, `"updatedAt":"`+f.ordersUpdated+`"`, 1)
	}
	switch {
	case r.URL.Path == "/subscriptions/"+testSub+"/providers/Microsoft.ServiceBus/namespaces",
		r.URL.Path == "/subscriptions/"+testSub+"/resourceGroups/"+testRG+"/providers/Microsoft.ServiceBus/namespaces":
		writeJSON(w, 200, nsJSON)
	case r.URL.Path == nsBase+"/queues":
		writeJSON(w, 200, `{"value":[`+orders()+`,`+armQueue("orders-dlq", "")+`]}`)
	case r.URL.Path == nsBase+"/queues/orders" && r.Method == http.MethodGet:
		writeJSON(w, 200, orders())
	case r.URL.Path == nsBase+"/queues/orders" && r.Method == http.MethodPut:
		f.puts[r.URL.Path] = string(body)
		var put struct {
			Properties map[string]any `json:"properties"`
		}
		_ = json.Unmarshal(body, &put)
		f.ordersStatus, _ = put.Properties["status"].(string)
		f.ordersUpdated = "2026-12-20T09:00:00Z"
		writeJSON(w, 200, orders())
	case r.URL.Path == nsBase+"/topics":
		writeJSON(w, 200, `{"value":[{"id":"`+nsBase+`/topics/events","name":"events","properties":{"defaultMessageTimeToLive":"P10675199DT2H48M5.4775807S","maxSizeInMegabytes":5120,"requiresDuplicateDetection":false,"duplicateDetectionHistoryTimeWindow":"PT10M","enableBatchedOperations":true,"sizeInBytes":0,"status":"Active","supportOrdering":true,"autoDeleteOnIdle":"P10675199DT2H48M5.4775807S","enablePartitioning":false,"enableExpress":false,"createdAt":"2026-02-03T00:00:00Z","subscriptionCount":2}}]}`)
	case r.URL.Path == nsBase+"/topics/events/subscriptions":
		writeJSON(w, 200, `{"value":[{"name":"billing","properties":{"lockDuration":"PT30S","requiresSession":false,"defaultMessageTimeToLive":"P10675199DT2H48M5.4775807S","deadLetteringOnMessageExpiration":false,"deadLetteringOnFilterEvaluationExceptions":true,"messageCount":0,"maxDeliveryCount":10,"status":"Active","createdAt":"2026-02-04T00:00:00Z","autoDeleteOnIdle":"P10675199DT2H48M5.4775807S","forwardTo":"orders"}},{"name":"audit","properties":{"lockDuration":"PT1M","maxDeliveryCount":3,"status":"ReceiveDisabled","createdAt":"2026-02-05T00:00:00Z","forwardDeadLetteredMessagesTo":"https://sales-sb.servicebus.windows.net/orders-dlq"}}]}`)
	case r.URL.Path == nsBase+"/topics/events/subscriptions/billing/rules":
		writeJSON(w, 200, `{"value":[{"name":"eu","properties":{"action":{"sqlExpression":"SET priority = 'high'"},"filterType":"SqlFilter","sqlFilter":{"sqlExpression":"region = 'eu'","compatibilityLevel":20}}}]}`)
	case r.URL.Path == nsBase+"/topics/events/subscriptions/audit/rules":
		writeJSON(w, 200, `{"value":[{"name":"json","properties":{"action":{},"filterType":"CorrelationFilter","correlationFilter":{"contentType":"application/json","label":"audit","properties":{"tenant":"eu"}}}},{"name":"$Default","properties":{"action":{},"filterType":"SqlFilter","sqlFilter":{"sqlExpression":"1=1","compatibilityLevel":20}}}]}`)
	case r.URL.Path == nsBase+"/topics/events/subscriptions/billing":
		writeJSON(w, 200, `{"name":"billing","properties":{"status":"Active","updatedAt":"2026-02-04T00:00:00Z","messageCount":3,"countDetails":{"activeMessageCount":3,"deadLetterMessageCount":0,"scheduledMessageCount":0,"transferMessageCount":0,"transferDeadLetterMessageCount":0}}}`)
	default:
		writeJSON(w, 404, `{"error":{"code":"NotFound","message":"no route `+r.URL.Path+`"}}`)
	}
}

const sbNS = `xmlns="http://schemas.microsoft.com/netservices/2010/10/servicebus/connect" xmlns:i="http://www.w3.org/2001/XMLSchema-instance"`

func atomFeedOf(entries ...string) string {
	return `<feed xmlns="http://www.w3.org/2005/Atom"><title type="text">Feed</title>` + strings.Join(entries, "") + `</feed>`
}

func atomEntryOf(title, content string) string {
	return `<entry><id>x</id><title type="text">` + title + `</title><content type="application/xml">` + content + `</content></entry>`
}

func (f *fake) atomQueueOrders() string {
	return `<QueueDescription ` + sbNS + `><LockDuration>PT1M</LockDuration><MaxSizeInMegabytes>100</MaxSizeInMegabytes><RequiresDuplicateDetection>false</RequiresDuplicateDetection><RequiresSession>false</RequiresSession><DefaultMessageTimeToLive>PT1H</DefaultMessageTimeToLive><DeadLetteringOnMessageExpiration>true</DeadLetteringOnMessageExpiration><DuplicateDetectionHistoryTimeWindow>PT20S</DuplicateDetectionHistoryTimeWindow><MaxDeliveryCount>3</MaxDeliveryCount><EnableBatchedOperations>true</EnableBatchedOperations><SizeInBytes>0</SizeInBytes><MessageCount>4</MessageCount><Status>` + f.ordersStatus + `</Status><CreatedAt>2026-12-20T08:00:00.033</CreatedAt><UpdatedAt>` + f.ordersUpdated + `</UpdatedAt><AutoDeleteOnIdle>P10675199DT2H48M5.4775807S</AutoDeleteOnIdle><EnablePartitioning>false</EnablePartitioning><CountDetails xmlns:d2p1="http://schemas.microsoft.com/netservices/2011/06/servicebus"><d2p1:ActiveMessageCount>3</d2p1:ActiveMessageCount><d2p1:DeadLetterMessageCount>1</d2p1:DeadLetterMessageCount><d2p1:ScheduledMessageCount>0</d2p1:ScheduledMessageCount><d2p1:TransferMessageCount>0</d2p1:TransferMessageCount><d2p1:TransferDeadLetterMessageCount>0</d2p1:TransferDeadLetterMessageCount></CountDetails><EntityAvailabilityStatus>Available</EntityAvailabilityStatus><ForwardDeadLetteredMessagesTo>sb://sbemulatorns/orders-dlq</ForwardDeadLetteredMessagesTo><EnableExpress>false</EnableExpress></QueueDescription>`
}

const atomQueueDLQ = `<QueueDescription ` + sbNS + `><LockDuration>PT1M</LockDuration><MaxSizeInMegabytes>100</MaxSizeInMegabytes><MaxDeliveryCount>10</MaxDeliveryCount><Status>Active</Status><CreatedAt>2026-12-20T08:00:00.5</CreatedAt><AutoDeleteOnIdle>P10675199DT2H48M5.4775807S</AutoDeleteOnIdle><DefaultMessageTimeToLive>PT1H</DefaultMessageTimeToLive></QueueDescription>`

func (f *fake) serveAtom(w http.ResponseWriter, r *http.Request, body []byte) {
	auth := r.Header.Get("Authorization")
	if !strings.HasPrefix(auth, "SharedAccessSignature sr=") || !strings.Contains(auth, "&skn=RootManageSharedAccessKey") {
		writeBody(w, 401, "application/xml", `<Error><Code>401</Code><Detail>MissingToken: The authorization header was not found. TrackingId:abc</Detail></Error>`)
		return
	}
	if r.URL.Query().Get("api-version") != atomVersion {
		writeBody(w, 400, "application/xml", `<Error><Code>400</Code><Detail>bad api-version</Detail></Error>`)
		return
	}
	f.agents = append(f.agents, r.Header.Get("User-Agent"))
	xmlOK := func(s string) { writeBody(w, 200, "application/atom+xml;type=feed;charset=utf-8", s) }
	switch {
	case r.URL.Path == "/$namespaceinfo":
		xmlOK(`<entry xmlns="http://www.w3.org/2005/Atom"><title type="text">sbemulatorns</title><content type="application/xml"><NamespaceInfo ` + sbNS + `><CreatedTime>2026-12-20T08:00:00.72Z</CreatedTime><MessagingSKU>Standard</MessagingSKU><Name>sbemulatorns</Name></NamespaceInfo></content></entry>`)
	case r.URL.Path == "/$Resources/Queues":
		if r.URL.Query().Get("$skip") != "0" {
			xmlOK(atomFeedOf())
			return
		}
		xmlOK(atomFeedOf(atomEntryOf("orders", f.atomQueueOrders()), atomEntryOf("orders-dlq", atomQueueDLQ)))
	case r.URL.Path == "/$Resources/Topics":
		xmlOK(atomFeedOf(atomEntryOf("events", `<TopicDescription `+sbNS+`><DefaultMessageTimeToLive>PT1H</DefaultMessageTimeToLive><MaxSizeInMegabytes>100</MaxSizeInMegabytes><Status>Active</Status><CreatedAt>2026-12-20T08:00:00.59</CreatedAt><SupportOrdering>true</SupportOrdering><AutoDeleteOnIdle>P10675199DT2H48M5.4775807S</AutoDeleteOnIdle></TopicDescription>`)))
	case r.URL.Path == "/events/Subscriptions":
		xmlOK(atomFeedOf(atomEntryOf("billing", `<SubscriptionDescription `+sbNS+`><LockDuration>PT1M</LockDuration><DefaultMessageTimeToLive>PT1H</DefaultMessageTimeToLive><DeadLetteringOnFilterEvaluationExceptions>true</DeadLetteringOnFilterEvaluationExceptions><MaxDeliveryCount>3</MaxDeliveryCount><Status>Active</Status><ForwardTo>orders</ForwardTo><CreatedAt>2026-12-20T08:00:09.1468017Z</CreatedAt><AutoDeleteOnIdle>P10675199DT2H48M5.4775807S</AutoDeleteOnIdle></SubscriptionDescription>`)))
	case r.URL.Path == "/events/Subscriptions/billing/Rules":
		xmlOK(atomFeedOf(
			atomEntryOf("eu", `<RuleDescription `+sbNS+`><Filter i:type="SqlFilter"><SqlExpression>region = 'eu'</SqlExpression><CompatibilityLevel>20</CompatibilityLevel></Filter><Action i:type="SqlRuleAction"><SqlExpression>SET priority = 'high'</SqlExpression></Action><Name>eu</Name></RuleDescription>`),
			atomEntryOf("json", `<RuleDescription `+sbNS+`><Filter i:type="CorrelationFilter"><ContentType>application/json</ContentType><Label>audit</Label><Properties><KeyValueOfstringanyType><Key>tenant</Key><Value i:type="d6p1:string" xmlns:d6p1="http://www.w3.org/2001/XMLSchema">eu</Value></KeyValueOfstringanyType></Properties></Filter><Action i:type="EmptyRuleAction"/><Name>json</Name></RuleDescription>`),
			atomEntryOf("$Default", `<RuleDescription `+sbNS+`><Filter i:type="TrueFilter"><SqlExpression>1=1</SqlExpression></Filter><Action i:type="EmptyRuleAction"/><Name>$Default</Name></RuleDescription>`)))
	case r.URL.Path == "/orders" && r.Method == http.MethodGet:
		xmlOK(`<entry xmlns="http://www.w3.org/2005/Atom"><title type="text">orders</title><content type="application/xml">` + f.atomQueueOrders() + `</content></entry>`)
	case r.URL.Path == "/orders" && r.Method == http.MethodPut:
		f.puts[r.URL.Path] = string(body)
		f.putHeaders[r.URL.Path] = r.Header.Clone()
		if r.Header.Get("If-Match") != "*" {
			writeBody(w, 409, "application/xml", `<Error><Code>409</Code><Detail>exists</Detail></Error>`)
			return
		}
		if strings.Contains(string(body), "<ForwardDeadLetteredMessagesTo>") && r.Header.Get("ServiceBusDlqSupplementaryAuthorization") == "" {
			writeBody(w, 401, "application/xml", `<Error><Code>401</Code><Detail>MissingToken. TrackingId:x</Detail></Error>`)
			return
		}
		switch {
		case strings.Contains(string(body), "<Status>Disabled</Status>"):
			f.ordersStatus = "Disabled"
		case strings.Contains(string(body), "<Status>Active</Status>"):
			f.ordersStatus = "Active"
		}
		f.ordersUpdated = "2026-12-20T09:00:00Z"
		xmlOK(`<entry xmlns="http://www.w3.org/2005/Atom"><content type="application/xml">` + f.atomQueueOrders() + `</content></entry>`)
	case r.URL.Path == "/missing":
		// Service Bus answers an entity that does not exist with an empty feed.
		xmlOK(atomFeedOf())
	default:
		writeBody(w, 404, "application/xml", `<Error><Code>404</Code><Detail>no route `+r.URL.Path+`</Detail></Error>`)
	}
}
