package postgres_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

const (
	// everyRole is each role with what it grants, deleted ones too.
	everyRole = `
		SELECT format('%s system=%s deleted=%s: %s', r.name, r.is_system, r.deleted_at IS NOT NULL,
		              (SELECT string_agg(p.resource_type || ':' || p.action, ' ' ORDER BY p.resource_type, p.action)
		                 FROM role_permissions rp JOIN permissions p ON p.id = rp.permission_id WHERE rp.role_id = r.id))
		  FROM roles r ORDER BY r.name, r.id`
	analystRole = "analyst system=t deleted=f: assets:query"
)

func TestTheAnalystRoleMayQueryAndNothingElse(t *testing.T) {
	number := numberOf(t, "analyst_role")
	pool := pgtest.EmptyDB(t)
	migrateTo(t, pool, number-1)
	exec(t, pool, `INSERT INTO roles (name, description) VALUES ('reader', 'Made by hand');
		INSERT INTO role_permissions SELECT r.id, p.id FROM roles r, permissions p WHERE r.name = 'reader' AND p.name IN ('view_assets', 'query_assets')`)
	before := lines(t, pool, everyRole)

	up := migrateTo(t, pool, number)[number-1].UpSQL
	want := append([]string{}, before...)
	want = append(want, analystRole)
	assert.ElementsMatch(t, want, lines(t, pool, everyRole), "no other role is touched")
	exec(t, pool, up)
	assert.ElementsMatch(t, want, lines(t, pool, everyRole), "running it again changes nothing")

	exec(t, pool, `
		INSERT INTO users (username, name) VALUES ('ada', 'Ada');
		INSERT INTO service_accounts (name) VALUES ('reports');
		INSERT INTO user_roles SELECT u.id, r.id FROM users u, roles r WHERE u.username = 'ada' AND r.name IN ('analyst', 'reader');
		INSERT INTO service_account_roles SELECT s.id, r.id FROM service_accounts s, roles r WHERE r.name IN ('analyst', 'reader')`)
	migrateTo(t, pool, number-1)
	assert.Equal(t, before, lines(t, pool, everyRole), "the way back takes its own role alone, also from who holds it")
	assert.Equal(t, []string{"ada reader", "reports reader"}, lines(t, pool, `
		SELECT u.username || ' ' || r.name FROM user_roles JOIN users u ON u.id = user_id JOIN roles r ON r.id = role_id WHERE u.username = 'ada'
		UNION ALL SELECT s.name || ' ' || r.name FROM service_account_roles JOIN service_accounts s ON s.id = service_account_id JOIN roles r ON r.id = role_id ORDER BY 1`))
}

func TestAnAnalystRoleThatWasThereIsLeftAlone(t *testing.T) {
	number := numberOf(t, "analyst_role")
	for name, there := range map[string]string{
		"in use":               `INSERT INTO roles (name, description) VALUES ('analyst', 'Ours')`,
		"deleted":              `INSERT INTO roles (name, description, deleted_at) VALUES ('analyst', 'Ours', NOW())`,
		"in capitals":          `INSERT INTO roles (name, description) VALUES ('Analyst', 'Ours')`,
		"deleted, in capitals": `INSERT INTO roles (name, description, deleted_at) VALUES ('ANALYST', 'Ours', NOW())`,
	} {
		t.Run(name, func(t *testing.T) {
			pool := pgtest.EmptyDB(t)
			migrateTo(t, pool, number-1)
			exec(t, pool, there)
			before := lines(t, pool, everyRole)
			require.Len(t, before, 3)
			migrateTo(t, pool, number)
			assert.Equal(t, before, lines(t, pool, everyRole), "nothing is added or granted")
			migrateTo(t, pool, number-1)
			assert.Equal(t, before, lines(t, pool, everyRole), "nor is it taken away on the way back")
		})
	}
}
