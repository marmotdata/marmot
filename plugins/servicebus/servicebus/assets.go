package servicebus

import (
	"sort"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// portalBase is the Azure portal, which namespace links point at.
const portalBase = "https://portal.azure.com/#resource"

// Lineage edge types: forwarding FEEDS the destination, and dead-letter forwarding is DLQ, as the SQS plugin names a dead-letter queue.
const (
	edgeContains = "CONTAINS"
	edgeFeeds    = "FEEDS"
	edgeDLQ      = "DLQ"
)

type builder struct {
	config *Config
	result *pluginsdk.DiscoveryResult
	seen   map[string]bool
	now    time.Time
}

func newBuilder(config *Config, now time.Time) *builder {
	return &builder{
		config: config,
		result: &pluginsdk.DiscoveryResult{Assets: []pluginsdk.Asset{}, Lineage: []pluginsdk.LineageEdge{}},
		seen:   map[string]bool{},
		now:    now,
	}
}

func (b *builder) link(source, target, edgeType string) {
	if source == "" || target == "" || source == target {
		return
	}
	key := source + "|" + target + "|" + edgeType
	if b.seen[key] {
		return
	}
	b.seen[key] = true
	b.result.Lineage = append(b.result.Lineage, pluginsdk.LineageEdge{Source: source, Target: target, Type: edgeType})
}

func (b *builder) add(assetType, name, mrnValue, link string, metadata map[string]any) {
	a := pluginsdk.Asset{
		Name:      &name,
		MRN:       &mrnValue,
		Type:      assetType,
		Providers: []string{provider},
		Metadata:  metadata,
		Tags:      pluginsdk.InterpolateTags(b.config.Tags, metadata),
		Sources: []pluginsdk.AssetSource{{
			Name:       provider,
			LastSyncAt: b.now,
			Properties: metadata,
			Priority:   1,
		}},
	}
	if link != "" {
		a.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "Azure portal", Icon: "servicebus", URL: link}}
	}
	b.result.Assets = append(b.result.Assets, a)
}

// putIf stores a value unless it is empty.
func putIf(metadata map[string]any, key string, value any) {
	switch v := value.(type) {
	case string:
		if v == "" {
			return
		}
	case []string:
		if len(v) == 0 {
			return
		}
	case int:
		if v == 0 {
			return
		}
	case int64:
		if v == 0 {
			return
		}
	}
	metadata[key] = value
}

// duration drops the maximum TimeSpan Service Bus reports for a duration that is not set.
func duration(d string) string {
	if d == maxDuration {
		return ""
	}
	return d
}

// common stores the settings queues, topics and subscriptions share.
func common(md map[string]any, p entityProps) {
	putIf(md, "status", p.Status)
	putIf(md, "default_message_time_to_live", duration(p.DefaultMessageTimeToLive))
	putIf(md, "auto_delete_on_idle", duration(p.AutoDeleteOnIdle))
	putIf(md, "created_at", p.CreatedAt)
}

func (b *builder) namespace(c *nsContents) {
	n := c.Namespace
	nsMRN := b.namespaceMRN(n.Name)
	md := map[string]any{}
	link := ""
	putIf(md, "sku", n.SKU)
	putIf(md, "created_at", n.CreatedAt)
	putIf(md, "endpoint", n.Endpoint)
	if n.ID != "" {
		putIf(md, "subscription_id", b.config.SubscriptionID)
		putIf(md, "resource_group", resourceGroup(n.ID))
		putIf(md, "location", n.Location)
		putIf(md, "status", n.Status)
		putIf(md, "provisioning_state", n.ProvisioningState)
		md["zone_redundant"] = n.ZoneRedundant
		putIf(md, "minimum_tls_version", n.MinimumTLSVersion)
		putIf(md, "public_network_access", n.PublicNetworkAccess)
		md["local_auth_disabled"] = n.DisableLocalAuth
		link = portalBase + n.ID
		md["url"] = link
	}
	b.add(namespaceType, n.Name, nsMRN, link, md)

	// Forward destinations are names in the namespace, matched without regard to case as Service Bus matches them.
	queues := map[string]string{}
	topics := map[string]string{}
	for _, q := range c.Queues {
		queues[strings.ToLower(q.Name)] = b.queueMRN(n.Name, q.Name)
	}
	for _, t := range c.Topics {
		topics[strings.ToLower(t.Name)] = b.topicMRN(n.Name, t.Name)
	}
	target := func(name string) string {
		if m, ok := queues[strings.ToLower(name)]; ok {
			return m
		}
		return topics[strings.ToLower(name)]
	}
	forwards := func(source string, p entityProps) {
		if p.ForwardTo != "" {
			b.link(source, target(p.ForwardTo), edgeFeeds)
		}
		if p.ForwardDeadLetteredTo != "" {
			b.link(source, target(p.ForwardDeadLetteredTo), edgeDLQ)
		}
	}

	for _, q := range c.Queues {
		p := q.Props
		qmd := map[string]any{"namespace": n.Name}
		common(qmd, p)
		putIf(qmd, "lock_duration", p.LockDuration)
		putIf(qmd, "max_delivery_count", p.MaxDeliveryCount)
		putIf(qmd, "max_size_mb", p.MaxSizeInMegabytes)
		putIf(qmd, "max_message_size_kb", p.MaxMessageSizeInKilobytes)
		qmd["requires_session"] = p.RequiresSession
		qmd["requires_duplicate_detection"] = p.RequiresDuplicateDetection
		if p.RequiresDuplicateDetection {
			putIf(qmd, "duplicate_detection_window", p.DuplicateDetectionWindow)
		}
		qmd["dead_lettering_on_expiration"] = p.DeadLetteringOnExpiration
		qmd["partitioned"] = p.EnablePartitioning
		qmd["express"] = p.EnableExpress
		putIf(qmd, "forward_to", p.ForwardTo)
		putIf(qmd, "forward_dead_lettered_messages_to", p.ForwardDeadLetteredTo)
		m := queues[strings.ToLower(q.Name)]
		b.add(queueType, q.Name, m, "", qmd)
		b.link(nsMRN, m, edgeContains)
		forwards(m, p)
	}
	for _, t := range c.Topics {
		p := t.Props
		tmd := map[string]any{"namespace": n.Name}
		common(tmd, p)
		putIf(tmd, "max_size_mb", p.MaxSizeInMegabytes)
		putIf(tmd, "max_message_size_kb", p.MaxMessageSizeInKilobytes)
		tmd["requires_duplicate_detection"] = p.RequiresDuplicateDetection
		if p.RequiresDuplicateDetection {
			putIf(tmd, "duplicate_detection_window", p.DuplicateDetectionWindow)
		}
		tmd["support_ordering"] = p.SupportOrdering
		tmd["partitioned"] = p.EnablePartitioning
		tmd["express"] = p.EnableExpress
		tm := topics[strings.ToLower(t.Name)]
		b.add(topicType, t.Name, tm, "", tmd)
		b.link(nsMRN, tm, edgeContains)
		for _, s := range t.Subscriptions {
			sp := s.Props
			smd := map[string]any{"namespace": n.Name, "topic": t.Name}
			common(smd, sp)
			putIf(smd, "lock_duration", sp.LockDuration)
			putIf(smd, "max_delivery_count", sp.MaxDeliveryCount)
			smd["requires_session"] = sp.RequiresSession
			smd["dead_lettering_on_expiration"] = sp.DeadLetteringOnExpiration
			smd["dead_lettering_on_filter_errors"] = sp.DeadLetteringOnFilterErrors
			rules := make([]string, 0, len(s.Rules))
			for _, r := range s.Rules {
				rules = append(rules, describeRule(r))
			}
			sort.Strings(rules)
			putIf(smd, "rules", rules)
			putIf(smd, "forward_to", sp.ForwardTo)
			putIf(smd, "forward_dead_lettered_messages_to", sp.ForwardDeadLetteredTo)
			sm := b.subscriptionMRN(n.Name, t.Name, s.Name)
			b.add(subscriptionType, s.Name, sm, "", smd)
			b.link(tm, sm, edgeFeeds)
			forwards(sm, sp)
		}
	}
}
