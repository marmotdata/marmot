package eventhubs

import (
	"strings"

	"github.com/marmotdata/plugin-sdk/mrn"
)

// Namespace names are unique across Azure and case-insensitive, so a namespace's MRN is its name in lower case, and everything in it is named under that: event hub, then consumer group; schema group, then schema. This file is the only place MRNs are built.

func (b *builder) namespaceMRN(ns string) string {
	return b.config.AssetMRN(namespaceType, provider, strings.ToLower(ns))
}

func (b *builder) hubMRN(ns, hub string) string {
	return b.config.AssetMRN(eventHubType, provider, strings.ToLower(ns), hub)
}

func (b *builder) consumerGroupMRN(ns, hub, group string) string {
	return b.config.AssetMRN(consumerGroupType, provider, strings.ToLower(ns), hub, group)
}

func (b *builder) schemaGroupMRN(ns, group string) string {
	return b.config.AssetMRN(schemaGroupType, provider, strings.ToLower(ns), group)
}

func (b *builder) schemaMRN(ns, group, name string) string {
	return b.config.AssetMRN(schemaType, provider, strings.ToLower(ns), group, name)
}

// captureContainerMRN names the Blob container Capture writes to as the Azure Blob Storage plugin names it, Container/AzureBlob with the container as the path. That plugin's zone is the storage account: the zone storage_account_zones maps the account to, else the account's Blob endpoint as a host hint. Only Blob Storage and Data Lake Storage Gen2 destinations (EventHubArchive.AzureBlockBlob) name a container; Data Lake Storage Gen1 is not catalogued by any plugin.
func captureContainerMRN(c *captureDescription, zones map[string]string) (string, bool) {
	if c == nil || !c.Enabled || c.Destination == nil || !strings.EqualFold(c.Destination.Name, "EventHubArchive.AzureBlockBlob") {
		return "", false
	}
	container := c.Destination.Properties.BlobContainer
	account := storageAccount(c.Destination.Properties.StorageAccountResourceID)
	if container == "" || account == "" {
		return "", false
	}
	m := mrn.Asset("Container", "AzureBlob", container)
	for k, zone := range zones {
		if strings.EqualFold(k, account) && zone != "" {
			return m.WithZone(zone).String(), true
		}
	}
	return m.WithHost(account + ".blob.core.windows.net:443").String(), true
}

// storageAccount is the last segment of a storage account resource ID, in lower case as storage account names always are.
func storageAccount(id string) string {
	id = strings.TrimRight(id, "/")
	i := strings.LastIndex(id, "/")
	if i < 0 || !strings.Contains(strings.ToLower(id), "storageaccounts/") {
		return ""
	}
	return strings.ToLower(id[i+1:])
}
