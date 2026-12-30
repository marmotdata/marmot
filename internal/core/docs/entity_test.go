package docs

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

const (
	ordersID   = "0b8f6f0e-3f0b-4c55-9f0e-1f6f3a0f7c11"
	ordersMRN  = "mrn://asset/table/postgres/orders"
	refundsMRN = "mrn://asset/table/postgres/refunds"
	productID  = "7b0f7c1e-6f0e-4a63-9d55-0d2d5c1d9a11"
	nobodyID   = "11111111-1111-4111-8111-111111111111"
)

func withEntities(t *testing.T) *Service {
	t.Helper()
	db := pgtest.TempDB(t)
	_, err := db.Exec(t.Context(), `
		INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES
			('`+ordersID+`', 'orders', '`+ordersMRN+`', 'Table', '{postgres}', 'ada'),
			('22222222-2222-4222-8222-222222222222', 'refunds', '`+refundsMRN+`', 'Table', '{postgres}', 'ada')`)
	require.NoError(t, err)
	_, err = db.Exec(t.Context(), `INSERT INTO mrn_aliases (alias, kind, entity_id, reason) VALUES ('mrn://asset/table/postgres/old_orders', 'asset', $1, 'renamed')`, ordersID)
	require.NoError(t, err)
	_, err = db.Exec(t.Context(), `INSERT INTO data_products (id, name) VALUES ($1, 'Sales')`, productID)
	require.NoError(t, err)
	return NewService(NewPostgresRepository(db))
}

// Whatever a caller names an asset by, its pages are kept and found under its MRN.
func TestAPageIsKeptUnderOneNameWhateverItWasAskedForBy(t *testing.T) {
	s := withEntities(t)
	names := []string{ordersID, ordersMRN, "mrn://table/postgres/orders", "mrn://asset/table/postgres/old_orders"}
	content := "Loaded nightly."
	for _, name := range names {
		p, err := s.CreatePage(t.Context(), EntityTypeAsset, name, CreatePageInput{Title: name, Content: &content}, nil)
		require.NoError(t, err, name)
		assert.Equal(t, ordersMRN, p.EntityID, name)
	}
	for _, name := range names {
		tree, err := s.GetPageTree(t.Context(), EntityTypeAsset, name)
		require.NoError(t, err, name)
		assert.Len(t, tree.Pages, len(names), name)
		_, total, err := s.SearchPages(t.Context(), EntityTypeAsset, name, "nightly", 10, 0)
		require.NoError(t, err, name)
		assert.Equal(t, len(names), total, name)
		stats, err := s.GetStorageStats(t.Context(), EntityTypeAsset, name)
		require.NoError(t, err, name)
		assert.Equal(t, len(names), stats.PageCount, name)
	}
}

func TestAPageForNothingIsRefused(t *testing.T) {
	s := withEntities(t)
	for _, at := range []struct {
		kind EntityType
		id   string
	}{
		{EntityTypeAsset, nobodyID},
		{EntityTypeAsset, "orders"},
		{EntityTypeAsset, "mrn://asset/table/postgres/nothing"},
		{EntityTypeAsset, productID},
		{EntityTypeDataProduct, ordersID},
		{EntityTypeDataProduct, "Sales"},
	} {
		_, err := s.CreatePage(t.Context(), at.kind, at.id, CreatePageInput{Title: "Notes"}, nil)
		require.ErrorIs(t, err, ErrEntityNotFound, at.id)
		_, err = s.GetPageTree(t.Context(), at.kind, at.id)
		require.ErrorIs(t, err, ErrEntityNotFound, at.id)
	}
	_, err := s.CreatePage(t.Context(), EntityTypeDataProduct, productID, CreatePageInput{Title: "Notes"}, nil)
	require.NoError(t, err)
}

// A page under another asset's page, or under itself, would be in no tree.
func TestAPageIsNotPutWhereNobodySeesIt(t *testing.T) {
	s := withEntities(t)
	page := func(entity, title string, parent *string) *Page {
		p, err := s.CreatePage(t.Context(), EntityTypeAsset, entity, CreatePageInput{Title: title, ParentID: parent}, nil)
		require.NoError(t, err)
		return p
	}
	top, other := page(ordersMRN, "Top", nil), page(refundsMRN, "Other", nil)
	child := page(ordersMRN, "Child", &top.ID)
	missing, noID := nobodyID, "the runbook"
	for _, parent := range []*string{&other.ID, &missing, &noID} {
		_, err := s.CreatePage(t.Context(), EntityTypeAsset, ordersMRN, CreatePageInput{Title: "Lost", ParentID: parent}, nil)
		require.ErrorIs(t, err, ErrInvalidInput)
	}
	for _, parent := range []*string{&other.ID, &missing, &noID, &top.ID, &child.ID} {
		_, err := s.MovePage(t.Context(), top.ID, MovePageInput{ParentID: parent})
		require.ErrorIs(t, err, ErrInvalidInput)
	}
	second := page(ordersMRN, "Second", nil)
	_, err := s.MovePage(t.Context(), child.ID, MovePageInput{ParentID: &second.ID})
	require.NoError(t, err)
	_, err = s.MovePage(t.Context(), child.ID, MovePageInput{})
	require.NoError(t, err)
}
