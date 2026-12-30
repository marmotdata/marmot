package assetrule

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/store/postgres/pgtest"
)

// A rule is looked at again whenever an asset changes, on assets that pipelines find and on those that people made.
func TestARuleDoesNotBringBackATermSomebodyTookOff(t *testing.T) {
	const term, ana, rule = "00000000-0000-0000-0000-0000000000dd", "00000000-0000-0000-0000-000000000001", "00000000-0000-0000-0000-0000000000ff"
	for name, writer := range map[string]string{"found by a pipeline": "run:shop/postgresql", "made by a person": "api:user:" + ana} {
		t.Run(name, func(t *testing.T) {
			db := pgtest.TempDB(t)
			_, err := db.Exec(t.Context(), `
				INSERT INTO users (id, username, name) VALUES ('`+ana+`', 'ana', 'Ana');
				INSERT INTO glossary_terms (id, name, definition) VALUES ('`+term+`', 'Order', 'An order');
				INSERT INTO assets (id, name, mrn, type, providers, created_by) VALUES ('orders', 'orders', 'mrn://asset/table/postgresql/shop.orders', 'Table', '{PostgreSQL}', 'test');`)
			require.NoError(t, err)
			role := asset.RoleNative
			if writer == "api:user:"+ana {
				role = asset.RoleManual
			}
			_, err = db.Exec(t.Context(), `INSERT INTO asset_contributions (asset_id, writer, role, fields) VALUES ('orders', $1, $2, '{"type": "Table"}')`, writer, role)
			require.NoError(t, err)
			assets, rules := asset.NewPostgresRepository(db, quietRecorder{}), NewPostgresMembershipRepository(db, quietRecorder{})
			linked := func() int {
				terms, err := assets.GetTerms(t.Context(), "orders")
				require.NoError(t, err)
				return len(terms)
			}
			apply := func() {
				require.NoError(t, rules.CreateTermMemberships(t.Context(), rule, []string{term}, []string{"orders"}))
			}

			apply()
			assert.Equal(t, 1, linked())
			require.NoError(t, assets.RemoveTerm(t.Context(), "orders", term))
			apply()
			assert.Equal(t, 0, linked())
			require.NoError(t, assets.AddTerms(t.Context(), "orders", []string{term}, "user", ana))
			assert.Equal(t, 1, linked())
		})
	}
}
