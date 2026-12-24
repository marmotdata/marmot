package team

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// By someone who did not build it: who an owner named by a source is taken for, one name at a time.
func TestTesterAnOwnerIsNobodyUnlessItIsSurelyThem(t *testing.T) {
	db := pgtest.TempDB(t)
	if _, err := db.Exec(t.Context(), `
		INSERT INTO teams (name) VALUES ('Data'), ('Writers'), ('C++'), ('R&D'), ('R D'), ('データ'), ('Données'), ('Finance'), ('Money'), ('North'), ('South'), ('Red');
		INSERT INTO sso_team_mappings (provider, sso_group_name, team_id, member_role)
			SELECT v.p, v.g, t.id, 'member' FROM (VALUES ('github', 'acme/data', 'Data'), ('github', 'acme/docs', 'Writers'), ('okta', 'finance', 'Money'), ('okta', 'sales', 'North'), ('google', 'sales', 'South')) v(p, g, n) JOIN teams t ON t.name = v.n;
		INSERT INTO users (username, name, active) VALUES
			('ada1', 'Ada Moss', true), ('ada2', 'Ada Moss', false), ('red', 'Someone Else', true), ('t1@x.io', 'Twin One', true), ('t2@x.io', 'Twin Two', true),
			('many@x.io', 'Many Ways', true), ('left@x.io', 'Left Us', false), ('lab@x.io', 'Lab Only', true), ('shared@x.io', 'Shared A', true), ('sb', 'Shared B', true);
		INSERT INTO user_identities (user_id, provider, provider_user_id, provider_email, provider_data)
			SELECT u.id, v.p, v.i, v.e, v.d::jsonb FROM (VALUES
				('t1@x.io', 'github', '1', 't1@x.io', '{"login":"twin"}'), ('t2@x.io', 'github', '2', 't2@x.io', '{"login":"Twin"}'),
				('many@x.io', 'github', '3', 'many@x.io', '{"login":"many"}'), ('many@x.io', 'google', '4', 'many@x.io', '{}'), ('many@x.io', 'okta', '5', 'Many@Work.io', '{"login":["odd"]}'),
				('left@x.io', 'github', '6', 'left@x.io', '{"login":"left"}'), ('lab@x.io', 'gitlab', '7', 'lab@x.io', '{"login":"lab"}'), ('sb', 'google', '8', 'shared@x.io', '{}')) v(u, p, i, e, d) JOIN users u ON u.username = v.u`); err != nil {
		t.Fatal(err)
	}
	counts := func() (n [5]int) {
		if err := db.QueryRow(t.Context(), `SELECT (SELECT count(*) FROM users), (SELECT count(*) FROM teams), (SELECT count(*) FROM team_members), (SELECT count(*) FROM asset_owners), (SELECT count(*) FROM notifications)`).Scan(&n[0], &n[1], &n[2], &n[3], &n[4]); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before, s := counts(), NewService(NewPostgresRepository(db))
	for _, c := range []struct{ name, want, why string }{
		{"@acme/data", "Data", "single sign-on says so"},
		{"@acme/docs", "Writers", "single sign-on says so"},
		{"@other/data", "", "the Data team here is acme's by its single sign-on group, and this is another organisation's"},
		{"@other/eu/data", "", "the same, in a group of a group"},
		{"@acme/r-d", "", "R&D and R D have one slug"},
		{"c", "", "a plain C is not the team C++"},
		{"データ", "データ", "a name in another script"},
		{"数据", "", "another name in another script"},
		{"@acme/données", "Données", "letters with accents"},
		{"finance", "", "the team Finance, or the group of that name that is the team Money"},
		{"sales", "", "a group of that name with two providers"},
		{"red", "", "a team and a person"},
		{"Ada Moss", "", "two had this name and one has left, so it may be either"},
		{"@twin", "", "two people with one login"},
		{"@many", "Many Ways", "one person with three identities"},
		{"many@work.io", "Many Ways", "an address of a second identity"},
		{"@left", "", "has left"},
		{"left@x.io", "", "has left"},
		{"@lab", "", "a login of GitLab, not of GitHub"},
		{"@red", "", "a username here is no GitHub login"},
		{"shared@x.io", "", "an address two people have"},
		{"", "", "nothing"}, {"@", "", "nothing"}, {"/", "", "nothing"}, {"@acme/", "", "nothing"}, {"@/", "", "nothing"}, {"%", "", "a wildcard"}, {"' OR true --", "", "SQL"},
		{strings.Repeat("é", 200000), "", "very long"},
	} {
		got, err := s.OwnersNamed(t.Context(), []string{c.name})
		if err != nil {
			t.Errorf("%.40q: %v", c.name, err)
			continue
		}
		if o := got[c.name]; o == nil && c.want != "" || o != nil && o.Name != c.want {
			name := "nobody"
			if o != nil {
				name = o.Type + " " + o.Name
			}
			t.Errorf("%.40q is taken for %s, want %q: %s", c.name, name, c.want, c.why)
		}
	}
	if after := counts(); after != before {
		t.Errorf("reading changed the counts of users, teams, members, owners and notifications from %v to %v", before, after)
	}
}

// How long five owners of one asset take among 10,000 people and 1,000 teams. Set MARMOT_TESTER_TIMES to run it.
func TestTesterWhatNamedOwnersCost(t *testing.T) {
	if os.Getenv("MARMOT_TESTER_TIMES") == "" {
		t.Skip("MARMOT_TESTER_TIMES is not set")
	}
	db := pgtest.TempDB(t)
	if _, err := db.Exec(t.Context(), `
		INSERT INTO users (username, name, active) SELECT 'user' || i || '@x.io', 'Person ' || i, i % 10 > 0 FROM generate_series(1, 10000) i;
		INSERT INTO user_identities (user_id, provider, provider_user_id, provider_email, provider_data) SELECT id, 'github', id::text, username, jsonb_build_object('login', split_part(username, '@', 1), 'bio', repeat('x', 1500)) FROM users;
		INSERT INTO teams (name) SELECT 'Team Number ' || i FROM generate_series(1, 1000) i;
		INSERT INTO sso_team_mappings (provider, sso_group_name, team_id, member_role) SELECT 'github', 'acme/' || replace(lower(name), ' ', '-'), id, 'member' FROM teams;
		ANALYZE users; ANALYZE user_identities; ANALYZE teams; ANALYZE sso_team_mappings`); err != nil {
		t.Fatal(err)
	}
	s := NewService(NewPostgresRepository(db))
	for label, names := range map[string][]string{
		"five found":   {"@acme/team-number-7", "@user11", "user21@x.io", "Person 31", "Team Number 9"},
		"five unknown": {"@acme/none", "@none", "none@x.io", "No One", "none"},
		"five logins":  {"@user1", "@user2", "@user3", "@user4", "@user5"},
	} {
		var all []time.Duration
		for range 30 {
			begin := time.Now()
			if _, err := s.OwnersNamed(context.Background(), names); err != nil {
				t.Fatal(err)
			}
			all = append(all, time.Since(begin))
		}
		slices.Sort(all)
		t.Logf("%s: median %v, slowest %v", label, all[15], all[29])
	}
}
