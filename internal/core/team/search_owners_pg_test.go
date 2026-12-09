package team

import (
	"context"
	"testing"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// The owner picker offers people who can take ownership: active members and those with an invitation still open, not members who have been deactivated.
func TestSearchOwners_LeavesOutDeactivatedMembers_Postgres(t *testing.T) {
	db := pgtest.TempDB(t)
	ctx := context.Background()

	add := func(username string, active bool) string {
		t.Helper()
		var id string
		if err := db.QueryRow(ctx, `INSERT INTO users (username, name, active) VALUES ($1, $1, $2) RETURNING id`, username, active).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	add("pickme-active@example.com", true)
	add("pickme-gone@example.com", false)
	invited := add("pickme-invited@example.com", false)
	if _, err := db.Exec(ctx, `INSERT INTO user_invites (user_id, token_hash, email, expires_at) VALUES ($1, 'hash', 'pickme-invited@example.com', NOW() + interval '7 days')`, invited); err != nil {
		t.Fatal(err)
	}

	owners, err := NewPostgresRepository(db).SearchOwners(ctx, "pickme", 20)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, o := range owners {
		if o.Username != nil {
			got[*o.Username] = true
		}
	}
	if !got["pickme-active@example.com"] || !got["pickme-invited@example.com"] {
		t.Fatalf("owners = %v, want the active and the invited member", got)
	}
	if got["pickme-gone@example.com"] {
		t.Fatalf("owners = %v, the deactivated member is listed", got)
	}
}
