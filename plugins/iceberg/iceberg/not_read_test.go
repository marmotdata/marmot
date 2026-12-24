package iceberg

import (
	"context"
	"errors"
	"iter"
	"testing"

	"github.com/apache/iceberg-go/catalog"
	"github.com/apache/iceberg-go/table"
	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// refusingCatalog lists the tables of shop but loads none, and lists nothing of secret.
type refusingCatalog struct{ catalog.Catalog }

func (refusingCatalog) ListTables(_ context.Context, ns table.Identifier) iter.Seq2[table.Identifier, error] {
	return func(yield func(table.Identifier, error) bool) {
		if ns[0] == "secret" {
			yield(nil, errors.New("403 Forbidden"))
			return
		}
		_ = yield(table.Identifier{"shop", "orders"}, nil) && yield(table.Identifier{"shop", "dropped"}, nil)
	}
}

func (refusingCatalog) LoadTable(_ context.Context, ident table.Identifier) (*table.Table, error) {
	if ident[1] == "dropped" {
		return nil, catalog.ErrNoSuchTable
	}
	return nil, errors.New("403 Forbidden")
}

func TestTablesThatCannotBeReadStay(t *testing.T) {
	s := &Source{config: &Config{}, cat: refusingCatalog{}}
	assets, err := s.discoverTables(t.Context(), map[string]table.Identifier{"shop": {"shop"}, "secret": {"secret"}})
	require.NoError(t, err)

	require.Len(t, assets, 1, "a listed table is sent by its name, a dropped one is not")
	assert.Equal(t, "orders", *assets[0].Name)
	want, _ := s.assetMRN("Table", table.Identifier{"shop", "orders"})
	assert.Equal(t, want, *assets[0].MRN)

	under, _ := s.assetMRN("Namespace", table.Identifier{"secret"})
	assert.Equal(t, []pluginsdk.NotRead{{Under: under, Type: "Table", Reason: "The tables of some namespaces could not be listed. The login may lack the right to list them."}}, s.notRead)
}
