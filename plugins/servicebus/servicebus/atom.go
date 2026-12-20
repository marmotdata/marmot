package servicebus

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/xml"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// atomBackend reads one namespace through its own management endpoint, the Atom feed API the Service Bus administration clients use (azure-rest-api-specs, specification/servicebus/data-plane, 2021-05), signed with the connection string's shared access key. It is the path the Service Bus emulator serves, on its HTTP port, since the emulator has no Azure Resource Manager API.
type atomBackend struct {
	http      *http.Client
	base      string
	host      string
	namespace string
	keyName   string
	key       string
	signature string
	userAgent string
	sleep     func(context.Context, time.Duration) error
}

const (
	atomVersion  = "2021-05"
	atomPageSize = 100
	// sasLifetime is how long a signature the plugin makes stays valid.
	sasLifetime = time.Hour
)

// connString is a parsed Service Bus connection string.
type connString struct {
	Host      string
	KeyName   string
	Key       string
	Signature string
	Emulator  bool
	Entity    string
}

func parseConnString(cs string) connString {
	var out connString
	for _, part := range strings.Split(cs, ";") {
		k, v, ok := strings.Cut(strings.TrimSpace(part), "=")
		if !ok {
			continue
		}
		v = strings.TrimSpace(v)
		switch strings.ToLower(k) {
		case "endpoint":
			if i := strings.Index(v, "://"); i >= 0 {
				v = v[i+3:]
			}
			out.Host, _, _ = strings.Cut(v, "/")
		case "sharedaccesskeyname":
			out.KeyName = v
		case "sharedaccesskey":
			out.Key = v
		case "sharedaccesssignature":
			out.Signature = v
		case "usedevelopmentemulator":
			out.Emulator = strings.EqualFold(v, "true")
		case "entitypath":
			out.Entity = v
		}
	}
	return out
}

// baseURL is where the management endpoint answers: HTTPS on the namespace host, or plain HTTP on the emulator, whose management port defaults to 5300.
func (c connString) baseURL() string {
	if c.Emulator {
		host := c.Host
		if _, _, err := net.SplitHostPort(host); err != nil {
			host = net.JoinHostPort(host, "5300")
		}
		return "http://" + host
	}
	return "https://" + c.Host
}

func newAtomBackend(hc *http.Client, config *Config, userAgent string) *atomBackend {
	cs := parseConnString(config.ConnectionString)
	return &atomBackend{
		http: hc, base: cs.baseURL(), host: cs.Host, namespace: config.Namespace,
		keyName: cs.KeyName, key: cs.Key, signature: cs.Signature, userAgent: userAgent, sleep: sleepCtx,
	}
}

// sas signs a token for a resource URI with the shared access key, as https://learn.microsoft.com/azure/service-bus-messaging/service-bus-sas describes, or returns the signature the connection string carries.
func (b *atomBackend) sas(resource string) string {
	if b.signature != "" {
		return b.signature
	}
	expiry := strconv.FormatInt(time.Now().Add(sasLifetime).Unix(), 10)
	sr := url.QueryEscape(strings.ToLower(resource))
	mac := hmac.New(sha256.New, []byte(b.key))
	mac.Write([]byte(sr + "\n" + expiry))
	sig := url.QueryEscape(base64.StdEncoding.EncodeToString(mac.Sum(nil)))
	return "SharedAccessSignature sr=" + sr + "&sig=" + sig + "&se=" + expiry + "&skn=" + url.QueryEscape(b.keyName)
}

// escapePath escapes each segment of an entity path, keeping the slashes between them.
func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		parts[i] = url.PathEscape(s)
	}
	return strings.Join(parts, "/")
}

// do sends one request, retrying 429 and 503, and returns the body of a 2xx answer.
func (b *atomBackend) do(ctx context.Context, method, path string, body []byte, headers map[string]string) ([]byte, error) {
	for attempt := 0; ; attempt++ {
		var reader io.Reader
		if body != nil {
			reader = bytes.NewReader(body)
		}
		req, err := http.NewRequestWithContext(ctx, method, b.base+path, reader)
		if err != nil {
			return nil, fmt.Errorf("building the request: %w", err)
		}
		req.Header.Set("Authorization", b.sas(b.base+"/"))
		if b.userAgent != "" {
			req.Header.Set("User-Agent", b.userAgent)
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}
		resp, err := b.http.Do(req)
		if err != nil {
			return nil, fmt.Errorf("%s %s: %w", method, redactPath(path), err)
		}
		raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBody))
		resp.Body.Close()
		if err != nil {
			return nil, fmt.Errorf("%s %s: reading the response: %w", method, redactPath(path), err)
		}
		if (resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode == http.StatusServiceUnavailable) && attempt < maxRetries {
			if err := b.sleep(ctx, retryAfter(resp.Header.Get("Retry-After"), attempt)); err != nil {
				return nil, err
			}
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			e := &apiError{Status: resp.StatusCode}
			var body struct {
				Code   string `xml:"Code"`
				Detail string `xml:"Detail"`
			}
			if xml.Unmarshal(raw, &body) == nil {
				e.Code = body.Code
				// The detail ends with tracking ids that change with every call; the first sentence is what matters.
				e.Message, _, _ = strings.Cut(body.Detail, " TrackingId:")
			}
			return nil, fmt.Errorf("%s %s: %w", method, redactPath(path), e)
		}
		return raw, nil
	}
}

type atomFeed struct {
	Entries []atomEntry `xml:"entry"`
}

type atomEntry struct {
	Title   string `xml:"title"`
	Content struct {
		Inner []byte `xml:",innerxml"`
	} `xml:"content"`
}

type atomCounts struct {
	Active             *int64 `xml:"ActiveMessageCount"`
	DeadLetter         *int64 `xml:"DeadLetterMessageCount"`
	Scheduled          *int64 `xml:"ScheduledMessageCount"`
	Transfer           *int64 `xml:"TransferMessageCount"`
	TransferDeadLetter *int64 `xml:"TransferDeadLetterMessageCount"`
}

type atomDesc struct {
	Status                                    string      `xml:"Status"`
	LockDuration                              string      `xml:"LockDuration"`
	DefaultMessageTimeToLive                  string      `xml:"DefaultMessageTimeToLive"`
	AutoDeleteOnIdle                          string      `xml:"AutoDeleteOnIdle"`
	DuplicateDetectionHistoryTimeWindow       string      `xml:"DuplicateDetectionHistoryTimeWindow"`
	MaxSizeInMegabytes                        int64       `xml:"MaxSizeInMegabytes"`
	MaxMessageSizeInKilobytes                 int64       `xml:"MaxMessageSizeInKilobytes"`
	MaxDeliveryCount                          int         `xml:"MaxDeliveryCount"`
	RequiresSession                           bool        `xml:"RequiresSession"`
	RequiresDuplicateDetection                bool        `xml:"RequiresDuplicateDetection"`
	DeadLetteringOnMessageExpiration          bool        `xml:"DeadLetteringOnMessageExpiration"`
	DeadLetteringOnFilterEvaluationExceptions bool        `xml:"DeadLetteringOnFilterEvaluationExceptions"`
	EnablePartitioning                        bool        `xml:"EnablePartitioning"`
	EnableExpress                             bool        `xml:"EnableExpress"`
	EnableBatchedOperations                   bool        `xml:"EnableBatchedOperations"`
	SupportOrdering                           bool        `xml:"SupportOrdering"`
	ForwardTo                                 string      `xml:"ForwardTo"`
	ForwardDeadLetteredMessagesTo             string      `xml:"ForwardDeadLetteredMessagesTo"`
	CreatedAt                                 string      `xml:"CreatedAt"`
	UpdatedAt                                 string      `xml:"UpdatedAt"`
	MessageCount                              *int64      `xml:"MessageCount"`
	SizeInBytes                               *int64      `xml:"SizeInBytes"`
	CountDetails                              *atomCounts `xml:"CountDetails"`
}

func (d atomDesc) props() entityProps {
	return entityProps{
		Status: d.Status, LockDuration: d.LockDuration, DefaultMessageTimeToLive: d.DefaultMessageTimeToLive, AutoDeleteOnIdle: d.AutoDeleteOnIdle,
		DuplicateDetectionWindow: d.DuplicateDetectionHistoryTimeWindow, MaxSizeInMegabytes: d.MaxSizeInMegabytes, MaxMessageSizeInKilobytes: d.MaxMessageSizeInKilobytes,
		MaxDeliveryCount: d.MaxDeliveryCount, RequiresSession: d.RequiresSession, RequiresDuplicateDetection: d.RequiresDuplicateDetection,
		DeadLetteringOnExpiration: d.DeadLetteringOnMessageExpiration, DeadLetteringOnFilterErrors: d.DeadLetteringOnFilterEvaluationExceptions,
		EnablePartitioning: d.EnablePartitioning, EnableExpress: d.EnableExpress, EnableBatchedOperations: d.EnableBatchedOperations, SupportOrdering: d.SupportOrdering,
		ForwardTo: forwardTarget(d.ForwardTo), ForwardDeadLetteredTo: forwardTarget(d.ForwardDeadLetteredMessagesTo), CreatedAt: d.CreatedAt, UpdatedAt: d.UpdatedAt,
	}
}

type atomRuleDesc struct {
	Name   string `xml:"Name"`
	Filter struct {
		Type             string `xml:"http://www.w3.org/2001/XMLSchema-instance type,attr"`
		SQLExpression    string `xml:"SqlExpression"`
		CorrelationID    string `xml:"CorrelationId"`
		MessageID        string `xml:"MessageId"`
		To               string `xml:"To"`
		ReplyTo          string `xml:"ReplyTo"`
		Label            string `xml:"Label"`
		SessionID        string `xml:"SessionId"`
		ReplyToSessionID string `xml:"ReplyToSessionId"`
		ContentType      string `xml:"ContentType"`
		Properties       struct {
			Items []struct {
				Key   string `xml:"Key"`
				Value string `xml:"Value"`
			} `xml:"KeyValueOfstringanyType"`
		} `xml:"Properties"`
	} `xml:"Filter"`
	Action struct {
		Type          string `xml:"http://www.w3.org/2001/XMLSchema-instance type,attr"`
		SQLExpression string `xml:"SqlExpression"`
	} `xml:"Action"`
}

func (r atomRuleDesc) rule(name string) rule {
	out := rule{Name: name}
	if r.Name != "" {
		out.Name = r.Name
	}
	f := r.Filter
	switch strings.TrimPrefix(f.Type, "d2p1:") {
	case "CorrelationFilter":
		props := map[string]string{}
		for _, p := range f.Properties.Items {
			props[p.Key] = p.Value
		}
		out.Correlation = correlation(f.CorrelationID, f.MessageID, f.To, f.ReplyTo, f.Label, f.SessionID, f.ReplyToSessionID, f.ContentType, props)
	case "TrueFilter":
		out.SQL = "1=1"
	case "FalseFilter":
		out.SQL = "1=0"
	default:
		out.SQL = f.SQLExpression
	}
	if r.Action.Type != "EmptyRuleAction" {
		out.Action = r.Action.SQLExpression
	}
	return out
}

// list reads every page of a feed and decodes each entry's description.
func (b *atomBackend) list(ctx context.Context, path string, each func(title string, inner []byte) error) error {
	for skip := 0; ; skip += atomPageSize {
		if skip/atomPageSize >= maxPages {
			return fmt.Errorf("GET %s: more than %d pages", path, maxPages)
		}
		raw, err := b.do(ctx, http.MethodGet, fmt.Sprintf("%s?$skip=%d&$top=%d&api-version=%s", path, skip, atomPageSize, atomVersion), nil, nil)
		if err != nil {
			return err
		}
		var feed atomFeed
		if err := xml.Unmarshal(raw, &feed); err != nil {
			return fmt.Errorf("GET %s: decoding the feed: %w", path, err)
		}
		for _, e := range feed.Entries {
			if err := each(e.Title, e.Content.Inner); err != nil {
				return fmt.Errorf("GET %s: decoding %s: %w", path, e.Title, err)
			}
		}
		if len(feed.Entries) < atomPageSize {
			return nil
		}
	}
}

type atomNamespaceInfo struct {
	CreatedTime  string `xml:"CreatedTime"`
	MessagingSKU string `xml:"MessagingSKU"`
	Name         string `xml:"Name"`
}

// namespaces returns the connection string's namespace, with what its $namespaceinfo says.
func (b *atomBackend) namespaces(ctx context.Context) ([]nsInfo, error) {
	raw, err := b.do(ctx, http.MethodGet, "/$namespaceinfo?api-version="+atomVersion, nil, nil)
	if err != nil {
		return nil, fmt.Errorf("reading the namespace: %w", err)
	}
	var entry atomEntry
	if err := xml.Unmarshal(raw, &entry); err != nil {
		return nil, fmt.Errorf("reading the namespace: %w", err)
	}
	var info atomNamespaceInfo
	if err := xml.Unmarshal(entry.Content.Inner, &info); err != nil {
		return nil, fmt.Errorf("reading the namespace: %w", err)
	}
	return []nsInfo{{Name: b.namespace, SKU: info.MessagingSKU, CreatedAt: info.CreatedTime, Endpoint: "sb://" + b.host + "/"}}, nil
}

func (b *atomBackend) read(ctx context.Context, ns nsInfo) (*nsContents, error) {
	out := &nsContents{Namespace: ns}
	err := b.list(ctx, "/$Resources/Queues", func(title string, inner []byte) error {
		var d atomDesc
		if err := xml.Unmarshal(inner, &d); err != nil {
			return err
		}
		out.Queues = append(out.Queues, queue{Name: title, Props: d.props()})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("listing the queues of namespace %s: %w", ns.Name, err)
	}
	err = b.list(ctx, "/$Resources/Topics", func(title string, inner []byte) error {
		var d atomDesc
		if err := xml.Unmarshal(inner, &d); err != nil {
			return err
		}
		out.Topics = append(out.Topics, topic{Name: title, Props: d.props()})
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("listing the topics of namespace %s: %w", ns.Name, err)
	}
	for i := range out.Topics {
		t := &out.Topics[i]
		err := b.list(ctx, "/"+escapePath(t.Name)+"/Subscriptions", func(title string, inner []byte) error {
			var d atomDesc
			if err := xml.Unmarshal(inner, &d); err != nil {
				return err
			}
			t.Subscriptions = append(t.Subscriptions, subscription{Name: title, Props: d.props()})
			return nil
		})
		if err != nil {
			return nil, fmt.Errorf("listing the subscriptions of topic %s/%s: %w", ns.Name, t.Name, err)
		}
		for j := range t.Subscriptions {
			s := &t.Subscriptions[j]
			err := b.list(ctx, "/"+escapePath(t.Name)+"/Subscriptions/"+url.PathEscape(s.Name)+"/Rules", func(title string, inner []byte) error {
				var d atomRuleDesc
				if err := xml.Unmarshal(inner, &d); err != nil {
					return err
				}
				s.Rules = append(s.Rules, d.rule(title))
				return nil
			})
			if err != nil {
				return nil, fmt.Errorf("listing the rules of subscription %s/%s/%s: %w", ns.Name, t.Name, s.Name, err)
			}
		}
	}
	return out, nil
}

// get reads one entity's entry; enrich asks for its message counts.
func (b *atomBackend) get(ctx context.Context, e entityRef, enrich bool) ([]byte, error) {
	q := "?api-version=" + atomVersion
	if enrich {
		q += "&enrich=true"
	}
	raw, err := b.do(ctx, http.MethodGet, "/"+escapePath(e.path())+q, nil, nil)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", e.path(), err)
	}
	var entry atomEntry
	if err := xml.Unmarshal(raw, &entry); err != nil || len(entry.Content.Inner) == 0 {
		// Service Bus answers an entity that does not exist with an empty feed, not 404.
		return nil, fmt.Errorf("reading %s: %w", e.path(), &apiError{Status: http.StatusNotFound, Code: "NotFound", Message: "no such entity"})
	}
	return entry.Content.Inner, nil
}

func (b *atomBackend) desc(ctx context.Context, e entityRef, enrich bool) (*atomDesc, error) {
	inner, err := b.get(ctx, e, enrich)
	if err != nil {
		return nil, err
	}
	var d atomDesc
	if err := xml.Unmarshal(inner, &d); err != nil {
		return nil, fmt.Errorf("reading %s: %w", e.path(), err)
	}
	return &d, nil
}

func (b *atomBackend) runtime(ctx context.Context, _ nsInfo, e entityRef) (*runtimeInfo, error) {
	d, err := b.desc(ctx, e, true)
	if err != nil {
		return nil, err
	}
	out := &runtimeInfo{Status: d.Status, MessageCount: d.MessageCount, SizeInBytes: d.SizeInBytes}
	if c := d.CountDetails; c != nil {
		out.Active, out.DeadLetter, out.Scheduled, out.Transfer, out.TransferDeadLetter = c.Active, c.DeadLetter, c.Scheduled, c.Transfer, c.TransferDeadLetter
	}
	return out, nil
}

func (b *atomBackend) state(ctx context.Context, _ nsInfo, e entityRef) (*entityState, error) {
	d, err := b.desc(ctx, e, false)
	if err != nil {
		return nil, err
	}
	return &entityState{Status: d.Status, UpdatedAt: d.UpdatedAt}, nil
}

var (
	descPattern     = regexp.MustCompile(`(?s)<(QueueDescription|SubscriptionDescription)\b.*</(QueueDescription|SubscriptionDescription)>`)
	statusPattern   = regexp.MustCompile(`<Status>[^<]*</Status>`)
	countsPattern   = regexp.MustCompile(`(?s)<CountDetails\b[^>]*(?:/>|>.*?</CountDetails>)`)
	forwardPattern  = regexp.MustCompile(`<(ForwardTo|ForwardDeadLetteredMessagesTo)>([^<]*)</(?:ForwardTo|ForwardDeadLetteredMessagesTo)>`)
	readOnlyPattern = regexp.MustCompile(`<(?:SizeInBytes|MessageCount|CreatedAt|UpdatedAt|AccessedAt|EntityAvailabilityStatus)>[^<]*</(?:SizeInBytes|MessageCount|CreatedAt|UpdatedAt|AccessedAt|EntityAvailabilityStatus)>`)
)

// setStatus writes the entity's own description back with its status changed. The PUT replaces the whole entity, so the description is sent back as Service Bus gave it, less what it reports but does not take: counts, sizes and times. A forward destination is sent as an absolute URL, with a signature for it in the supplementary authorization header Service Bus asks for.
func (b *atomBackend) setStatus(ctx context.Context, _ nsInfo, e entityRef, status string) error {
	inner, err := b.get(ctx, e, false)
	if err != nil {
		return err
	}
	desc := descPattern.Find(inner)
	if desc == nil || !statusPattern.Match(desc) {
		return fmt.Errorf("reading %s: the answer carried no description with a status", e.path())
	}
	desc = statusPattern.ReplaceAll(desc, []byte("<Status>"+status+"</Status>"))
	desc = countsPattern.ReplaceAll(desc, nil)
	desc = readOnlyPattern.ReplaceAll(desc, nil)
	headers := map[string]string{"Content-Type": "application/atom+xml;type=entry;charset=utf-8", "If-Match": "*"}
	var ferr error
	desc = forwardPattern.ReplaceAllFunc(desc, func(m []byte) []byte {
		sub := forwardPattern.FindSubmatch(m)
		name := forwardTarget(xmlUnescape(string(sub[2])))
		if name == "" {
			return m
		}
		target := b.base + "/" + escapePath(name)
		header := "ServiceBusSupplementaryAuthorization"
		if string(sub[1]) == "ForwardDeadLetteredMessagesTo" {
			header = "ServiceBusDlqSupplementaryAuthorization"
		}
		headers[header] = b.sas(target)
		var esc bytes.Buffer
		if err := xml.EscapeText(&esc, []byte(target)); err != nil {
			ferr = err
		}
		return []byte("<" + string(sub[1]) + ">" + esc.String() + "</" + string(sub[1]) + ">")
	})
	if ferr != nil {
		return ferr
	}
	body := append([]byte(`<entry xmlns="http://www.w3.org/2005/Atom"><content type="application/xml">`), desc...)
	body = append(body, []byte(`</content></entry>`)...)
	if _, err := b.do(ctx, http.MethodPut, "/"+escapePath(e.path())+"?api-version="+atomVersion, body, headers); err != nil {
		return fmt.Errorf("changing the status of %s: %w", e.path(), err)
	}
	return nil
}

func xmlUnescape(s string) string {
	var out struct {
		V string `xml:",chardata"`
	}
	if err := xml.Unmarshal([]byte("<v>"+s+"</v>"), &out); err != nil {
		return s
	}
	return out.V
}
