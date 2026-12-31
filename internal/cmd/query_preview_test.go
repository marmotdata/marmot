package cmd

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/spf13/cobra"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/dataquery"
	marmot "github.com/marmotdata/marmot/sdk/go"
)

// Two databases of a source may each have a table of one name, and then a preview reads neither unasked.
func TestAPreviewDoesNotPickBetweenDatabases(t *testing.T) {
	const shop, billing = "SELECT *\nFROM shop.public.orders\nLIMIT 10", "SELECT *\nFROM billing.public.orders\nLIMIT 10"
	var tables []dataquery.SourceTable
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(tables)
	}))
	t.Cleanup(srv.Close)
	c, err := marmot.NewClient(marmot.ClientOptions{Host: srv.URL, APIKey: "test"})
	require.NoError(t, err)
	cmd := &cobra.Command{}
	cmd.SetContext(t.Context())

	tables = []dataquery.SourceTable{{Name: "orders", Database: "billing", SampleStatement: billing}, {Name: "orders", Database: "shop", SampleStatement: shop}}
	_, err = previewStatement(cmd, c, "warehouse", "orders")
	require.EqualError(t, err, "warehouse has several tables called \"orders\". Run the statement for the one you mean:\n"+billing+"\n"+shop)

	tables[1].Bare = true
	got, err := previewStatement(cmd, c, "warehouse", "orders")
	require.NoError(t, err)
	assert.Equal(t, shop, got, "the name alone means this one")

	tables = tables[:1]
	got, err = previewStatement(cmd, c, "warehouse", "Orders")
	require.NoError(t, err)
	assert.Equal(t, billing, got)
}
