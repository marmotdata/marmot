package madetest

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/core/user"
	"github.com/marmotdata/marmot/internal/metrics"
	"github.com/marmotdata/marmot/internal/plugin"
)

// Services are what a catalogue is loaded through, and what a road to the service can be built from.
type Services struct {
	DB      *pgxpool.Pool
	Assets  asset.Service
	Lineage lineage.Service
	Runs    runs.Service
}

// Open makes the services over an empty, migrated database.
func Open(db *pgxpool.Pool) *Services {
	assets := asset.NewService(asset.NewPostgresRepository(db, noMetrics{}))
	links := lineage.NewService(lineage.NewPostgresRepository(db), assets)
	return &Services{db, assets, links, runs.NewService(runs.NewPostgresRepository(db), assets, links, nil, nil, noMetrics{})}
}

// Principal is a viewer as Marmot knows them, with what the role "user" holds in the database. A visitor has that role by name alone, as at the door of the API.
func (s *Services) Principal(ctx context.Context, v Viewer) (auth.Principal, error) {
	rows, err := s.DB.Query(ctx, `SELECT p.name, p.resource_type, p.action FROM permissions p JOIN role_permissions rp ON rp.permission_id = p.id JOIN roles r ON r.id = rp.role_id WHERE r.name = 'user'`)
	if err != nil {
		return nil, err
	}
	held, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (p user.Permission, err error) {
		return p, row.Scan(&p.Name, &p.ResourceType, &p.Action)
	})
	if err != nil {
		return nil, fmt.Errorf("reading what a user may do: %w", err)
	}
	someone := func(id, name string, role user.Role) auth.Principal {
		return auth.NewUserPrincipal(&user.User{ID: id, Username: name, Name: name, Active: true, Roles: []user.Role{role}})
	}
	reader := auth.NewServiceAccountPrincipal("00000000-0000-0000-0000-0000000000a1", "reader", nil, []string{"assets:view"})
	member := someone("00000000-0000-0000-0000-0000000000a2", "member", user.Role{Name: "user", Permissions: held})
	switch v {
	case Reader:
		return reader, nil
	case Member:
		return member, nil
	case Visitor:
		return someone("00000000-0000-0000-0000-000000000000", "anonymous", user.Role{Name: "user"}), nil
	case Channel:
		return auth.Narrow(member, reader), nil
	case Admin:
		return someone("00000000-0000-0000-0000-0000000000a3", "chief", user.Role{Name: auth.AdminRoleName}), nil
	case Keeper:
		return auth.NewServiceAccountPrincipal("00000000-0000-0000-0000-0000000000a4", "keeper", nil, []string{"ingestion:manage"}), nil
	}
	return nil, fmt.Errorf("no such viewer: %q", v)
}

// Load puts a catalogue in the way pipelines do: a daily pipeline for each source, whose first run is then dated back to its day, and a second run now for all but the late ones. The catalogue has to be made for about now, since runs take their day from the server.
func (s *Services) Load(ctx context.Context, c *Catalogue) error {
	var sources []string
	for _, t := range c.Things {
		if !t.Unseen && !slices.Contains(sources, t.Provider) {
			sources = append(sources, t.Provider)
		}
	}
	for _, p := range sources {
		if _, err := s.DB.Exec(ctx, `INSERT INTO ingestion_schedules (name, plugin_id, cron_expression) VALUES ($1, left(lower($2), 200), '0 3 * * *')`, c.Pipeline(p), p); err != nil {
			return fmt.Errorf("scheduling %s: %w", p, err)
		}
	}
	for _, t := range c.Things {
		if t.Placeholder {
			if _, err := s.DB.Exec(ctx, `INSERT INTO assets (id, name, mrn, type, providers, created_by, is_stub) VALUES (gen_random_uuid()::text, $1, $2, $3, ARRAY[$4], 'openlineage', true)`, last(t.Name), t.MRN, t.Type, t.Provider); err != nil {
				return fmt.Errorf("a placeholder: %w", err)
			}
		}
	}
	first := slices.DeleteFunc(slices.Clone(sources), func(p string) bool { return slices.Contains(c.Fresh, p) })
	second := slices.DeleteFunc(slices.Clone(sources), func(p string) bool { return slices.Contains(c.Late, p) })
	// The things of all sources come before the links, so that no link makes a placeholder of a thing that is on its way
	none, old, all := func(Link) bool { return false }, func(l Link) bool { return !l.New }, func(Link) bool { return true }
	for _, links := range []func(Link) bool{none, old} {
		for _, p := range first {
			if err := s.run(ctx, c, p, links, false); err != nil {
				return err
			}
		}
	}
	if err := s.ago(ctx, c.Now.Sub(c.Now.AddDate(0, 0, -30))); err != nil {
		return err
	}
	// A run that leaves a link out takes it away, so the links of the first run are in both
	for _, links := range []func(Link) bool{old, all} {
		for _, p := range second {
			now := links
			if links(Link{}) && !links(Link{New: true}) && slices.Contains(c.Fresh, p) {
				now = none
			}
			if err := s.run(ctx, c, p, now, true); err != nil {
				return err
			}
		}
	}
	if err := s.marmots(ctx, c); err != nil {
		return err
	}
	return s.check(ctx, c)
}

// run is one run of a source's pipeline. A link belongs to the source of what it leads to.
func (s *Services) run(ctx context.Context, c *Catalogue, provider string, links func(Link) bool, news bool) error {
	var things []runs.CreateAssetInput
	for _, t := range c.Things {
		if t.Provider == provider && !t.Unseen && !t.Placeholder && (news || !t.New) {
			things = append(things, runs.CreateAssetInput{Name: t.Name, MRN: &t.MRN, Type: t.Type, Providers: []string{t.Provider}, Metadata: t.metadata()})
		}
	}
	var edges []runs.LineageInput
	for _, l := range c.Links {
		if links(l) && l.To.Provider == provider && l.means != unsaid && !l.From.Unseen {
			edges = append(edges, runs.LineageInput{Source: l.From.MRN, Target: l.To.MRN, Type: l.Relation})
		}
	}
	var schedule string
	pipeline := c.Pipeline(provider)
	if err := s.DB.QueryRow(ctx, `SELECT id::text FROM ingestion_schedules WHERE name = $1`, pipeline).Scan(&schedule); err != nil {
		return err
	}
	run, err := s.Runs.StartRunAs(ctx, pipeline, provider, "tester", "schedule:"+schedule, plugin.RawPluginConfig{})
	if err != nil {
		return fmt.Errorf("starting a run of %s: %w", provider, err)
	}
	got, err := s.Runs.ProcessEntities(ctx, run.RunID, things, edges, nil, nil, nil, pipeline, provider)
	if err != nil {
		return fmt.Errorf("a run of %s: %w", provider, err)
	}
	for _, a := range got.Assets {
		if a.Error != "" {
			return fmt.Errorf("a run of %s: %s: %s", provider, a.MRN, a.Error)
		}
	}
	if err := s.Runs.CompleteRun(ctx, run.RunID, plugin.StatusCompleted, &plugin.RunSummary{}, ""); err != nil {
		return err
	}
	_, err = s.DB.Exec(ctx, `INSERT INTO asset_schedules (asset_id, schedule_id) SELECT id, $1::uuid FROM assets WHERE providers = ARRAY[$2] AND NOT is_stub ON CONFLICT (asset_id, schedule_id) DO UPDATE SET updated_at = now()`, schedule, provider)
	if err == nil {
		_, err = s.DB.Exec(ctx, `UPDATE ingestion_schedules SET last_run_at = now() WHERE id = $1::uuid`, schedule)
	}
	return err
}

func (t *Thing) metadata() map[string]any {
	all := maps.Clone(t.Meta)
	if t.Address != "" {
		if all == nil {
			all = map[string]any{}
		}
		all["url"] = t.Address
	}
	return all
}

// from is what its other metadata says of where it is from.
func (t *Thing) from() string {
	if by, ok := t.Meta["managed_by"].([]any); ok {
		return by[0].(map[string]any)["source"].(string)
	}
	from, _ := t.Meta["repo_url"].(string)
	return from
}

// ago dates everything back that a run writes.
func (s *Services) ago(ctx context.Context, by time.Duration) error {
	for _, set := range []string{
		`assets SET created_at = created_at - $1::interval, updated_at = updated_at - $1::interval, last_sync_at = last_sync_at - $1::interval`,
		`asset_contributions SET first_seen_at = first_seen_at - $1::interval, last_seen_at = last_seen_at - $1::interval, changed_at = changed_at - $1::interval`,
		`lineage_edges SET created_at = created_at - $1::interval, last_seen_at = last_seen_at - $1::interval`,
		`runs SET started_at = started_at - $1::interval, completed_at = completed_at - $1::interval`,
		`run_entities SET created_at = created_at - $1::interval`,
		`run_checkpoints SET created_at = created_at - $1::interval`,
		`asset_schedules SET created_at = created_at - $1::interval, updated_at = updated_at - $1::interval`,
		`ingestion_schedules SET created_at = created_at - $1::interval, updated_at = updated_at - $1::interval, last_run_at = last_run_at - $1::interval`,
	} {
		if _, err := s.DB.Exec(ctx, `UPDATE `+set, by); err != nil {
			return fmt.Errorf("dating back %.20s: %w", set, err)
		}
	}
	return nil
}

// marmots are what no run writes: agents, facts nobody confirmed, what was seen being looked at, old MRNs, and an event from the future.
func (s *Services) marmots(ctx context.Context, c *Catalogue) error {
	b := &pgx.Batch{}
	for _, t := range c.Things {
		if t.Unseen {
			b.Queue(`INSERT INTO assets (id, name, mrn, type, providers, created_by, is_stub) VALUES (gen_random_uuid()::text, $1, $2, $3, ARRAY[$4], 'marmot', $5)`, t.Name, t.MRN, t.Type, t.Provider, t.Type != "Agent")
			if t.Type != "Agent" {
				b.Queue(`INSERT INTO knowledge_entries (asset_id, kind, status, confirm_by, origin) SELECT id, 'fact', 'suggested', current_date + 14, '{}' FROM assets WHERE mrn = $1`, t.MRN)
			}
		}
		if t.Old != "" {
			b.Queue(`INSERT INTO mrn_aliases (alias, kind, entity_id) SELECT $1::text, 'asset', id FROM assets WHERE mrn = $2`, t.Old, t.MRN)
			b.Queue(`INSERT INTO run_history (id, asset_id, run_id, job_namespace, job_name, event_type, event_time) SELECT gen_random_uuid()::text, id, 'later', 'made', 'later', 'COMPLETE', '2099-01-01' FROM assets WHERE mrn = $1`, t.MRN)
		}
	}
	for _, l := range c.Links {
		if l.means == unsaid || l.From.Unseen {
			origin := "declared"
			if l.means == unsaid {
				origin = "observed"
			}
			b.Queue(`WITH event AS (INSERT INTO lineage_events (event_id, event_time, event_type, event_data) VALUES (gen_random_uuid(), now(), 'DIRECT', '{}') RETURNING event_id)
				INSERT INTO lineage_edges (id, source_mrn, target_mrn, event_id, type, origin) SELECT gen_random_uuid(), $1, $2, event_id, $3, $4 FROM event`, l.From.MRN, l.To.MRN, l.Relation, origin)
		}
	}
	if err := s.DB.SendBatch(ctx, b).Close(); err != nil {
		return fmt.Errorf("what no run writes: %w", err)
	}
	return nil
}

// check finds where what is stored isn't what was made, which would make every judgement worthless.
func (s *Services) check(ctx context.Context, c *Catalogue) error {
	var wrong []error
	stored := map[string]bool{}
	note := func(what string) { stored[what] = true }
	rows, err := s.DB.Query(ctx, `SELECT 'thing ' || mrn || E'\x01' || name || E'\x01' || type || E'\x01' || (created_at > $1)::text || E'\x01' || (is_stub AND NOT EXISTS (SELECT 1 FROM knowledge_entries WHERE asset_id = assets.id))::text || E'\x01' || COALESCE(metadata->>'url', '') || COALESCE(metadata->>'repo_url', '') || COALESCE(metadata#>>'{managed_by,0,source}', '') FROM assets
		UNION ALL SELECT 'link ' || source_mrn || E'\x01' || target_mrn || E'\x01' || type || E'\x01' || (created_at > $1)::text FROM lineage_edges`, c.Since)
	if err != nil {
		return err
	}
	made := map[string]bool{}
	for _, t := range c.Things {
		name := t.Name
		if t.Placeholder {
			name = last(t.Name)
		}
		made[fmt.Sprintf("thing %s\x01%s\x01%s\x01%v\x01%v\x01%s", t.MRN, name, t.Type, t.New || t.Unseen || slices.Contains(c.Fresh, t.Provider), t.Placeholder, t.Address+t.from())] = true
	}
	for _, l := range c.Links {
		made[fmt.Sprintf("link %s\x01%s\x01%s\x01%v", l.From.MRN, l.To.MRN, lineage.Relation(l.Relation), l.New || l.means == unsaid || l.From.Unseen || slices.Contains(c.Fresh, l.To.Provider) || slices.Contains(c.Fresh, l.From.Provider))] = true
	}
	var one string
	if _, err := pgx.ForEachRow(rows, []any{&one}, func() error { note(one); return nil }); err != nil {
		return err
	}
	for m := range made {
		if !stored[m] {
			wrong = append(wrong, fmt.Errorf("not stored: %.300q", m))
		}
	}
	for m := range stored {
		if !made[m] {
			wrong = append(wrong, fmt.Errorf("not made: %.300q", m))
		}
	}
	if len(wrong) > 0 {
		return fmt.Errorf("%s: %d differ: %w", c.Name, len(wrong), errors.Join(wrong[:min(6, len(wrong))]...))
	}
	return nil
}

// LoadPlain puts a big catalogue in by plain copying, with all first seen 30 days ago.
func (s *Services) LoadPlain(ctx context.Context, c *Catalogue) error {
	then := c.Now.AddDate(0, 0, -30)
	if _, err := s.DB.CopyFrom(ctx, pgx.Identifier{"assets"}, []string{"id", "name", "mrn", "type", "providers", "created_by", "created_at", "updated_at", "last_sync_at"}, pgx.CopyFromSlice(len(c.Things), func(i int) ([]any, error) {
		t := c.Things[i]
		return []any{fmt.Sprintf("made-%d", i), t.Name, t.MRN, t.Type, []string{t.Provider}, "tester", then, then, c.Now}, nil
	})); err != nil {
		return err
	}
	const event = "00000000-0000-0000-0000-000000000001"
	if _, err := s.DB.Exec(ctx, `INSERT INTO lineage_events (event_id, event_time, event_type, event_data) VALUES ($1, now(), 'DIRECT', '{}')`, event); err != nil {
		return err
	}
	if _, err := s.DB.CopyFrom(ctx, pgx.Identifier{"lineage_edges"}, []string{"source_mrn", "target_mrn", "event_id", "type", "created_at"}, pgx.CopyFromSlice(len(c.Links), func(i int) ([]any, error) {
		l := c.Links[i]
		return []any{l.From.MRN, l.To.MRN, event, l.Relation, then}, nil
	})); err != nil {
		return err
	}
	_, err := s.DB.Exec(ctx, `ANALYZE`)
	return err
}

type noMetrics struct{}

func (noMetrics) RecordSearchQuery(context.Context, string, string)               {}
func (noMetrics) RecordAssetView(context.Context, string, string, string, string) {}
func (noMetrics) RecordDBQuery(context.Context, string, time.Duration, bool)      {}
func (noMetrics) WrapDBQuery(_ context.Context, _ string, fn func() error) error  { return fn() }
func (noMetrics) RecordCustomMetrics(context.Context, []metrics.Metric) error     { return nil }
