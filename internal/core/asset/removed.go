package asset

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"
)

// Removal is what becomes of an asset with its last writer's words.
type Removal int

const (
	// NoRemoval only tells what withdrawing would leave.
	NoRemoval Removal = iota
	// RemovedForGood is a deletion somebody asked for.
	RemovedForGood
	// RemovedByRun is a run no longer sending the asset, which may be a right its login lost or a filter, so what sending it again would not bring back is noted for a while.
	RemovedByRun
	// RemovedWithPipeline is somebody deleting a pipeline with everything it sent. What people wrote is put away all the same, for a pipeline that sends the asset again.
	RemovedWithPipeline
)

// KeptAfterRemoval is, in SQL, for how long a removed asset can come back as it was.
const KeptAfterRemoval = "INTERVAL '90 days'"

// Removed is an asset a run removed lately.
type Removed struct {
	ID  string
	MRN string
	// OldMRNs are the other MRNs it answered to.
	OldMRNs []string
	// Writer is the source that sent it last.
	Writer    string
	CreatedAt time.Time
	// Off is what its last writer had noted of what people took off it, as JSON.
	Off string
	// Words is set when people had written on it, which is put away and comes back with it.
	Words bool
	// Marks is set when people had written on it and whoever asks had not sent it. Then what is created is another asset with its marks alone.
	Marks bool
}

// leaveOff takes the tags and links off an asset that people had taken off it before a run removed it.
func (was Removed) leaveOff(a *Asset) error {
	var off struct {
		Tags  []string       `json:"tags_off"`
		Links []ExternalLink `json:"links_off"`
	}
	if err := json.Unmarshal([]byte(was.Off), &off); err != nil {
		return fmt.Errorf("decoding what people took off: %w", err)
	}
	a.Tags = slices.DeleteFunc(slices.Clone(a.Tags), func(tag string) bool { return slices.Contains(off.Tags, tag) })
	a.ExternalLinks = slices.DeleteFunc(slices.Clone(a.ExternalLinks), func(l ExternalLink) bool {
		return slices.ContainsFunc(off.Links, func(o ExternalLink) bool { return o.URL == l.URL })
	})
	return nil
}

// noteRemoval notes what an asset loses with its deletion and no source sends: who follows it, the data products it was put in by hand, the tasks about it, the lineage people drew and what people took off it. It returns the asset's MRN. off is what its last writer had noted of the latter. What is still to be given back from an earlier removal stays noted.
func noteRemoval(ctx context.Context, tx pgx.Tx, id, writer, off string) (string, error) {
	var mrn string
	err := tx.QueryRow(ctx, `
		WITH drawn AS (INSERT INTO removed_lineage (id, source_id, target_id, edge)
			SELECT e.id, s.id, t.id, to_jsonb(e) FROM lineage_edges e JOIN assets s ON s.mrn = e.source_mrn JOIN assets t ON t.mrn = e.target_mrn
			WHERE $1 IN (s.id, t.id) AND `+drawnByPeople+` ON CONFLICT DO NOTHING)
		INSERT INTO removed_assets AS r (asset_id, mrn, old_mrns, writer, created_at, kept)
		SELECT a.id, a.mrn, ARRAY(SELECT alias FROM mrn_aliases WHERE kind = 'asset' AND entity_id = a.id), $2, a.created_at, jsonb_strip_nulls(jsonb_build_object(
			'followers', (SELECT jsonb_agg(jsonb_build_object('user_id', user_id, 'notification_types', notification_types, 'created_at', created_at)) FROM asset_subscriptions WHERE asset_id = a.id),
			'products', (SELECT jsonb_agg(data_product_id) FROM data_product_memberships WHERE asset_id = a.id AND source = 'manual'),
			'tasks', (SELECT jsonb_agg(id) FROM tasks WHERE asset_id = a.id),
			'off', NULLIF($3::jsonb, '{}')))
		FROM assets a WHERE a.id = $1
		ON CONFLICT (asset_id) DO UPDATE SET mrn = EXCLUDED.mrn, old_mrns = EXCLUDED.old_mrns, writer = EXCLUDED.writer, removed_at = NOW(), kept = r.kept || EXCLUDED.kept || jsonb_strip_nulls(jsonb_build_object(
			'followers', NULLIF(COALESCE(EXCLUDED.kept->'followers', '[]') || COALESCE(r.kept->'followers', '[]'), '[]'),
			'products', NULLIF(COALESCE(EXCLUDED.kept->'products', '[]') || COALESCE(r.kept->'products', '[]'), '[]'),
			'tasks', NULLIF(COALESCE(EXCLUDED.kept->'tasks', '[]') || COALESCE(r.kept->'tasks', '[]'), '[]')))
		RETURNING r.mrn`, id, writer, off).Scan(&mrn)
	return mrn, err
}

// ListRemoved lists the assets runs removed lately that had one of the MRNs, now or before, and of several that had the same one last the latest, but for those with words, which PutAway lists. One whose MRN another asset has now is left out, so nothing of it ends up on an asset that isn't it.
func (r *PostgresRepository) ListRemoved(ctx context.Context, mrns []string) ([]Removed, error) {
	if len(mrns) == 0 {
		return nil, nil
	}
	rows, err := r.db.Query(ctx, `
		WITH asked AS (SELECT DISTINCT m FROM unnest($1::text[]) m),
		found AS (SELECT asset_id FROM removed_assets JOIN asked ON mrn = m
			UNION SELECT asset_id FROM (SELECT asset_id, unnest(old_mrns) AS old FROM removed_assets WHERE old_mrns <> '{}') o JOIN asked ON old = m)
		SELECT DISTINCT ON (r.mrn) r.asset_id, r.mrn, r.old_mrns, r.writer, r.created_at, COALESCE(r.kept->>'off', '{}'), false, false FROM removed_assets r JOIN found USING (asset_id)
		WHERE NOT `+hasRecord("r.asset_id")+` AND r.removed_at > NOW() - `+KeptAfterRemoval+` AND NOT EXISTS (SELECT 1 FROM assets a WHERE a.mrn = r.mrn) AND NOT EXISTS (SELECT 1 FROM assets a WHERE a.id = r.asset_id)
		ORDER BY r.mrn, r.removed_at DESC`, mrns)
	if err != nil {
		return nil, fmt.Errorf("listing removed assets: %w", err)
	}
	removed, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Removed])
	if err != nil {
		return nil, fmt.Errorf("reading removed assets: %w", err)
	}
	return removed, nil
}

// CreateAgain creates an asset a run removed under the id it had, with the note of what people took off it, so that the writer's own words, which are written next, leave that off. What people had written on it is there in the same step, and then what then does.
func (r *PostgresRepository) CreateAgain(ctx context.Context, a *Asset, was Removed, writer, role string, then func(Repository) error) error {
	return pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
		again := r.within(tx)
		if err := again.insert(ctx, a); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `INSERT INTO asset_contributions (asset_id, writer, role, fields) SELECT $1, $2, $3, $4::jsonb WHERE $4::jsonb <> '{}'`, a.ID, writer, role, was.Off); err != nil {
			return fmt.Errorf("noting what people took off: %w", err)
		}
		var marked []string
		switch {
		case was.Words:
			// Another source may have had it since, and people marked it then.
			since, err := again.strings(ctx, `SELECT o.asset_id FROM removed_rows r JOIN removed_rows o ON o.kept->>'mrn' = r.kept->>'mrn' AND o.id > r.id
				WHERE r.asset_id = $1 AND r.table_name = '`+recordRow+`' AND o.table_name = '`+recordRow+`' AND o.asset_id <> $1 ORDER BY o.id DESC LIMIT 1`, a.ID)
			if err != nil {
				return fmt.Errorf("looking for marks: %w", err)
			}
			if err := giveWords(ctx, tx, []string{a.ID}); err != nil {
				return err
			}
			marked = since
		case was.Marks:
			marked = []string{was.ID}
		}
		for _, from := range marked {
			if err := giveMarks(ctx, tx, from, a.ID); err != nil {
				return err
			}
		}
		if err := again.protect(ctx, a, marked...); err != nil {
			return err
		}
		if !was.Words && !was.Marks {
			return nil
		}
		return then(again)
	})
}

// back gives the assets $1 what is kept of them, as far as that still exists.
var back = []struct{ what, query string }{
	{"followers", `INSERT INTO asset_subscriptions (asset_id, user_id, notification_types, created_at)
		SELECT DISTINCT ON (r.asset_id, u.id) r.asset_id, u.id, f.notification_types, f.created_at FROM removed_assets r, jsonb_to_recordset(r.kept->'followers') f(user_id uuid, notification_types jsonb, created_at timestamptz) JOIN users u ON u.id = f.user_id
		WHERE r.asset_id = ANY($1) ON CONFLICT DO NOTHING`},
	{"data products", `INSERT INTO data_product_memberships (data_product_id, asset_id, source)
		SELECT DISTINCT p.id, r.asset_id, 'manual' FROM removed_assets r, jsonb_array_elements_text(r.kept->'products') k JOIN data_products p ON p.id = k::uuid
		WHERE r.asset_id = ANY($1) ON CONFLICT (data_product_id, asset_id) DO UPDATE SET source = 'manual', rule_id = NULL`},
	{"tasks", `UPDATE tasks t SET asset_id = r.asset_id FROM removed_assets r, jsonb_array_elements_text(r.kept->'tasks') k WHERE r.asset_id = ANY($1) AND t.id = k::uuid AND t.asset_id IS NULL`},
	{"old MRNs", `INSERT INTO mrn_aliases (alias, kind, entity_id)
		SELECT m, 'asset', r.asset_id FROM removed_assets r, unnest(r.old_mrns || r.mrn) m WHERE r.asset_id = ANY($1) AND NOT EXISTS (SELECT 1 FROM assets WHERE mrn = m) ON CONFLICT DO NOTHING`},
	{"the rest", `DELETE FROM removed_assets WHERE asset_id = ANY($1)`},
}

// endsNow is the lineage in $1 with the MRNs its ends have by now. An end that was merged into another asset meanwhile is that one, and one that got another MRN goes by its own. One that isn't there has none.
const endsNow = `
	WITH edges AS (SELECT l.id, e.event_id, e.job_mrn, e.created_at, e.type, e.origin, e.declared_by, e.column_lineage, e.sent_by,
			COALESCE((SELECT mrn FROM assets WHERE id = l.source_id), (SELECT a.mrn FROM mrn_aliases m JOIN assets a ON a.id = m.entity_id WHERE m.kind = 'asset' AND m.alias = e.source_mrn)) AS source,
			COALESCE((SELECT mrn FROM assets WHERE id = l.target_id), (SELECT a.mrn FROM mrn_aliases m JOIN assets a ON a.id = m.entity_id WHERE m.kind = 'asset' AND m.alias = e.target_mrn)) AS target
		FROM removed_lineage l, jsonb_populate_record(NULL::lineage_edges, l.edge) e WHERE l.id = ANY($1::uuid[])),
	whole AS (SELECT * FROM edges WHERE source IS NOT NULL AND target IS NOT NULL)`

// holdPairs makes others who declare the same lineage wait, with the locks lineage.CreateDeclaredLineage takes and in the order everybody who takes several does.
const holdPairs = endsNow + ` SELECT pg_advisory_xact_lock(k) FROM (SELECT DISTINCT hashtextextended(source || chr(10) || target, 0) AS k FROM whole ORDER BY k) keys`

// lineageBack draws the lineage in $1 again, except where somebody has declared the same meanwhile. That a pipeline of Marmot's read it too is for its next run to say again.
const lineageBack = endsNow + `,
	drawn AS (INSERT INTO lineage_edges (id, source_mrn, target_mrn, event_id, job_mrn, created_at, type, origin, declared_by, column_lineage, sent_by)
		SELECT DISTINCT ON (source, target, UPPER(type)) id, source, target, event_id, job_mrn, created_at, type, origin, declared_by, column_lineage, CASE WHEN NOT starts_with(sent_by, 'schedule:') THEN sent_by END FROM whole w JOIN lineage_events USING (event_id)
		WHERE source <> target AND NOT EXISTS (SELECT 1 FROM lineage_edges e WHERE e.source_mrn = w.source AND e.target_mrn = w.target AND UPPER(e.type) IS NOT DISTINCT FROM UPPER(w.type)) ORDER BY source, target, UPPER(type), created_at DESC ON CONFLICT DO NOTHING)
	DELETE FROM removed_lineage l USING whole WHERE l.id = whole.id`

// atOnce is how many assets are given back what is kept of them in one transaction.
const atOnce = 500

// GiveBack gives those of the assets a run removed before what is kept of them: first all assets by id, then the lineage between them. Both hold the assets first and what is kept next, as a removal does, so nobody waits in a circle. What cannot be given back stays kept for the next time. Of one that people had written on nothing is given unless one of the writers had sent it. It returns the assets that got such words back only now.
func (r *PostgresRepository) GiveBack(ctx context.Context, ids []string, writers ...string) ([]string, error) {
	given, late := r.giveBackWords(ctx, ids, writers)
	kept, err := r.strings(ctx, `SELECT r.asset_id FROM removed_assets r WHERE r.asset_id = ANY($1) AND NOT `+hasRecord("r.asset_id")+` AND EXISTS (SELECT 1 FROM assets a WHERE a.id = r.asset_id) ORDER BY r.asset_id`, ids)
	if err != nil {
		return given, errors.Join(late, fmt.Errorf("looking for what is kept: %w", err))
	}
	failed := inParts(kept, func(part []string) error {
		return pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
			// Gone again meanwhile, so what is kept of it is for the next time.
			held, err := (&PostgresRepository{db: tx}).strings(ctx, `SELECT id FROM assets WHERE id = ANY($1) ORDER BY id FOR NO KEY UPDATE`, part)
			if err != nil {
				return fmt.Errorf("holding the assets: %w", err)
			}
			if _, err := tx.Exec(ctx, `SELECT 1 FROM removed_assets WHERE asset_id = ANY($1) ORDER BY asset_id FOR UPDATE`, held); err != nil {
				return fmt.Errorf("holding what is kept: %w", err)
			}
			for _, b := range back {
				if _, err := tx.Exec(ctx, b.query, held); err != nil {
					return fmt.Errorf("giving back %s: %w", b.what, err)
				}
			}
			return nil
		})
	})
	return given, errors.Join(late, failed, r.giveLineage(ctx, ids))
}

// giveLineage draws again the lineage that is kept to or from the assets, but for that of one whose words are still away.
func (r *PostgresRepository) giveLineage(ctx context.Context, ids []string) error {
	lines, err := r.strings(ctx, `SELECT l.id::text FROM removed_lineage l WHERE (l.source_id = ANY($1) OR l.target_id = ANY($1)) AND NOT `+hasRecord("l.source_id")+` AND NOT `+hasRecord("l.target_id")+` ORDER BY l.id`, ids)
	if err != nil {
		return fmt.Errorf("looking for lineage that is kept: %w", err)
	}
	return inParts(lines, func(part []string) error {
		return pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
			for _, q := range []string{
				holdPairs,
				`SELECT 1 FROM assets WHERE id IN (SELECT unnest(ARRAY[source_id, target_id]) FROM removed_lineage WHERE id = ANY($1::uuid[])) ORDER BY id FOR NO KEY UPDATE`,
				`SELECT 1 FROM removed_lineage WHERE id = ANY($1::uuid[]) ORDER BY id FOR UPDATE`,
				lineageBack,
			} {
				if _, err := tx.Exec(ctx, q, part); err != nil {
					return fmt.Errorf("giving back lineage: %w", err)
				}
			}
			return nil
		})
	})
}

func (r *PostgresRepository) strings(ctx context.Context, query string, args ...any) ([]string, error) {
	rows, err := r.db.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// inParts does something for so many at once, and for each alone where that fails, so that one that can't be done holds up no other. It returns the last error.
func inParts(all []string, do func(part []string) error) error {
	var failed error
	for part := range slices.Chunk(all, atOnce) {
		if err := do(part); err == nil {
			continue
		}
		for i := range part {
			if err := do(part[i : i+1]); err != nil {
				failed = err
			}
		}
	}
	return failed
}

// Removed lists the assets runs removed lately that had one of the MRNs, now or before.
func (s *service) Removed(ctx context.Context, mrns []string) ([]Removed, error) {
	return s.repo.ListRemoved(ctx, mrns)
}

// GiveBack gives those of the assets that a run removed before, and that are there again, what people had added to them, and what they had written on them when one of the writers had sent it. What fails is logged and tried again the next time.
func (s *service) GiveBack(ctx context.Context, ids []string, writers ...string) {
	if len(ids) == 0 {
		return
	}
	given, err := s.repo.GiveBack(ctx, ids, writers...)
	s.wordsCameBack(ctx, given)
	if err != nil {
		log.Warn().Err(err).Msg("Could not give an asset back everything people had added to it, so the next run tries again")
	}
}

var errWordsStayAway = errors.New("what people had written on it could not be given back, so the next run tries again")

// createAgain creates an asset a run removed as the one it was. Only when its id is another asset's by now does it get a new one, and then what is kept stays unused. One that people had written on is created with their words, or for another source with their marks, or not at all, as the marks may be what keeps it from a model.
func (s *service) createAgain(ctx context.Context, a *Asset, was Removed, writer, role string, fields ContributionFields) (*Asset, error) {
	again := *a
	if !was.Marks {
		again.ID, again.CreatedAt = was.ID, was.CreatedAt
	}
	err := was.leaveOff(&again)
	if err == nil {
		err = s.repo.CreateAgain(ctx, &again, was, writer, role, func(repo Repository) error {
			if err := repo.UpsertContribution(ctx, Contribution{AssetID: again.ID, Writer: writer, Role: role, Fields: fields}); err != nil {
				return err
			}
			// Nobody hears of it yet, as it isn't there until all of this is stored.
			whole, err := (&service{repo: repo, validator: s.validator}).recompute(ctx, again.ID, true)
			if err == nil {
				again = *whole
			}
			return err
		})
		if err == nil {
			return &again, nil
		}
	}
	if was.Words || was.Marks {
		if !errors.Is(err, ErrConflict) {
			log.Error().Err(err).Str("asset_id", was.ID).Msg("Could not give an asset back what people had written on it, so it is not created")
			err = errWordsStayAway
		}
		return nil, err
	}
	if !errors.Is(err, ErrConflict) {
		log.Warn().Err(err).Str("asset_mrn", *a.MRN).Msg("Could not keep off an asset what people had taken off it")
		again.Tags, again.ExternalLinks = a.Tags, a.ExternalLinks
		if err = s.repo.Create(ctx, &again); err == nil {
			return &again, nil
		}
	}
	if !errors.Is(err, ErrConflict) {
		return nil, err
	}
	if existing, getErr := s.repo.GetByMRNs(ctx, []string{*a.MRN}); getErr != nil || len(existing) > 0 {
		return nil, err
	}
	return a, s.repo.Create(ctx, a)
}
