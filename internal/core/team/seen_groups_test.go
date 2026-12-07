package team

import (
	"context"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestGroupNearMatch(t *testing.T) {
	tests := []struct {
		name     string
		mapping  string
		seen     []string
		wantNear string
		wantOK   bool
	}{
		{name: "differs by case", mapping: "Homelab", seen: []string{"admins", "homelab"}, wantNear: "homelab", wantOK: true},
		{name: "differs by surrounding spaces", mapping: "homelab ", seen: []string{"homelab"}, wantNear: "homelab", wantOK: true},
		{name: "seen group has the spaces", mapping: "homelab", seen: []string{" homelab"}, wantNear: " homelab", wantOK: true},
		{name: "case and spaces", mapping: " HomeLab", seen: []string{"homelab"}, wantNear: "homelab", wantOK: true},
		{name: "exact match wins over a near one", mapping: "Homelab", seen: []string{"homelab", "Homelab"}},
		{name: "no close group", mapping: "Homelab", seen: []string{"home-lab", "lab"}},
		{name: "inner spaces are not ignored", mapping: "home lab", seen: []string{"homelab"}},
		{name: "nothing seen", mapping: "Homelab"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			near, ok := GroupNearMatch(tt.mapping, tt.seen)
			if ok != tt.wantOK || near != tt.wantNear {
				t.Fatalf("GroupNearMatch(%q, %q) = %q, %v; want %q, %v", tt.mapping, tt.seen, near, ok, tt.wantNear, tt.wantOK)
			}
		})
	}
}

func TestSeenGroups_Postgres(t *testing.T) {
	ctx := context.Background()
	db := pgtest.TempDB(t)
	svc := NewService(NewPostgresRepository(db))

	if err := svc.RecordSeenGroups(ctx, "generic_oidc", []string{"homelab", "admins", "homelab", ""}); err != nil {
		t.Fatalf("RecordSeenGroups: %v", err)
	}
	if err := svc.RecordSeenGroups(ctx, "okta", []string{"Engineering"}); err != nil {
		t.Fatalf("RecordSeenGroups: %v", err)
	}

	all, err := svc.ListSeenGroups(ctx, "")
	if err != nil || len(all) != 3 {
		t.Fatalf("ListSeenGroups(all) = %d, %v", len(all), err)
	}
	oidc, err := svc.ListSeenGroups(ctx, "generic_oidc")
	if err != nil || len(oidc) != 2 || oidc[0].GroupName != "admins" || oidc[1].GroupName != "homelab" {
		t.Fatalf("ListSeenGroups(generic_oidc) = %+v, %v", oidc, err)
	}

	// A group last sent longer ago than the retention is pruned at the next sign-in, and one sent again is refreshed.
	old := time.Now().Add(-SeenGroupRetention - time.Hour)
	if _, err := db.Exec(ctx, `UPDATE sso_seen_groups SET last_seen_at = $1`, old); err != nil {
		t.Fatal(err)
	}
	if got, err := svc.ListSeenGroups(ctx, ""); err != nil || len(got) != 0 {
		t.Fatalf("expired groups still listed: %d, %v", len(got), err)
	}
	if err := svc.RecordSeenGroups(ctx, "generic_oidc", []string{"homelab"}); err != nil {
		t.Fatalf("RecordSeenGroups: %v", err)
	}
	var rows int
	if err := db.QueryRow(ctx, `SELECT COUNT(*) FROM sso_seen_groups`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Fatalf("rows after prune = %d, want 1", rows)
	}
	got, err := svc.ListSeenGroups(ctx, "generic_oidc")
	if err != nil || len(got) != 1 || got[0].GroupName != "homelab" || time.Since(got[0].LastSeenAt) > time.Minute {
		t.Fatalf("refreshed group = %+v, %v", got, err)
	}
}
