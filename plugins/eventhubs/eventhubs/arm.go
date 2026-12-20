package eventhubs

import (
	"context"
	"fmt"
	"net/url"
	"strings"
)

// The shapes below follow the Microsoft.EventHub 2024-01-01 REST API (azure-rest-api-specs, specification/eventhub/resource-manager). Only the fields the plugin reads are declared.

type namespace struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Location string `json:"location"`
	SKU      *struct {
		Name string `json:"name"`
		Tier string `json:"tier"`
	} `json:"sku"`
	Properties struct {
		ProvisioningState      string `json:"provisioningState"`
		Status                 string `json:"status"`
		CreatedAt              string `json:"createdAt"`
		ServiceBusEndpoint     string `json:"serviceBusEndpoint"`
		KafkaEnabled           bool   `json:"kafkaEnabled"`
		ZoneRedundant          bool   `json:"zoneRedundant"`
		IsAutoInflateEnabled   bool   `json:"isAutoInflateEnabled"`
		MaximumThroughputUnits int    `json:"maximumThroughputUnits"`
		MinimumTLSVersion      string `json:"minimumTlsVersion"`
		PublicNetworkAccess    string `json:"publicNetworkAccess"`
		DisableLocalAuth       bool   `json:"disableLocalAuth"`
	} `json:"properties"`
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

type eventHub struct {
	ID         string `json:"id"`
	Name       string `json:"name"`
	Properties struct {
		PartitionCount       int      `json:"partitionCount"`
		PartitionIDs         []string `json:"partitionIds"`
		Status               string   `json:"status"`
		CreatedAt            string   `json:"createdAt"`
		RetentionDescription *struct {
			CleanupPolicy                 string `json:"cleanupPolicy"`
			RetentionTimeInHours          int64  `json:"retentionTimeInHours"`
			TombstoneRetentionTimeInHours int    `json:"tombstoneRetentionTimeInHours"`
		} `json:"retentionDescription"`
		MessageRetentionInDays int                 `json:"messageRetentionInDays"`
		CaptureDescription     *captureDescription `json:"captureDescription"`
	} `json:"properties"`
}

type captureDescription struct {
	Enabled           bool   `json:"enabled"`
	Encoding          string `json:"encoding"`
	IntervalInSeconds int    `json:"intervalInSeconds"`
	SizeLimitInBytes  int64  `json:"sizeLimitInBytes"`
	SkipEmptyArchives bool   `json:"skipEmptyArchives"`
	Destination       *struct {
		Name       string `json:"name"`
		Properties struct {
			StorageAccountResourceID string `json:"storageAccountResourceId"`
			BlobContainer            string `json:"blobContainer"`
			ArchiveNameFormat        string `json:"archiveNameFormat"`
		} `json:"properties"`
	} `json:"destination"`
}

type consumerGroup struct {
	Name       string `json:"name"`
	Properties struct {
		CreatedAt    string `json:"createdAt"`
		UserMetadata string `json:"userMetadata"`
	} `json:"properties"`
}

type schemaGroup struct {
	Name       string `json:"name"`
	Properties struct {
		SchemaCompatibility string `json:"schemaCompatibility"`
		SchemaType          string `json:"schemaType"`
		CreatedAtUtc        string `json:"createdAtUtc"`
	} `json:"properties"`
}

// hubContents is an event hub with its consumer groups.
type hubContents struct {
	Hub            eventHub
	ConsumerGroups []consumerGroup
}

// namespaceContents is what the plugin catalogues in one namespace.
type namespaceContents struct {
	Namespace    namespace
	Hubs         []hubContents
	SchemaGroups []schemaGroup
	Schemas      []registrySchema
}

func (c *client) namespacePath(resourceGroup, name string) string {
	return "/subscriptions/" + url.PathEscape(c.subscriptionID) + "/resourceGroups/" + url.PathEscape(resourceGroup) +
		"/providers/Microsoft.EventHub/namespaces/" + url.PathEscape(name)
}

// listNamespaces lists the namespaces in the resource groups named, or in the whole subscription when none is. A namespace is listed once even when two entries name its resource group.
func (c *client) listNamespaces(ctx context.Context, resourceGroups []string) ([]namespace, error) {
	var all []namespace
	if len(resourceGroups) == 0 {
		ns, err := listAll[namespace](ctx, c, "/subscriptions/"+url.PathEscape(c.subscriptionID)+"/providers/Microsoft.EventHub/namespaces")
		if err != nil {
			return nil, fmt.Errorf("listing namespaces: %w", err)
		}
		all = ns
	} else {
		for _, rg := range resourceGroups {
			ns, err := listAll[namespace](ctx, c, "/subscriptions/"+url.PathEscape(c.subscriptionID)+"/resourceGroups/"+url.PathEscape(rg)+"/providers/Microsoft.EventHub/namespaces")
			if err != nil {
				return nil, fmt.Errorf("listing namespaces in resource group %s: %w", rg, err)
			}
			all = append(all, ns...)
		}
	}
	seen := map[string]bool{}
	out := all[:0]
	for _, n := range all {
		key := strings.ToLower(n.ID)
		if seen[key] || n.Name == "" || resourceGroup(n.ID) == "" {
			continue
		}
		seen[key] = true
		out = append(out, n)
	}
	return out, nil
}

// readNamespace reads the event hubs, consumer groups and schema groups of one namespace. Any list that fails fails the run. A Basic namespace has no schema registry, so its schema groups are not asked for.
func (c *client) readNamespace(ctx context.Context, n namespace) (*namespaceContents, error) {
	base := c.namespacePath(resourceGroup(n.ID), n.Name)
	out := &namespaceContents{Namespace: n}
	hubs, err := listAll[eventHub](ctx, c, base+"/eventhubs")
	if err != nil {
		return nil, fmt.Errorf("listing the event hubs of namespace %s: %w", n.Name, err)
	}
	for _, h := range hubs {
		groups, err := listAll[consumerGroup](ctx, c, base+"/eventhubs/"+url.PathEscape(h.Name)+"/consumergroups")
		if err != nil {
			return nil, fmt.Errorf("listing the consumer groups of event hub %s/%s: %w", n.Name, h.Name, err)
		}
		out.Hubs = append(out.Hubs, hubContents{Hub: h, ConsumerGroups: groups})
	}
	if n.SKU == nil || !strings.EqualFold(n.SKU.Tier, "Basic") {
		if out.SchemaGroups, err = listAll[schemaGroup](ctx, c, base+"/schemagroups"); err != nil {
			return nil, fmt.Errorf("listing the schema groups of namespace %s: %w", n.Name, err)
		}
	}
	return out, nil
}
