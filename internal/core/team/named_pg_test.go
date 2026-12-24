package team

import (
	"testing"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

func TestAnOwnerASourceNamesIsMatchedToWhoIsThere(t *testing.T) {
	db := pgtest.TempDB(t)
	if _, err := db.Exec(t.Context(), `
		INSERT INTO users (username, name, active) VALUES ('ana@example.com', 'Ana Pop', true), ('alice', 'Alice One', true), ('ben', 'Sam Hill', true), ('cleo', 'Sam Hill', true), ('gone@example.com', 'Gone Person', false);
		INSERT INTO user_identities (user_id, provider, provider_user_id, provider_email, provider_data)
			SELECT id, 'github', '1', 'ana@work.example', '{"login":"AnaP"}' FROM users WHERE username = 'ana@example.com';
		INSERT INTO teams (name) VALUES ('Data Platform'), ('Finance'), ('Writers');
		INSERT INTO sso_team_mappings (provider, sso_group_name, team_id, member_role) SELECT 'github', 'acme/docs', id, 'member' FROM teams WHERE name = 'Writers'`); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"@acme/data-platform": "Data Platform",
		"@acme/docs":          "Writers",
		"@anap":               "Ana Pop",
		"ANA@work.example":    "Ana Pop",
		"finance":             "Finance",
		// Marmot's alice need not be GitHub's
		"@alice": "",
		// Two people have this name
		"Sam Hill":         "",
		"gone@example.com": "",
	}
	var names []string
	for name := range want {
		names = append(names, name)
	}
	got, err := NewService(NewPostgresRepository(db)).OwnersNamed(t.Context(), names)
	if err != nil {
		t.Fatal(err)
	}
	for name, owner := range want {
		if o := got[name]; o == nil && owner != "" || o != nil && o.Name != owner {
			t.Errorf("%s: got %+v, want %q", name, o, owner)
		}
	}
	var owned int
	if err := db.QueryRow(t.Context(), `SELECT count(*) FROM asset_owners`).Scan(&owned); err != nil || owned != 0 {
		t.Errorf("%d owners were set, %v", owned, err)
	}
}
