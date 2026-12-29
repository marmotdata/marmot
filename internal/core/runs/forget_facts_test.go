package runs

import (
	"testing"

	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestWhatWasCountedGoesWithTheSwitch(t *testing.T) {
	t.Parallel()
	repo, ctx := newPostgresRepo(t)
	svc := NewScheduleService(repo)
	on, off := true, false
	config := map[string]interface{}{}
	for name, c := range map[string]struct {
		change func(s *Schedule) error
		left   int
		use    int
	}{
		"check_tables off": {func(s *Schedule) error {
			_, err := svc.UpdateScheduleWithDetails(ctx, s.ID, s.Name, s.PluginID, config, "", true, true, false, ScheduleDetails{CheckTables: &off})
			return err
		}, 0, 0},
		"no queries any more": {func(s *Schedule) error {
			_, err := svc.UpdateSchedule(ctx, s.ID, s.Name, s.PluginID, config, "", true, false, false)
			return err
		}, 0, 0},
		"renamed": {func(s *Schedule) error {
			_, err := svc.UpdateSchedule(ctx, s.ID, s.Name+"-new", s.PluginID, config, "", true, true, false)
			return err
		}, 0, 1},
		"deleted": {func(s *Schedule) error { return svc.DeleteSchedule(ctx, s.ID) }, 0, 0},
		"served from elsewhere": {func(s *Schedule) error {
			_, err := repo.db.Exec(ctx, `UPDATE ingestion_schedules SET managed_by = 'operator' WHERE id = $1`, s.ID)
			require.NoError(t, err)
			by, id := "operator", uuid.NewString()
			return repo.ClaimServedSources(ctx, []*Schedule{{Name: s.Name, PluginID: s.PluginID, Config: config, Queryable: true, ServedByType: &by, ServedByID: &id}})
		}, 0, 0},
		"paused": {func(s *Schedule) error {
			_, err := svc.UpdateSchedule(ctx, s.ID, s.Name, s.PluginID, config, "", false, true, false)
			return err
		}, 1, 1},
		"another time": {func(s *Schedule) error {
			_, err := svc.UpdateSchedule(ctx, s.ID, s.Name, s.PluginID, config, "0 3 * * *", true, true, false)
			return err
		}, 1, 1},
	} {
		t.Run(name, func(t *testing.T) {
			source := "shop-" + uuid.NewString()[:8]
			s, err := svc.CreateScheduleWithDetails(ctx, source, "postgresql", config, "", true, true, false, nil, ScheduleDetails{CheckTables: &on})
			require.NoError(t, err)
			asset := uuid.NewString()
			_, err = repo.db.Exec(ctx, `INSERT INTO assets (id, name, mrn, type, providers, created_by, created_at, updated_at) VALUES ($1::text, 'jobs', 'mrn://asset/table/postgresql/' || $1::text, 'Table', '{PostgreSQL}', 'test', now(), now())`, asset)
			require.NoError(t, err)
			_, err = repo.db.Exec(ctx, `INSERT INTO asset_facts (asset_id, field_path, kind, fact, source) VALUES ($1, 'status', 'counts', '{}', $2), ($1, 'status', 'counts', '{}', 'other'), ($1, '', 'refused', '{}', $2)`, asset, source)
			require.NoError(t, err)
			_, err = repo.db.Exec(ctx, `INSERT INTO asset_use (schedule_id, asset_id, counter, read_at, since, clean_at, mark) VALUES ($1, $2, 5, now(), now(), now(), '')`, s.ID, asset)
			require.NoError(t, err)

			require.NoError(t, c.change(s))

			count := func(of, kind string) (n int) {
				require.NoError(t, repo.db.QueryRow(ctx, `SELECT count(*) FROM asset_facts WHERE asset_id = $1 AND source = $2 AND kind = $3`, asset, of, kind).Scan(&n))
				return n
			}
			assert.Equal(t, c.left, count(source, "counts"))
			var uses int
			require.NoError(t, repo.db.QueryRow(ctx, `SELECT count(*) FROM asset_use WHERE asset_id = $1`, asset).Scan(&uses))
			assert.Equal(t, c.use, uses, "how much it is used at its source")
			assert.Equal(t, 1, count("other", "counts"), "another source's stay")
			assert.Equal(t, 1, count(source, "refused"), "what people said is no pipeline's, though it has the same name")
		})
	}
}
