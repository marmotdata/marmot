// Package assetlinks links assets of different sources by what they say of themselves: one is reached or named by an exact identifier, another points at it, and where exactly one answers there is a link. Links are kept apart from lineage, which also decides how changes are approved and what agents hear of.
package assetlinks

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// Standing ranks who says what an asset answers to. Only the best there is counts, so nobody of a lower standing can put a link in doubt.
type Standing int

const (
	// RanHere is a run this server executed with a core plugin.
	RanHere Standing = 1
	// Pushed is a run whose results were sent to this server, such as by the command line.
	Pushed Standing = 2
	// Community is a run of a community plugin, wherever it ran.
	Community Standing = 3
)

const (
	// MaxPerAsset is how many identifiers a run may give an asset to answer to, and how many to point at.
	MaxPerAsset = 200
	// MaxPipelines is how many pipelines of one account may say what an asset answers to and points at. Each is compared with all others, so that very many of them would hold up the links of everybody else.
	MaxPipelines = 20
	// maxReached is how many addresses of its source a run may name.
	maxReached = 20
	// assetsAtOnce is how many assets are written in one transaction.
	assetsAtOnce = 500
	// storeTries is how often one transaction is tried that waited for another which waited for it, where Postgres ends one of the two.
	storeTries = 5
	// pluginScope begins the scope of the objects a community plugin names, which nobody else may answer in.
	pluginScope = "plugin:"
	// besideScope begins the scope of a pointer that means the place where an address is answered, such as host:prometheus.monitoring.svc/9090. The source of a query knows which server it asks, and not which cluster that is.
	besideScope = "host:"
)

// Said is what a run says of one asset.
type Said struct {
	AssetID   string
	AnswersTo []pluginsdk.Identifier
	PointsAt  []pluginsdk.Pointer
	// Shared is set when the run found two things under the MRN of the asset. What they say is kept but links nothing.
	Shared bool
}

// Run is what one run says of the assets it found, all of which its writer contributes to.
type Run struct {
	Writer   string
	Standing Standing
	// Here is set when this server executed the run, so that what its host checked holds.
	Here bool
	// Plugin is the ID of a community plugin.
	Plugin string
	// ReachedAt are the addresses the run reached its source at.
	ReachedAt []pluginsdk.Identifier
	Assets    []Said
}

type row struct {
	asset, relation, evidence, kind, value, scope string
	unplaced, shared                              bool
	standing                                      int
}

// key is what makes a row another one.
func (r row) key() row {
	r.evidence, r.unplaced, r.shared, r.standing = "", false, false, 0
	return r
}

// answers returns the identifiers an asset of this run may answer to.
func (r Run) answers(sent []pluginsdk.Identifier) []pluginsdk.Identifier {
	clean := pluginsdk.CleanIdentifiers(sent)
	if r.Standing == Community {
		for n, i := range clean {
			if i.Kind == pluginsdk.IdentifierObject {
				clean[n].Scope = pluginScope + r.Plugin
			}
		}
	}
	return slices.DeleteFunc(clean, func(i pluginsdk.Identifier) bool {
		if i.NeedsScope() && i.Scope == "" || strings.HasPrefix(i.Scope, besideScope) {
			return true
		}
		if r.Standing != Community {
			return strings.HasPrefix(i.Scope, pluginScope)
		}
		switch i.Kind {
		case pluginsdk.IdentifierObject:
			return false
		case pluginsdk.IdentifierHost:
			// Its host has kept only those it reached, which nobody can tell of a run that happened elsewhere.
			return !r.Here || i.Scope != ""
		}
		return true
	})
}

// rows are what is stored of an asset, and how many identifiers were too many.
func (r Run) rows(said Said) (rows []row, dropped int) {
	answers, pointers := r.answers(said.AnswersTo), pluginsdk.CleanPointers(said.PointsAt)
	dropped = max(0, len(answers)-MaxPerAsset) + max(0, len(pointers)-MaxPerAsset)
	seen := map[row]bool{}
	add := func(n row) {
		n.asset, n.standing, n.shared = said.AssetID, int(r.Standing), said.Shared
		if !seen[n.key()] {
			seen[n.key()] = true
			rows = append(rows, n)
		}
	}
	for _, i := range answers[:min(len(answers), MaxPerAsset)] {
		add(row{kind: string(i.Kind), value: i.Value, scope: i.Scope})
	}
	for _, p := range pointers[:min(len(pointers), MaxPerAsset)] {
		add(row{relation: string(p.Relation), evidence: string(p.Evidence), kind: string(p.Kind), value: p.Value, scope: p.Scope, unplaced: p.NeedsScope() && p.Scope == "" || strings.HasPrefix(p.Scope, besideScope)})
	}
	return rows, dropped
}

// Record keeps what a run says of its assets in place of what the same writer said before, and returns how many identifiers were left out because an asset had too many or was sent by too many pipelines. It says nothing of links, which would tell whoever sends a run what others' assets answer to.
func (s *Service) Record(ctx context.Context, run Run) (int, error) {
	dropped, wanted := 0, map[string][]row{}
	ids := make([]string, 0, len(run.Assets))
	some := false
	for _, said := range run.Assets {
		if _, twice := wanted[said.AssetID]; twice || said.AssetID == "" {
			continue
		}
		rows, over := run.rows(said)
		dropped += over
		some = some || len(rows) > 0
		wanted[said.AssetID] = rows
		ids = append(ids, said.AssetID)
	}
	if err := s.recordPlace(ctx, run); err != nil {
		return dropped, err
	}
	defer s.Wake()
	if !some {
		// Most sources name nothing, and then there is rarely anything to take away.
		var had bool
		if err := s.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM asset_identifiers WHERE writer = $1)`, run.Writer).Scan(&had); err != nil {
			return dropped, fmt.Errorf("looking for identifiers: %w", err)
		}
		if !had {
			return dropped, nil
		}
	}
	slices.Sort(ids)
	for chunk := range slices.Chunk(ids, assetsAtOnce) {
		var over int
		var err error
		for range storeTries {
			err = pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) (err error) {
				over, err = replace(ctx, tx, run.Writer, chunk, wanted)
				return err
			})
			var ended *pgconn.PgError
			if !errors.As(err, &ended) || ended.Code != deadlock {
				break
			}
		}
		if err != nil {
			return dropped, fmt.Errorf("storing identifiers: %w", err)
		}
		dropped += over
	}
	return dropped, nil
}

// replace changes only the rows that differ, so that a link whose ends stay the same keeps its day. It returns how many it left out, as an asset is sent by too many pipelines of the same account.
func replace(ctx context.Context, tx pgx.Tx, writer string, assets []string, wanted map[string][]row) (dropped int, err error) {
	rows, err := tx.Query(ctx, `SELECT id, asset_id, relation, evidence, kind, value, scope, unplaced, standing, shared FROM asset_identifiers WHERE writer = $1 AND asset_id = ANY($2)`, writer, assets)
	if err != nil {
		return 0, err
	}
	type stored struct {
		id int64
		row
	}
	was, known := map[row]stored{}, map[string]bool{}
	var n stored
	if _, err := pgx.ForEachRow(rows, []any{&n.id, &n.asset, &n.relation, &n.evidence, &n.kind, &n.value, &n.scope, &n.unplaced, &n.standing, &n.shared}, func() error {
		was[n.key()], known[n.asset] = n, true
		return nil
	}); err != nil {
		return 0, err
	}
	fresh := slices.DeleteFunc(slices.Clone(assets), func(id string) bool { return known[id] || len(wanted[id]) == 0 })
	crowded, err := crowdedOf(ctx, tx, writer, fresh)
	if err != nil {
		return 0, err
	}
	var add [][]any
	// other says something else under the same key
	var gone, other []int64
	for _, id := range assets {
		if crowded[id] {
			dropped += len(wanted[id])
			continue
		}
		for _, r := range wanted[id] {
			old, there := was[r.key()]
			delete(was, r.key())
			if there && old.row == r {
				continue
			}
			if there {
				other = append(other, old.id)
			}
			add = append(add, []any{r.asset, r.relation, r.evidence, r.kind, r.value, r.scope, r.unplaced, r.standing, r.shared})
		}
	}
	for _, old := range was {
		gone = append(gone, old.id)
	}
	if len(add)+len(gone) == 0 {
		return dropped, nil
	}
	// Pipelines that read one source and share an asset take turns at it, since each has to see what the other says to know whether the two still mean one thing. A chunk holds few locks, as Postgres has room for some thousands.
	if _, err := tx.Exec(ctx, `
		SELECT pg_advisory_xact_lock(turn) FROM (
			SELECT DISTINCT hashtextextended('links ' || marmot_writer_source($1) || ' ' || (hashtext(o.asset_id) & 63), 0) AS turn
			FROM (SELECT DISTINCT asset_id, writer FROM asset_identifiers WHERE asset_id = ANY($2) AND writer <> $1) o
			WHERE marmot_writer_source(o.writer) = marmot_writer_source($1) ORDER BY turn) t`, writer, assets); err != nil {
		return 0, err
	}
	if err := forget(ctx, tx, other); err != nil {
		return 0, err
	}
	if err := store(ctx, tx, writer, add); err != nil {
		return 0, err
	}
	// Last, so that the asset is never without what this pipeline says of it, which would have what others say looked at again.
	return dropped, forget(ctx, tx, gone)
}

// crowdedOf returns those of the assets of which as many other pipelines of whoever sends as writer say something as may.
func crowdedOf(ctx context.Context, tx pgx.Tx, writer string, assets []string) (map[string]bool, error) {
	if len(assets) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `
		SELECT asset_id FROM (SELECT DISTINCT asset_id, writer FROM asset_identifiers WHERE asset_id = ANY($2) AND writer <> $1) i
		WHERE `+sentBy+` = (SELECT `+sentBy+` FROM (SELECT $1::text AS writer) i) GROUP BY asset_id HAVING count(*) >= $3`, writer, assets, MaxPipelines)
	if err != nil {
		return nil, fmt.Errorf("counting pipelines: %w", err)
	}
	ids, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("counting pipelines: %w", err)
	}
	crowded := make(map[string]bool, len(ids))
	for _, id := range ids {
		crowded[id] = true
	}
	return crowded, nil
}

func forget(ctx context.Context, tx pgx.Tx, ids []int64) error {
	if len(ids) == 0 {
		return nil
	}
	slices.Sort(ids)
	_, err := tx.Exec(ctx, `DELETE FROM asset_identifiers WHERE id = ANY($1)`, ids)
	return err
}

func store(ctx context.Context, tx pgx.Tx, writer string, add [][]any) error {
	if len(add) == 0 {
		return nil
	}
	columns := make([][]any, len(add[0]))
	for _, values := range add {
		for i, v := range values {
			columns[i] = append(columns[i], v)
		}
	}
	args := []any{writer}
	for _, c := range columns {
		args = append(args, c)
	}
	// An asset may have gone, or been merged into another, since the run wrote it.
	_, err := tx.Exec(ctx, `
		INSERT INTO asset_identifiers (asset_id, writer, relation, evidence, kind, value, scope, unplaced, standing, shared)
		SELECT c.asset_id, c.writer, n.relation, n.evidence, n.kind, n.value, n.scope, n.unplaced, n.standing, n.shared
		FROM unnest($2::text[], $3::text[], $4::text[], $5::text[], $6::text[], $7::text[], $8::boolean[], $9::int[], $10::boolean[]) n(asset_id, relation, evidence, kind, value, scope, unplaced, standing, shared)
		JOIN (SELECT asset_id, writer FROM asset_contributions WHERE writer = $1 AND asset_id = ANY($2) FOR KEY SHARE) c ON c.asset_id = n.asset_id
		ON CONFLICT ON CONSTRAINT asset_identifiers_once DO NOTHING`, args...)
	return err
}

// recordPlace keeps the addresses a run reached its source at. What a community plugin says of itself doesn't place it, and a source that takes on another pipeline name keeps what somebody said of it.
func (s *Service) recordPlace(ctx context.Context, run Run) error {
	reached := []string{}
	if run.Standing != Community {
		for _, i := range pluginsdk.CleanIdentifiers(run.ReachedAt) {
			if i.Kind == pluginsdk.IdentifierHost && len(reached) < maxReached {
				reached = append(reached, i.Value)
			}
		}
	}
	slices.Sort(reached)
	err := pgx.BeginFunc(ctx, s.db, func(tx pgx.Tx) error {
		// Whoever sends a run chooses its zone, which ends its writer, so only a run of this server is known by its schedule.
		if at := strings.LastIndex(run.Writer, "#schedule:"); at >= 0 && run.Here {
			if _, err := tx.Exec(ctx, `UPDATE source_places p SET writer = $1 WHERE p.writer <> $1 AND right(p.writer, length($2)) = $2 AND NOT EXISTS (SELECT 1 FROM source_places WHERE writer = $1)`, run.Writer, run.Writer[at:]); err != nil {
				return err
			}
		}
		// Whoever is named by one of these addresses decides where the source runs, so a change of them is a change like any other.
		_, err := tx.Exec(ctx, `
			WITH was AS (SELECT reached_at FROM source_places WHERE writer = $1),
			kept AS (
				INSERT INTO source_places AS p (writer, reached_at) SELECT $1, $2::text[] WHERE cardinality($2::text[]) > 0 OR EXISTS (SELECT 1 FROM was)
				ON CONFLICT (writer) DO UPDATE SET reached_at = EXCLUDED.reached_at WHERE p.reached_at <> EXCLUDED.reached_at
				RETURNING reached_at)
			SELECT marmot_look_again(array_agg('host'::text), array_agg(v)) FROM (SELECT unnest(reached_at) v FROM kept UNION ALL SELECT unnest(reached_at) FROM was WHERE EXISTS (SELECT 1 FROM kept)) u`, run.Writer, reached)
		return err
	})
	if err != nil {
		return fmt.Errorf("storing where a source was reached: %w", err)
	}
	return nil
}
