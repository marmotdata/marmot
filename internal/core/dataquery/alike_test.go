package dataquery

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestClosestTakesASlipAndNotAnotherWord(t *testing.T) {
	tables := []SourceTable{
		{Schema: "public", Name: "raw_delivery_v2"}, {Schema: "public", Name: "fact_customer_daily"}, {Schema: "public", Name: "dim_user_weekly"}, {Schema: "public", Name: "fact_session_v2"},
		{Schema: "public", Name: "order_items"}, {Schema: "public", Name: "orders"}, {Schema: "public", Name: "stg_shipment_agg"}, {Schema: "public", Name: "orderLines"},
	}
	for search, want := range map[string][]string{
		"river": nil, "weather": nil, "select": nil, "zebra": nil, "id": nil, "public": nil, "": nil, "%": nil,
		"orderz": {"order_items", "orders", "orderLines"}, "ordres": {"orders"}, "custmer": {"fact_customer_daily"}, "shipmnt": {"stg_shipment_agg"},
		"order_itmes": {"order_items"}, "orderitems": {"order_items"}, "fact_custmer_daily": {"fact_customer_daily"}, "public.ordres": {"orders"}, "order_linez": {"orderLines"},
	} {
		var got []string
		for _, table := range closest(search, tables, 50) {
			assert.True(t, table.Alike)
			got = append(got, table.Name)
		}
		assert.Equal(t, want, got, search)
	}
}
