package openmetadata

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// The provider and naming of every service type the SDK knows are tested in plugin-sdk mrn/projection, and the MRNs of the technologies whose provider changed are checked against their native plugins in mrn_test.go. These cover what this plugin adds on top.

func TestAssetTypeFor_ReusesExistingMarmotTypes(t *testing.T) {
	p := projectionFor("Postgres")
	for tableType, want := range map[string]string{
		"Regular":          "Table",
		"View":             "View",
		"SecureView":       "View",
		"MaterializedView": "View",
		"Dynamic":          "View",
		"External":         "Table",
		"Partitioned":      "Table",
		"":                 "Table",
	} {
		assert.Equal(t, want, assetTypeFor(p, tableType), tableType)
	}
}

func TestAssetTypeFor_FollowsTheTechnologysOwnTypes(t *testing.T) {
	assert.Equal(t, "Collection", assetTypeFor(projectionFor("MongoDB"), "Regular"))
	assert.Equal(t, "ExternalTable", assetTypeFor(projectionFor("BigQuery"), "External"))
	assert.Equal(t, "View", assetTypeFor(projectionFor("MongoDB"), "View"), "a view stays a view whatever the technology calls a table")
}

func TestEarlierProvider_OnlyForRenamedServiceTypes(t *testing.T) {
	assert.Equal(t, "Databricks", earlierProvider("Databricks"))
	assert.Equal(t, "PowerBI", earlierProvider("PowerBI"))
	assert.Equal(t, "PowerBI", earlierProvider("PowerBIReportServer"))
	assert.Equal(t, "Kafka", earlierProvider("KafkaConnect"))
	assert.Equal(t, "DBT", earlierProvider("DBTCloud"))
	assert.Equal(t, "", earlierProvider("Postgres"))
}

func TestSplitFQN_KeepsQuotedNamesWhole(t *testing.T) {
	assert.Equal(t, []string{"service", "my.db", "shopify", "orders"},
		splitFQN(`service."my.db".shopify.orders`))
}

func TestSplitFQN_SplitsPlainNames(t *testing.T) {
	assert.Equal(t, []string{"service", "db", "schema", "orders"},
		splitFQN("service.db.schema.orders"))
}

func TestFQNBelowService_DropsTheServiceComponent(t *testing.T) {
	assert.Equal(t, []string{"db", "schema", "orders"},
		fqnBelowService("service.db.schema.orders"))
	assert.Nil(t, fqnBelowService("service"))
}

func TestAPIBaseURL_AcceptsTheFormsPeopleActuallyPaste(t *testing.T) {
	assert.Equal(t, "https://om.example.com/api", apiBaseURL("https://om.example.com"))
	assert.Equal(t, "https://om.example.com/api", apiBaseURL("https://om.example.com/"))
	assert.Equal(t, "https://om.example.com/api", apiBaseURL("https://om.example.com/api"))
	assert.Equal(t, "https://om.example.com/api", apiBaseURL("  https://om.example.com  "))
}

func TestProjectionFor_AddressesACustomServiceByItsType(t *testing.T) {
	// A custom service is user-defined, so there is no technology to name
	// it after. Naming it for its category instead would put two
	// unrelated custom services in one namespace.
	for _, serviceType := range []string{"CustomMessaging", "CustomDatabase", "CustomDashboard"} {
		p := projectionFor(serviceType)
		assert.Equal(t, serviceType, p.Provider, serviceType)
	}
}
