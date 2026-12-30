package team

import (
	"context"
	"slices"
	"testing"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestOwnersChangedIsToldOnlyOfAChange(t *testing.T) {
	db := pgtest.TempDB(t)
	svc := NewService(NewPostgresRepository(db))
	var told []string
	svc.OnAssetOwnersChanged(func(_ context.Context, assetID string) { told = append(told, assetID) })

	var userID string
	if err := db.QueryRow(t.Context(), `INSERT INTO users (username, name) VALUES ('grace', 'Grace') RETURNING id`).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(t.Context(), `INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ('a1', 'orders', 'mrn://asset/table/postgresql/orders', 'Table', '{PostgreSQL}', 'test')`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := svc.AddAssetOwner(t.Context(), "a1", OwnerTypeUser, userID); err != nil {
			t.Fatal(err)
		}
	}
	if err := svc.RemoveAssetOwner(t.Context(), "a1", OwnerTypeUser, userID); err != nil {
		t.Fatal(err)
	}
	if err := svc.RemoveAssetOwner(t.Context(), "a1", OwnerTypeUser, userID); err == nil {
		t.Fatal("an owner that is not there was removed")
	}
	if want := []string{"a1", "a1"}; !slices.Equal(told, want) {
		t.Errorf("told %q, want one for the owner added and one for the owner removed", told)
	}
}
