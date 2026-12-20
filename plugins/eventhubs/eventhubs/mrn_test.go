package eventhubs

import (
	"testing"

	"github.com/Azure/azure-sdk-for-go/sdk/azcore/policy"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
)

func policyScopes(scope string) policy.TokenRequestOptions {
	return policy.TokenRequestOptions{Scopes: []string{scope}}
}

func TestMRNs(t *testing.T) {
	b := newBuilder(&Config{BaseConfig: pluginsdk.BaseConfig{Zone: "prod"}}, testNow)
	assert.Equal(t, "mrn://asset/namespace/azure-event-hubs@prod/sales-eh", b.namespaceMRN("Sales-EH"))
	assert.Equal(t, "mrn://asset/event-hub/azure-event-hubs@prod/sales-eh.orders", b.hubMRN("SALES-EH", "Orders"))
	assert.Equal(t, `mrn://asset/consumer-group/azure-event-hubs@prod/sales-eh."a.b".$default`, b.consumerGroupMRN("sales-eh", "a.b", "$Default"))
	assert.Equal(t, "mrn://asset/schema-group/azure-event-hubs@prod/sales-eh.g", b.schemaGroupMRN("sales-eh", "g"))
	assert.Equal(t, "mrn://asset/schema/azure-event-hubs@prod/sales-eh.g.s", b.schemaMRN("sales-eh", "g", "s"))
}

func TestCaptureContainerMRN(t *testing.T) {
	blob := func(name, account, container string) *captureDescription {
		c := &captureDescription{Enabled: true}
		c.Destination = &struct {
			Name       string `json:"name"`
			Properties struct {
				StorageAccountResourceID string `json:"storageAccountResourceId"`
				BlobContainer            string `json:"blobContainer"`
				ArchiveNameFormat        string `json:"archiveNameFormat"`
			} `json:"properties"`
		}{Name: name}
		c.Destination.Properties.StorageAccountResourceID = account
		c.Destination.Properties.BlobContainer = container
		return c
	}
	acct := "/subscriptions/s/resourceGroups/rg/providers/Microsoft.Storage/storageAccounts/SalesLake"
	got, ok := captureContainerMRN(blob("EventHubArchive.AzureBlockBlob", acct, "raw"), nil)
	assert.True(t, ok)
	assert.Equal(t, "mrn://asset/container/azureblob@host=saleslake.blob.core.windows.net:443/raw", got)
	got, _ = captureContainerMRN(blob("EventHubArchive.AzureBlockBlob", acct, "raw"), map[string]string{"SALESLAKE": "lake"})
	assert.Equal(t, "mrn://asset/container/azureblob@lake/raw", got)

	off := blob("EventHubArchive.AzureBlockBlob", acct, "raw")
	off.Enabled = false
	for name, c := range map[string]*captureDescription{
		"none":         nil,
		"disabled":     off,
		"data lake g1": blob("EventHubArchive.AzureDataLake", acct, "raw"),
		"no container": blob("EventHubArchive.AzureBlockBlob", acct, ""),
		"no account":   blob("EventHubArchive.AzureBlockBlob", "", "raw"),
	} {
		_, ok := captureContainerMRN(c, nil)
		assert.False(t, ok, name)
	}
}

func TestKafkaEndpoint(t *testing.T) {
	assert.Equal(t, "ns.servicebus.windows.net:9093", kafkaEndpoint("https://ns.servicebus.windows.net:443/"))
	assert.Empty(t, kafkaEndpoint(""))
}
