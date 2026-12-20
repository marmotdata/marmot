package eventhubs

import (
	"net"
	"net/url"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// portalBase is the Azure portal, which namespace links point at.
const portalBase = "https://portal.azure.com/#resource"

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

func (b *builder) add(assetType, name, mrnValue, link string, metadata map[string]any) *pluginsdk.Asset {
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
		a.ExternalLinks = []pluginsdk.AssetExternalLink{{Name: "Azure portal", Icon: "eventhubs", URL: link}}
	}
	b.result.Assets = append(b.result.Assets, a)
	return &b.result.Assets[len(b.result.Assets)-1]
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
	case bool:
		if !v {
			return
		}
	}
	metadata[key] = value
}

// kafkaEndpoint is the bootstrap server of a namespace with Kafka enabled: the namespace's host on port 9093.
func kafkaEndpoint(serviceBusEndpoint string) string {
	u, err := url.Parse(serviceBusEndpoint)
	if err != nil || u.Hostname() == "" {
		return ""
	}
	return net.JoinHostPort(u.Hostname(), "9093")
}

func (b *builder) namespace(c *namespaceContents) {
	n := c.Namespace
	nsMRN := b.namespaceMRN(n.Name)
	md := map[string]any{}
	link := ""
	if n.ID != "" {
		p := n.Properties
		putIf(md, "subscription_id", b.config.SubscriptionID)
		putIf(md, "resource_group", resourceGroup(n.ID))
		putIf(md, "location", n.Location)
		if n.SKU != nil {
			putIf(md, "sku", n.SKU.Name)
		}
		putIf(md, "status", p.Status)
		putIf(md, "provisioning_state", p.ProvisioningState)
		putIf(md, "created_at", p.CreatedAt)
		putIf(md, "endpoint", p.ServiceBusEndpoint)
		md["kafka_enabled"] = p.KafkaEnabled
		if p.KafkaEnabled {
			putIf(md, "kafka_endpoint", kafkaEndpoint(p.ServiceBusEndpoint))
		}
		md["zone_redundant"] = p.ZoneRedundant
		md["auto_inflate"] = p.IsAutoInflateEnabled
		if p.IsAutoInflateEnabled {
			putIf(md, "maximum_throughput_units", p.MaximumThroughputUnits)
		}
		putIf(md, "minimum_tls_version", p.MinimumTLSVersion)
		putIf(md, "public_network_access", p.PublicNetworkAccess)
		md["local_auth_disabled"] = p.DisableLocalAuth
		link = portalBase + n.ID
		putIf(md, "url", link)
	} else {
		putIf(md, "endpoint", n.Properties.ServiceBusEndpoint)
	}
	b.add(namespaceType, n.Name, nsMRN, link, md)

	for _, hc := range c.Hubs {
		h := hc.Hub
		p := h.Properties
		hubMRN := b.hubMRN(n.Name, h.Name)
		hmd := map[string]any{"namespace": n.Name}
		putIf(hmd, "partition_count", p.PartitionCount)
		putIf(hmd, "partition_ids", p.PartitionIDs)
		putIf(hmd, "status", p.Status)
		putIf(hmd, "created_at", p.CreatedAt)
		if r := p.RetentionDescription; r != nil {
			putIf(hmd, "retention_hours", r.RetentionTimeInHours)
			putIf(hmd, "cleanup_policy", r.CleanupPolicy)
			putIf(hmd, "tombstone_retention_hours", r.TombstoneRetentionTimeInHours)
		} else if p.MessageRetentionInDays > 0 {
			hmd["retention_hours"] = int64(p.MessageRetentionInDays) * 24
		}
		if cap := p.CaptureDescription; cap != nil {
			hmd["capture_enabled"] = cap.Enabled
			if cap.Enabled {
				putIf(hmd, "capture_encoding", cap.Encoding)
				putIf(hmd, "capture_interval_seconds", cap.IntervalInSeconds)
				putIf(hmd, "capture_size_limit_bytes", cap.SizeLimitInBytes)
				putIf(hmd, "capture_skip_empty_archives", cap.SkipEmptyArchives)
				if d := cap.Destination; d != nil {
					putIf(hmd, "capture_destination", d.Name)
					putIf(hmd, "capture_storage_account", storageAccount(d.Properties.StorageAccountResourceID))
					putIf(hmd, "capture_container", d.Properties.BlobContainer)
					putIf(hmd, "capture_archive_name_format", d.Properties.ArchiveNameFormat)
				}
			}
		}
		b.add(eventHubType, h.Name, hubMRN, "", hmd)
		b.link(nsMRN, hubMRN, "CONTAINS")
		if target, ok := captureContainerMRN(p.CaptureDescription, b.config.StorageAccountZones); ok {
			b.link(hubMRN, target, "PRODUCES")
		}
		for _, g := range hc.ConsumerGroups {
			gmd := map[string]any{"namespace": n.Name, "event_hub": h.Name}
			putIf(gmd, "created_at", g.Properties.CreatedAt)
			putIf(gmd, "user_metadata", g.Properties.UserMetadata)
			gMRN := b.consumerGroupMRN(n.Name, h.Name, g.Name)
			b.add(consumerGroupType, g.Name, gMRN, "", gmd)
			b.link(hubMRN, gMRN, "CONTAINS")
		}
	}

	groups := map[string]string{}
	for _, g := range c.SchemaGroups {
		gmd := map[string]any{"namespace": n.Name}
		putIf(gmd, "schema_type", g.Properties.SchemaType)
		putIf(gmd, "schema_compatibility", g.Properties.SchemaCompatibility)
		putIf(gmd, "created_at", g.Properties.CreatedAtUtc)
		gMRN := b.schemaGroupMRN(n.Name, g.Name)
		groups[g.Name] = gMRN
		b.add(schemaGroupType, g.Name, gMRN, "", gmd)
		b.link(nsMRN, gMRN, "CONTAINS")
	}
	for _, s := range c.Schemas {
		smd := map[string]any{"namespace": n.Name, "schema_group": s.Group}
		putIf(smd, "format", s.Format)
		putIf(smd, "version", s.Version)
		putIf(smd, "schema_id", s.ID)
		sMRN := b.schemaMRN(n.Name, s.Group, s.Name)
		a := b.add(schemaType, s.Name, sMRN, "", smd)
		a.Schema = map[string]string{"definition": s.Definition}
		if len(s.Columns) > 0 {
			_ = pluginsdk.SetColumns(a, s.Columns)
		}
		b.link(groups[s.Group], sMRN, "CONTAINS")
	}
}
