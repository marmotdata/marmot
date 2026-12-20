package servicebus

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// armBackend reads namespaces through Azure Resource Manager, with the shapes of the Microsoft.ServiceBus 2024-01-01 REST API (azure-rest-api-specs, specification/servicebus/resource-manager).
type armBackend struct {
	c              *client
	resourceGroups []string
	names          []string
}

type armNamespace struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Location string `json:"location"`
	SKU      *struct {
		Name string `json:"name"`
	} `json:"sku"`
	Properties struct {
		ProvisioningState   string `json:"provisioningState"`
		Status              string `json:"status"`
		CreatedAt           string `json:"createdAt"`
		ServiceBusEndpoint  string `json:"serviceBusEndpoint"`
		ZoneRedundant       bool   `json:"zoneRedundant"`
		MinimumTLSVersion   string `json:"minimumTlsVersion"`
		PublicNetworkAccess string `json:"publicNetworkAccess"`
		DisableLocalAuth    bool   `json:"disableLocalAuth"`
	} `json:"properties"`
}

type armCounts struct {
	ActiveMessageCount             *int64 `json:"activeMessageCount"`
	DeadLetterMessageCount         *int64 `json:"deadLetterMessageCount"`
	ScheduledMessageCount          *int64 `json:"scheduledMessageCount"`
	TransferMessageCount           *int64 `json:"transferMessageCount"`
	TransferDeadLetterMessageCount *int64 `json:"transferDeadLetterMessageCount"`
}

type armEntityProps struct {
	Status                                    string     `json:"status"`
	LockDuration                              string     `json:"lockDuration"`
	DefaultMessageTimeToLive                  string     `json:"defaultMessageTimeToLive"`
	AutoDeleteOnIdle                          string     `json:"autoDeleteOnIdle"`
	DuplicateDetectionHistoryTimeWindow       string     `json:"duplicateDetectionHistoryTimeWindow"`
	MaxSizeInMegabytes                        int64      `json:"maxSizeInMegabytes"`
	MaxMessageSizeInKilobytes                 int64      `json:"maxMessageSizeInKilobytes"`
	MaxDeliveryCount                          int        `json:"maxDeliveryCount"`
	RequiresSession                           bool       `json:"requiresSession"`
	RequiresDuplicateDetection                bool       `json:"requiresDuplicateDetection"`
	DeadLetteringOnMessageExpiration          bool       `json:"deadLetteringOnMessageExpiration"`
	DeadLetteringOnFilterEvaluationExceptions bool       `json:"deadLetteringOnFilterEvaluationExceptions"`
	EnablePartitioning                        bool       `json:"enablePartitioning"`
	EnableExpress                             bool       `json:"enableExpress"`
	EnableBatchedOperations                   bool       `json:"enableBatchedOperations"`
	SupportOrdering                           bool       `json:"supportOrdering"`
	ForwardTo                                 string     `json:"forwardTo"`
	ForwardDeadLetteredMessagesTo             string     `json:"forwardDeadLetteredMessagesTo"`
	CreatedAt                                 string     `json:"createdAt"`
	UpdatedAt                                 string     `json:"updatedAt"`
	MessageCount                              *int64     `json:"messageCount"`
	SizeInBytes                               *int64     `json:"sizeInBytes"`
	CountDetails                              *armCounts `json:"countDetails"`
}

func (p armEntityProps) props() entityProps {
	return entityProps{
		Status: p.Status, LockDuration: p.LockDuration, DefaultMessageTimeToLive: p.DefaultMessageTimeToLive, AutoDeleteOnIdle: p.AutoDeleteOnIdle,
		DuplicateDetectionWindow: p.DuplicateDetectionHistoryTimeWindow, MaxSizeInMegabytes: p.MaxSizeInMegabytes, MaxMessageSizeInKilobytes: p.MaxMessageSizeInKilobytes,
		MaxDeliveryCount: p.MaxDeliveryCount, RequiresSession: p.RequiresSession, RequiresDuplicateDetection: p.RequiresDuplicateDetection,
		DeadLetteringOnExpiration: p.DeadLetteringOnMessageExpiration, DeadLetteringOnFilterErrors: p.DeadLetteringOnFilterEvaluationExceptions,
		EnablePartitioning: p.EnablePartitioning, EnableExpress: p.EnableExpress, EnableBatchedOperations: p.EnableBatchedOperations, SupportOrdering: p.SupportOrdering,
		ForwardTo: forwardTarget(p.ForwardTo), ForwardDeadLetteredTo: forwardTarget(p.ForwardDeadLetteredMessagesTo), CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt,
	}
}

type armEntity struct {
	Name       string         `json:"name"`
	Properties armEntityProps `json:"properties"`
}

type armRule struct {
	Name       string `json:"name"`
	Properties struct {
		FilterType string `json:"filterType"`
		SQLFilter  *struct {
			SQLExpression string `json:"sqlExpression"`
		} `json:"sqlFilter"`
		CorrelationFilter *struct {
			CorrelationID    string            `json:"correlationId"`
			MessageID        string            `json:"messageId"`
			To               string            `json:"to"`
			ReplyTo          string            `json:"replyTo"`
			Label            string            `json:"label"`
			SessionID        string            `json:"sessionId"`
			ReplyToSessionID string            `json:"replyToSessionId"`
			ContentType      string            `json:"contentType"`
			Properties       map[string]string `json:"properties"`
		} `json:"correlationFilter"`
		Action *struct {
			SQLExpression string `json:"sqlExpression"`
		} `json:"action"`
	} `json:"properties"`
}

func (r armRule) rule() rule {
	out := rule{Name: r.Name}
	p := r.Properties
	if c := p.CorrelationFilter; strings.EqualFold(p.FilterType, "CorrelationFilter") && c != nil {
		out.Correlation = correlation(c.CorrelationID, c.MessageID, c.To, c.ReplyTo, c.Label, c.SessionID, c.ReplyToSessionID, c.ContentType, c.Properties)
	} else if p.SQLFilter != nil {
		out.SQL = p.SQLFilter.SQLExpression
	}
	if p.Action != nil {
		out.Action = p.Action.SQLExpression
	}
	return out
}

// correlation gathers a correlation filter's properties under the names the system properties have, with user properties prefixed by their own name.
func correlation(correlationID, messageID, to, replyTo, label, sessionID, replyToSessionID, contentType string, props map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range map[string]string{
		"correlation_id": correlationID, "message_id": messageID, "to": to, "reply_to": replyTo, "subject": label,
		"session_id": sessionID, "reply_to_session_id": replyToSessionID, "content_type": contentType,
	} {
		if v != "" {
			out[k] = v
		}
	}
	for k, v := range props {
		out["user."+k] = v
	}
	return out
}

func (b *armBackend) nsPath(ns nsInfo) string {
	return "/subscriptions/" + url.PathEscape(b.c.subscriptionID) + "/resourceGroups/" + url.PathEscape(resourceGroup(ns.ID)) +
		"/providers/Microsoft.ServiceBus/namespaces/" + url.PathEscape(ns.Name)
}

func (b *armBackend) entityPath(ns nsInfo, e entityRef) string {
	if e.isSubscription() {
		return b.nsPath(ns) + "/topics/" + url.PathEscape(e.Topic) + "/subscriptions/" + url.PathEscape(e.Subscription)
	}
	return b.nsPath(ns) + "/queues/" + url.PathEscape(e.Queue)
}

// resourceGroup reads the resource group from a resource ID, /subscriptions/<id>/resourceGroups/<group>/providers/...
func resourceGroup(id string) string {
	parts := strings.Split(id, "/")
	for i := 0; i+1 < len(parts); i++ {
		if strings.EqualFold(parts[i], "resourceGroups") {
			return parts[i+1]
		}
	}
	return ""
}

// namespaces lists the namespaces in the resource groups named, or the whole subscription, keeping those the config names. A namespace is listed once.
func (b *armBackend) namespaces(ctx context.Context) ([]nsInfo, error) {
	var all []armNamespace
	if len(b.resourceGroups) == 0 {
		ns, err := listAll[armNamespace](ctx, b.c, "/subscriptions/"+url.PathEscape(b.c.subscriptionID)+"/providers/Microsoft.ServiceBus/namespaces")
		if err != nil {
			return nil, fmt.Errorf("listing namespaces: %w", err)
		}
		all = ns
	} else {
		for _, rg := range b.resourceGroups {
			ns, err := listAll[armNamespace](ctx, b.c, "/subscriptions/"+url.PathEscape(b.c.subscriptionID)+"/resourceGroups/"+url.PathEscape(rg)+"/providers/Microsoft.ServiceBus/namespaces")
			if err != nil {
				return nil, fmt.Errorf("listing namespaces in resource group %s: %w", rg, err)
			}
			all = append(all, ns...)
		}
	}
	seen := map[string]bool{}
	var out []nsInfo
	for _, n := range all {
		key := strings.ToLower(n.ID)
		if seen[key] || n.Name == "" || resourceGroup(n.ID) == "" {
			continue
		}
		if len(b.names) > 0 && !slices.ContainsFunc(b.names, func(name string) bool { return strings.EqualFold(name, n.Name) }) {
			continue
		}
		seen[key] = true
		info := nsInfo{
			ID: n.ID, Name: n.Name, Location: n.Location, Status: n.Properties.Status, ProvisioningState: n.Properties.ProvisioningState,
			CreatedAt: n.Properties.CreatedAt, Endpoint: n.Properties.ServiceBusEndpoint, ZoneRedundant: n.Properties.ZoneRedundant,
			MinimumTLSVersion: n.Properties.MinimumTLSVersion, PublicNetworkAccess: n.Properties.PublicNetworkAccess, DisableLocalAuth: n.Properties.DisableLocalAuth,
		}
		if n.SKU != nil {
			info.SKU = n.SKU.Name
		}
		out = append(out, info)
	}
	return out, nil
}

// read lists a namespace's queues and topics, each topic's subscriptions and each subscription's rules. Any list that fails fails the run.
func (b *armBackend) read(ctx context.Context, ns nsInfo) (*nsContents, error) {
	base := b.nsPath(ns)
	out := &nsContents{Namespace: ns}
	queues, err := listAll[armEntity](ctx, b.c, base+"/queues")
	if err != nil {
		return nil, fmt.Errorf("listing the queues of namespace %s: %w", ns.Name, err)
	}
	for _, q := range queues {
		out.Queues = append(out.Queues, queue{Name: q.Name, Props: q.Properties.props()})
	}
	topics, err := listAll[armEntity](ctx, b.c, base+"/topics")
	if err != nil {
		return nil, fmt.Errorf("listing the topics of namespace %s: %w", ns.Name, err)
	}
	for _, t := range topics {
		tp := topic{Name: t.Name, Props: t.Properties.props()}
		subs, err := listAll[armEntity](ctx, b.c, base+"/topics/"+url.PathEscape(t.Name)+"/subscriptions")
		if err != nil {
			return nil, fmt.Errorf("listing the subscriptions of topic %s/%s: %w", ns.Name, t.Name, err)
		}
		for _, s := range subs {
			sub := subscription{Name: s.Name, Props: s.Properties.props()}
			rules, err := listAll[armRule](ctx, b.c, base+"/topics/"+url.PathEscape(t.Name)+"/subscriptions/"+url.PathEscape(s.Name)+"/rules")
			if err != nil {
				return nil, fmt.Errorf("listing the rules of subscription %s/%s/%s: %w", ns.Name, t.Name, s.Name, err)
			}
			for _, r := range rules {
				sub.Rules = append(sub.Rules, r.rule())
			}
			tp.Subscriptions = append(tp.Subscriptions, sub)
		}
		out.Topics = append(out.Topics, tp)
	}
	return out, nil
}

func (b *armBackend) get(ctx context.Context, ns nsInfo, e entityRef) (*armEntity, error) {
	var out armEntity
	if err := b.c.do(ctx, http.MethodGet, withVersion(b.entityPath(ns, e)), nil, &out); err != nil {
		return nil, fmt.Errorf("reading %s: %w", e.path(), err)
	}
	return &out, nil
}

func (b *armBackend) runtime(ctx context.Context, ns nsInfo, e entityRef) (*runtimeInfo, error) {
	ent, err := b.get(ctx, ns, e)
	if err != nil {
		return nil, err
	}
	p := ent.Properties
	out := &runtimeInfo{Status: p.Status, MessageCount: p.MessageCount, SizeInBytes: p.SizeInBytes}
	if c := p.CountDetails; c != nil {
		out.Active, out.DeadLetter, out.Scheduled, out.Transfer, out.TransferDeadLetter = c.ActiveMessageCount, c.DeadLetterMessageCount, c.ScheduledMessageCount, c.TransferMessageCount, c.TransferDeadLetterMessageCount
	}
	return out, nil
}

func (b *armBackend) state(ctx context.Context, ns nsInfo, e entityRef) (*entityState, error) {
	ent, err := b.get(ctx, ns, e)
	if err != nil {
		return nil, err
	}
	return &entityState{Status: ent.Properties.Status, UpdatedAt: ent.Properties.UpdatedAt}, nil
}

// armReadOnly are the properties Resource Manager reports but does not take back.
var armReadOnly = []string{"createdAt", "updatedAt", "accessedAt", "sizeInBytes", "messageCount", "countDetails", "subscriptionCount"}

// setStatus writes the entity back with its status changed. Resource Manager's PUT replaces the whole entity, so every property it reported, unknown ones included, is sent back as it was.
func (b *armBackend) setStatus(ctx context.Context, ns nsInfo, e entityRef, status string) error {
	var raw struct {
		Properties map[string]json.RawMessage `json:"properties"`
	}
	path := withVersion(b.entityPath(ns, e))
	if err := b.c.do(ctx, http.MethodGet, path, nil, &raw); err != nil {
		return fmt.Errorf("reading %s: %w", e.path(), err)
	}
	if raw.Properties == nil {
		return fmt.Errorf("reading %s: the answer carried no properties", e.path())
	}
	for _, k := range armReadOnly {
		delete(raw.Properties, k)
	}
	raw.Properties["status"], _ = json.Marshal(status)
	if err := b.c.do(ctx, http.MethodPut, path, map[string]any{"properties": raw.Properties}, nil); err != nil {
		return fmt.Errorf("changing the status of %s: %w", e.path(), err)
	}
	return nil
}
