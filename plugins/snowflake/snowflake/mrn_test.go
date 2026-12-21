package snowflake

import (
	"testing"

	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/marmotdata/plugin-sdk/mrn/projection"
	"github.com/stretchr/testify/assert"
)

// Catalog importers name a Snowflake object through the SDK's projection table, so the MRNs this plugin gives databases, tables and views must be the ones that table produces, or an imported asset and the native one would never merge.
func TestMRNsMatchTheProjection(t *testing.T) {
	p, ok := projection.Lookup("Snowflake")
	assert.True(t, ok)
	assert.Equal(t, provider, p.Provider)
	assert.Equal(t, provider, p.TableProvider)

	cfg := &Config{}
	assert.Equal(t, p.TableMRN(typeTable, "ANALYTICS", "RAW", "ORDERS").String(), cfg.assetMRN(typeTable, "ANALYTICS", "RAW", "ORDERS"))
	assert.Equal(t, "mrn://asset/table/snowflake/analytics.raw.orders", cfg.assetMRN(typeTable, "ANALYTICS", "RAW", "ORDERS"))
	assert.Equal(t, p.TableMRN(typeView, "ANALYTICS", "MART", "DAILY").String(), cfg.assetMRN(typeView, "ANALYTICS", "MART", "DAILY"))
	assert.Equal(t, p.TableType, typeTable)
	assert.Equal(t, p.GroupType, typeDatabase)
	assert.Equal(t, mrn.Asset(p.GroupType, p.TableProvider, p.GroupPath("ANALYTICS", "RAW")...).String(), cfg.assetMRN(typeDatabase, "ANALYTICS"))
}
