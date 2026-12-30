package land

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestFirstWord(t *testing.T) {
	for name, want := range map[string]word{
		"order_items": {"order", "order"}, "orders": {"orders", "order"}, "OrderItems": {"order", "order"}, "stg_payments": {"payments", "payment"},
		"HTTPServer": {"http", "http"}, "categories": {"categories", "category"}, "status_codes": {"status", "status"}, "2024_invoices": {"invoices", "invoice"},
		"tbl_dim": {}, "": {}, "x": {}, "x1": {}, "2020": {}, "app1": {"app", "app"}, "addresses": {"addresses", "address"}, "The Orders": {"orders", "order"}, "series": {"series", "sery"},
	} {
		assert.Equal(t, want, firstWord(name, ""), name)
	}
	assert.Equal(t, "request", firstWord("merge_requests", "merge").stem)
	assert.Equal(t, "merge", firstWord("merge_merge", "merge").stem, "only the leading word is passed over")
	assert.Empty(t, firstWord("merges", "merge").stem)
}
