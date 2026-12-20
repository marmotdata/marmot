package spanner

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
)

// Every asset type's MRN runs project, instance, database and then the object, with the schema only outside the default one.
func TestMRNForms(t *testing.T) {
	config := &Config{BaseConfig: pluginsdk.BaseConfig{Zone: "eu"}, ProjectID: "acme"}
	for want, got := range map[string]string{
		"mrn://asset/instance/spanner@eu/acme.orders":                       config.assetMRN(typeInstance, "orders"),
		"mrn://asset/database/spanner@eu/acme.orders.shop":                  config.assetMRN(typeDatabase, "orders", "shop"),
		"mrn://asset/table/spanner@eu/acme.orders.shop.orders":              config.objectMRN(typeTable, "orders", "shop", "", "Orders"),
		"mrn://asset/table/spanner@eu/acme.orders.shop.billing.entries":     config.objectMRN(typeTable, "orders", "shop", "billing", "entries"),
		"mrn://asset/view/spanner@eu/acme.orders.shop.bigorders":            config.objectMRN(typeView, "orders", "shop", "", "BigOrders"),
		"mrn://asset/changestream/spanner@eu/acme.orders.shop.ordersstream": config.objectMRN(typeChangeStream, "orders", "shop", "", "OrdersStream"),
		"mrn://asset/sequence/spanner@eu/acme.orders.shop.ticketseq":        config.objectMRN(typeSequence, "orders", "shop", "", "TicketSeq"),
	} {
		assert.Equal(t, want, got)
	}
}
