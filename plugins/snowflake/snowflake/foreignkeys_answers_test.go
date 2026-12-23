package snowflake

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// keysOf discovers SHOP with the given SHOW IMPORTED KEYS answer and returns the keys listed on ORDERS.
func keysOf(t *testing.T, rows ...[]*string) any {
	t.Helper()
	f := newFake(t)
	seedAccount(f)
	f.results["foreign_keys@SHOP"] = importedKeys(rows...)
	res, err := testSource().Discover(context.Background(), f.config(map[string]any{"databases": []string{"SHOP"}}))
	require.NoError(t, err)
	return byMRN(res)["mrn://asset/table/snowflake/shop.sales.orders"].Metadata["foreign_keys"]
}

func TestForeignKeys_OfOneNameStayApart(t *testing.T) {
	order := func(column string) [4]string { return [4]string{"SHOP", "SALES", "ORDERS", column} }
	people, places := [4]string{"SHOP", "CRM", "PEOPLE", "ID"}, [4]string{"SHOP", "CRM", "PLACES", "ID"}
	want := func(name string) []tableKey {
		return []tableKey{
			{Name: name, Columns: []string{"EMAIL"}, ReferencedTable: "CRM.PEOPLE", ReferencedColumns: []string{"ID"}},
			{Name: name, Columns: []string{"AMOUNT"}, ReferencedTable: "CRM.PLACES", ReferencedColumns: []string{"ID"}},
		}
	}
	t.Run("same name", func(t *testing.T) {
		assert.ElementsMatch(t, want("FK"), keysOf(t, importedKey(people, order("EMAIL"), "1", "FK"), importedKey(places, order("AMOUNT"), "1", "FK")))
	})
	t.Run("null name", func(t *testing.T) {
		a, b := importedKey(people, order("EMAIL"), "1", ""), importedKey(places, order("AMOUNT"), "1", "")
		a[12], b[12] = nil, nil
		assert.ElementsMatch(t, want(""), keysOf(t, a, b))
	})
}

func TestForeignKeys_WithoutAReferencedTableAreNotListed(t *testing.T) {
	k := importedKey([4]string{"", "", "", ""}, [4]string{"SHOP", "SALES", "ORDERS", "EMAIL"}, "1", "FK")
	k[1], k[2], k[3], k[4] = nil, nil, nil, nil
	assert.Nil(t, keysOf(t, k), "a key to nowhere says nothing")
}

func TestForeignKeys_OfTablesThatAreNotCatalogued(t *testing.T) {
	assert.Nil(t, keysOf(t, importedKey([4]string{"SHOP", "SALES", "ORDERS", "ID"}, [4]string{"SHOP", "SALES", "DROPPED", "X"}, "1", "FK")))
}

func TestForeignKeys_ACancelledRunFails(t *testing.T) {
	f := newFake(t)
	seedAccount(f)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	f.hook = func(_ http.ResponseWriter, req fakeRequest) bool {
		if req.Marker == "foreign_keys" {
			cancel()
		}
		return false
	}
	_, err := testSource().Discover(ctx, f.config(map[string]any{"databases": []string{"SHOP"}}))
	require.ErrorIs(t, err, context.Canceled)
}

func TestForeignKeys_AskOncePerSchemaByItsQuotedName(t *testing.T) {
	f := newFake(t)
	seedAccount(f)
	f.results["schemata@SHOP"] = tbl("SCHEMA_NAME,SCHEMA_OWNER,IS_TRANSIENT,IS_MANAGED_ACCESS,CREATED:timestamp_ltz,COMMENT",
		r("SALES", "SYSADMIN", "NO", "NO", created, null), r(`my."odd"`, "SYSADMIN", "NO", "NO", created, null))
	_, err := testSource().Discover(context.Background(), f.config(map[string]any{"databases": []string{"SHOP"}}))
	require.NoError(t, err)
	var asked []string
	for _, req := range f.requests() {
		if req.Marker == "foreign_keys" {
			asked = append(asked, strings.TrimPrefix(req.SQL, "/* marmot:foreign_keys */ SHOW IMPORTED KEYS IN SCHEMA "))
		}
	}
	assert.ElementsMatch(t, []string{`"SHOP"."SALES"`, `"SHOP"."my.""odd"""`}, asked)
}

func TestForeignKeys_OnlyTheirOwnFailureIsForgiven(t *testing.T) {
	for _, marker := range []string{"primary_keys", "columns", "tables", "schemata"} {
		f := newFake(t)
		seedAccount(f)
		f.errors[marker] = http.StatusUnprocessableEntity
		_, err := testSource().Discover(context.Background(), f.config(map[string]any{"databases": []string{"SHOP"}}))
		assert.Error(t, err, marker)
	}
}
