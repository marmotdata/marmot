package amundsen

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// The provider and naming of every technology the SDK knows are tested in plugin-sdk mrn/projection. These cover what this plugin adds: the Amundsen fallback for a technology the SDK does not know, and the providers earlier releases used.

func TestProjection_UnknownTechnologyKeepsItsNameUpperCased(t *testing.T) {
	p := projectionFor("vitess")

	assert.Equal(t, "Vitess", p.Provider)
	assert.Equal(t, "Vitess", p.TableProvider)
}

func TestProjection_UnknownTechnologyIsSchemaQualified(t *testing.T) {
	p := projectionFor("vitess")

	assert.Equal(t, []string{"public", "orders"}, p.TablePath("prod", "public", "orders"),
		"an unknown engine leaves out the cluster, which is usually an environment label")
	assert.Equal(t, "public.orders", p.LegacyName("prod", "public", "orders"))
}

func TestProjection_UnknownTechnologyDropsAnEmptySchema(t *testing.T) {
	p := projectionFor("vitess")

	assert.Equal(t, []string{"orders"}, p.TablePath("prod", "", "orders"))
	assert.Equal(t, "orders", p.LegacyName("prod", "", "orders"))
}

func TestProjection_KnownTechnologyUsesTheSharedTable(t *testing.T) {
	p := projectionFor("  Postgres ")

	assert.Equal(t, "PostgreSQL", p.Provider)
	assert.Equal(t, []string{"prod", "public", "orders"}, p.TablePath("prod", "public", "orders"),
		"the Amundsen cluster fills the database level")
}

func TestTitleFirst_LeavesExistingCapitalsAlone(t *testing.T) {
	assert.Equal(t, "VoltDB", titleFirst(" voltDB "))
	assert.Equal(t, "", titleFirst(""))
}

func TestDashboardProvider_KnownProductUsesTheSharedTable(t *testing.T) {
	assert.Equal(t, "Superset", dashboardProviderFor("superset"))
	assert.Equal(t, "Power BI", dashboardProviderFor("powerbi"))
}

func TestDashboardProvider_UnknownProductKeepsItsNameUpperCased(t *testing.T) {
	assert.Equal(t, "Sisense", dashboardProviderFor("sisense"))
}

func TestDashboardProvider_EmptyProductStaysEmpty(t *testing.T) {
	assert.Equal(t, "", dashboardProviderFor(""))
}

func TestEarlierProvider_OnlyForRenamedTechnologies(t *testing.T) {
	assert.Equal(t, "Databricks", earlierProvider("Databricks"))
	assert.Equal(t, "PowerBI", earlierProvider("powerbi"))
	assert.Equal(t, "", earlierProvider("postgres"))
}
