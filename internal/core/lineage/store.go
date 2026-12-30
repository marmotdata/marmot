package lineage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/marmotdata/marmot/internal/core/asset"
)

type Repository interface {
	GetAssetLineage(ctx context.Context, assetID string, limit int, direction string) (*LineageResponse, error)
	CreateDirectLineage(ctx context.Context, sourceMRN string, targetMRN string, lineageType string, jobMRN string) (string, error)
	CreateDeclaredLineage(ctx context.Context, sourceMRN string, targetMRN string, lineageType string, jobMRN string, declaredBy string, columnLineage []ColumnEdge) (DeclareOutcome, error)
	DeclareLineages(ctx context.Context, edges []Declared, declaredBy string, alongside func(*pgx.Batch, []Declaration)) ([]Declaration, error)
	// BatchObservedLineage returns the edges that were not there before.
	BatchObservedLineage(ctx context.Context, edges []ObservedEdge) ([]ObservedEdge, error)
	EdgeExists(ctx context.Context, source, target string) (bool, error)
	FindEdge(ctx context.Context, source, target, edgeType string) (*LineageEdge, error)
	DeleteDirectLineage(ctx context.Context, edgeID string) error
	GetDirectLineage(ctx context.Context, edgeID string) (*LineageEdge, error)
	GetImmediateNeighbors(ctx context.Context, assetMRN string, direction string) ([]string, error)
	StoreRunHistory(ctx context.Context, entry *RunHistoryEntry) error
	// RunInputs lists the input datasets earlier events of a run named, newest first.
	RunInputs(ctx context.Context, runID string) ([]Dataset, error)
	// RunJob returns the MRN of the job asset that recorded a run, or an empty string when no event of that run has arrived.
	RunJob(ctx context.Context, runID string) (string, error)
	// ChildJobs lists the MRNs of the job assets whose runs name runID as their parent run.
	ChildJobs(ctx context.Context, runID string) ([]string, error)
}

// ObservedEdge represents a runtime-observed lineage edge — typically emitted by
// agent runs when the agent's tool calls touch a catalogued asset. Repeated
// observations of the same (source, target, type) increment observation_count
// and refresh last_seen_at instead of inserting duplicate rows.
type ObservedEdge struct {
	Source string
	Target string
	Type   string
}

type LineageResponse struct {
	Nodes []LineageNode `json:"nodes"`
	Edges []LineageEdge `json:"edges"`
} // @name LineageResponse

type LineageNode struct {
	ID    string       `json:"id"`
	Type  string       `json:"type"`
	Asset *asset.Asset `json:"asset"`
	Depth int          `json:"depth"`
	// LastRunStatus is the outcome of the latest run recorded against the asset: succeeded, failed or running. Empty when it has no runs.
	LastRunStatus string `json:"last_run_status,omitempty"`
	// Partitions is how many partitions a partitioned table has. Their links are shown as the table's, and they are nodes of their own only in the lineage of that table.
	Partitions int `json:"partitions,omitempty"`
	// LowestPartitions is how many partitions hold its rows, given when some of its partitions are partitioned again.
	LowestPartitions int `json:"lowest_partitions,omitempty"`
} // @name LineageNode

type LineageEdge struct {
	ID               string       `json:"id"`
	Source           string       `json:"source"`
	Target           string       `json:"target"`
	Type             string       `json:"type"`
	Origin           string       `json:"origin,omitempty"`
	ObservationCount int          `json:"observation_count,omitempty"`
	LastSeenAt       *time.Time   `json:"last_seen_at,omitempty"`
	JobMRN           string       `json:"job_mrn,omitempty"`
	ColumnLineage    []ColumnEdge `json:"column_lineage,omitempty"`
	// DeclaredBy names who declared the edge: the pipeline whose run wrote it, or the person or service account that added it.
	DeclaredBy string `json:"declared_by,omitempty"`
	// PartitionLinks is how many links of partitions the edge stands for, where it is given for their table.
	PartitionLinks int `json:"partition_links,omitempty"`
	// LinkedPartitions is how many partitions that hold rows are linked, by any job, where the table itself is not: a partition that is partitioned again counts as those in it.
	LinkedPartitions int `json:"linked_partitions,omitempty"`
	// LinkedPartitionMRNs names the partitions linked, where they are up to six and not the whole table.
	LinkedPartitionMRNs []string `json:"linked_partition_mrns,omitempty"`
	// Partition is the MRN of the partition whose link it is, when it stands for one partition's and the table has none of its own.
	Partition string `json:"partition,omitempty"`
} // @name LineageEdge

// ColumnEdge maps one or more source columns to a target column on a LineageEdge; Transform is a free-form string like "SUM(x)" for display only and Confidence is 0..1 with zero treated as 1.0 by the UI.
type ColumnEdge struct {
	FromColumns []string `json:"from_columns"`
	ToColumn    string   `json:"to_column"`
	Transform   string   `json:"transform,omitempty"`
	Confidence  float32  `json:"confidence,omitempty"`
} // @name ColumnEdge

// MissingAssetsError is an edge refused because the catalog does not hold one or both of its ends, which is normal for a link to an asset another source has not brought in yet.
type MissingAssetsError struct {
	MRNs []string
}

func (e *MissingAssetsError) Error() string {
	return "assets not in the catalog: " + strings.Join(e.MRNs, ", ")
}

func (e *MissingAssetsError) Unwrap() error { return asset.ErrAssetNotFound }

type PostgresRepository struct {
	db *pgxpool.Pool
}

func NewPostgresRepository(db *pgxpool.Pool) Repository {
	return &PostgresRepository{db: db}
}

func (r *PostgresRepository) GetDirectLineage(ctx context.Context, edgeID string) (*LineageEdge, error) {
	query := `
        SELECT e.id, e.source_mrn, e.target_mrn, e.job_mrn,
            COALESCE(e.type,
                CASE
                    WHEN e.job_mrn IS NOT NULL THEN 'JOB'
                    WHEN a1.type = 'Service' OR a2.type = 'Service' THEN 'SERVICE'
                    ELSE 'DEFAULT'
                END
            ) as type,
            e.origin, e.observation_count, e.last_seen_at, e.column_lineage, COALESCE(e.declared_by, '')
        FROM lineage_edges e
        JOIN assets a1 ON e.source_mrn = a1.mrn
        JOIN assets a2 ON e.target_mrn = a2.mrn
        WHERE e.id = $1`

	var edge LineageEdge
	var jobMRN *string
	var columnLineageJSON []byte

	err := r.db.QueryRow(ctx, query, edgeID).Scan(
		&edge.ID,
		&edge.Source,
		&edge.Target,
		&jobMRN,
		&edge.Type,
		&edge.Origin,
		&edge.ObservationCount,
		&edge.LastSeenAt,
		&columnLineageJSON,
		&edge.DeclaredBy,
	)
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, nil
		}
		return nil, fmt.Errorf("querying edge: %w", err)
	}

	if jobMRN != nil {
		edge.JobMRN = *jobMRN
	}
	if len(columnLineageJSON) > 0 {
		if err := json.Unmarshal(columnLineageJSON, &edge.ColumnLineage); err != nil {
			return nil, fmt.Errorf("unmarshaling column lineage: %w", err)
		}
	}

	return &edge, nil
}

func (r *PostgresRepository) EdgeExists(ctx context.Context, source, target string) (bool, error) {
	var exists bool
	err := r.db.QueryRow(ctx,
		"SELECT EXISTS(SELECT 1 FROM lineage_edges WHERE source_mrn = $1 AND target_mrn = $2)",
		source, target,
	).Scan(&exists)
	if err != nil {
		return false, fmt.Errorf("checking lineage edge existence: %w", err)
	}
	return exists, nil
}

func (r *PostgresRepository) FindEdge(ctx context.Context, source, target, edgeType string) (*LineageEdge, error) {
	var id string
	err := r.db.QueryRow(ctx,
		"SELECT id FROM lineage_edges WHERE source_mrn = $1 AND target_mrn = $2 AND UPPER(type) = UPPER($3) ORDER BY origin = 'declared' DESC, id LIMIT 1",
		source, target, edgeType,
	).Scan(&id)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("finding lineage edge: %w", err)
	}
	return r.GetDirectLineage(ctx, id)
}

func (r *PostgresRepository) DeleteDirectLineage(ctx context.Context, edgeID string) error {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("starting transaction: %w", err)
	}
	defer tx.Rollback(ctx)

	var eventID string
	err = tx.QueryRow(ctx, `
        SELECT event_id 
        FROM lineage_edges 
        WHERE id = $1`,
		edgeID,
	).Scan(&eventID)
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil
		}
		return fmt.Errorf("getting event ID: %w", err)
	}

	_, err = tx.Exec(ctx, `
        DELETE FROM lineage_edges 
        WHERE id = $1`,
		edgeID,
	)
	if err != nil {
		return fmt.Errorf("deleting edge: %w", err)
	}

	_, err = tx.Exec(ctx, `
        DELETE FROM lineage_events
        WHERE event_id = $1`,
		eventID,
	)
	if err != nil {
		return fmt.Errorf("deleting event: %w", err)
	}

	return tx.Commit(ctx)
}

func (r *PostgresRepository) CreateDirectLineage(ctx context.Context, sourceMRN string, targetMRN string, lineageType string, jobMRN string) (string, error) {
	outcome, err := r.CreateDeclaredLineage(ctx, sourceMRN, targetMRN, lineageType, jobMRN, "", nil)
	return outcome.EdgeID, err
}

// DeclareOutcome says what declaring an edge did: EdgeID is the edge written or found, Existed is whether it was already there and TookOver is whether this declarer replaced another as the one who declared it.
type DeclareOutcome struct {
	EdgeID   string
	Existed  bool
	TookOver bool
}

// CreateDeclaredLineage writes a declared edge, or returns the existing one. declaredBy, when set, records who declared it and takes over an existing edge, so the latest pipeline to write an edge is the one shown. columnLineage, when set, replaces the edge's column mappings, so the newest parse wins.
func (r *PostgresRepository) CreateDeclaredLineage(ctx context.Context, sourceMRN string, targetMRN string, lineageType string, jobMRN string, declaredBy string, columnLineage []ColumnEdge) (DeclareOutcome, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return DeclareOutcome{}, fmt.Errorf("starting transaction: %w", err)
	}
	defer tx.Rollback(ctx)

	// Writers racing to declare the same edge, such as OpenLineage events for one job arriving together, take turns, so the edge is created once.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1 || chr(10) || $2, 0))`, sourceMRN, targetMRN); err != nil {
		return DeclareOutcome{}, fmt.Errorf("locking edge: %w", err)
	}

	var existingID string
	err = tx.QueryRow(ctx,
		"SELECT id FROM lineage_edges WHERE source_mrn = $1 AND target_mrn = $2 LIMIT 1",
		sourceMRN, targetMRN).Scan(&existingID)
	switch {
	case err == nil:
		// Newer column lineage wins over older. Both changes are one, because a second in the same transaction checks the foreign keys again, and so waits for whoever merges an asset at the edge while that one waits for the edge.
		var columns *string
		if len(columnLineage) > 0 {
			raw, err := json.Marshal(columnLineage)
			if err != nil {
				return DeclareOutcome{}, fmt.Errorf("marshaling column lineage: %w", err)
			}
			text := string(raw)
			columns = &text
		}
		outcome := DeclareOutcome{EdgeID: existingID, Existed: true}
		if err := tx.QueryRow(ctx, `
			WITH taken AS (
				SELECT id FROM lineage_edges
				WHERE $4 <> '' AND source_mrn = $1 AND target_mrn = $2 AND origin = 'declared' AND declared_by IS DISTINCT FROM $4
			), changed AS (
				UPDATE lineage_edges e SET
					declared_by = CASE WHEN e.id IN (SELECT id FROM taken) THEN $4 ELSE e.declared_by END,
					column_lineage = CASE WHEN e.id = $3 THEN COALESCE($5::jsonb, e.column_lineage) ELSE e.column_lineage END
				WHERE e.id = ANY(ARRAY(SELECT id FROM taken) || CASE WHEN $5::jsonb IS NULL THEN '{}' ELSE ARRAY[$3::uuid] END)
			)
			SELECT EXISTS (SELECT 1 FROM taken)`,
			sourceMRN, targetMRN, existingID, declaredBy, columns).Scan(&outcome.TookOver); err != nil {
			return DeclareOutcome{}, fmt.Errorf("updating edge: %w", err)
		}
		if err := tx.Commit(ctx); err != nil {
			return DeclareOutcome{}, fmt.Errorf("committing transaction: %w", err)
		}
		return outcome, nil
	case !errors.Is(err, pgx.ErrNoRows):
		return DeclareOutcome{}, fmt.Errorf("checking edge existence: %w", err)
	}

	eventID := uuid.New()
	edgeID := uuid.New()
	now := time.Now()

	// Use the actual lineage type (DEPENDS_ON, CREATES, TRANSFORMS, etc.)
	if lineageType == "" {
		lineageType = "DIRECT"
	}

	eventData := map[string]interface{}{
		"source": sourceMRN,
		"target": targetMRN,
		"type":   lineageType,
	}
	eventDataJSON, err := json.Marshal(eventData)
	if err != nil {
		return DeclareOutcome{}, fmt.Errorf("marshaling event data: %w", err)
	}

	_, err = tx.Exec(ctx, `
        INSERT INTO lineage_events (
            event_id,
            event_time,
            event_type,
            event_data
        )
        VALUES ($1, $2, $3, $4)`,
		eventID,
		now,
		"DIRECT",
		eventDataJSON,
	)
	if err != nil {
		return DeclareOutcome{}, fmt.Errorf("inserting lineage event: %w", err)
	}

	if err := r.ensureAssetsExist(ctx, tx, sourceMRN, targetMRN); err != nil {
		return DeclareOutcome{}, err
	}

	// job_mrn records which job moved the data. It is optional: most
	// declared lineage is a plain relationship with no job behind it.
	var job *string
	if jobMRN != "" {
		job = &jobMRN
	}
	var declarer *string
	if declaredBy != "" {
		declarer = &declaredBy
	}

	var columnLineageJSON []byte
	if len(columnLineage) > 0 {
		columnLineageJSON, err = json.Marshal(columnLineage)
		if err != nil {
			return DeclareOutcome{}, fmt.Errorf("marshaling column lineage: %w", err)
		}
	}

	_, err = tx.Exec(ctx, `
        INSERT INTO lineage_edges (id, source_mrn, target_mrn, event_id, type, origin, job_mrn, declared_by, column_lineage)
        VALUES ($1, $2, $3, $4, $5, 'declared', $6, $7, $8)`,
		edgeID, sourceMRN, targetMRN, eventID, lineageType, job, declarer, columnLineageJSON,
	)
	if err != nil {
		return DeclareOutcome{}, fmt.Errorf("inserting lineage edge: %w", err)
	}

	if err := tx.Commit(ctx); err != nil {
		return DeclareOutcome{}, fmt.Errorf("committing transaction: %w", err)
	}

	return DeclareOutcome{EdgeID: edgeID.String()}, nil
}

func (r *PostgresRepository) ensureAssetsExist(ctx context.Context, tx pgx.Tx, sourceMRN, targetMRN string) error {
	if sourceMRN == targetMRN {
		return fmt.Errorf("an edge needs two different assets: %s", sourceMRN)
	}
	rows, err := tx.Query(ctx, `
        SELECT m FROM unnest($1::text[]) AS m
        WHERE NOT EXISTS (SELECT 1 FROM assets WHERE mrn = m)`, []string{sourceMRN, targetMRN})
	if err != nil {
		return fmt.Errorf("checking assets existence: %w", err)
	}
	missing, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("checking assets existence: %w", err)
	}
	if len(missing) > 0 {
		return &MissingAssetsError{MRNs: missing}
	}
	return nil
}

func (r *PostgresRepository) GetAssetLineage(ctx context.Context, assetID string, limit int, direction string) (*LineageResponse, error) {
	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("starting transaction: %w", err)
	}
	defer tx.Rollback(ctx)

	var mrn string
	err = tx.QueryRow(ctx, "SELECT mrn FROM assets WHERE id = $1", assetID).Scan(&mrn)
	if err != nil {
		if err == pgx.ErrNoRows {
			return nil, fmt.Errorf("asset not found: %s", assetID)
		}
		return nil, fmt.Errorf("getting asset mrn: %w", err)
	}

	nodes, err := r.scanLineageNodes(ctx, tx, `
	SELECT id, name, mrn, type, providers, description,
	metadata, schema, sources, tags,
	created_by, created_at, updated_at, last_sync_at, is_stub,
	0 as depth
	FROM assets WHERE mrn = $1`, mrn)
	if err != nil {
		return nil, fmt.Errorf("scanning root node: %w", err)
	}

	w, err := newWalk(ctx, tx, mrn)
	if err != nil {
		return nil, err
	}
	if direction != "downstream" {
		upstreamNodes, err := r.getNodes(ctx, tx, w, limit, true)
		if err != nil {
			return nil, err
		}
		nodes = append(nodes, upstreamNodes...)
	}

	if direction != "upstream" {
		downstreamNodes, err := r.getNodes(ctx, tx, w, limit, false)
		if err != nil {
			return nil, err
		}
		nodes = append(nodes, downstreamNodes...)
	}

	nodes = uniqueNodes(nodes)

	edges, err := r.getLineageEdges(ctx, tx, nodes, w)
	if err != nil {
		return nil, err
	}
	for i := range nodes {
		nodes[i].Partitions = len(w.direct[nodes[i].ID])
		if n := w.lowest[nodes[i].ID]; n != nodes[i].Partitions {
			nodes[i].LowestPartitions = n
		}
	}

	if err := r.fillLastRunStatus(ctx, tx, nodes); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("committing transaction: %w", err)
	}

	return &LineageResponse{
		Nodes: nodes,
		Edges: edges,
	}, nil
}

// getNodes reads the assets on one side of the walk's root, with the root's own partitions on the side of what it contains.
func (r *PostgresRepository) getNodes(ctx context.Context, tx pgx.Tx, w *walk, limit int, upstream bool) ([]LineageNode, error) {
	depth, err := w.follow(ctx, limit, upstream)
	if err != nil {
		return nil, err
	}
	if !upstream {
		for _, p := range w.direct[w.root] {
			depth[p] = 1
		}
	}
	mrns, depths := make([]string, 0, len(depth)), make([]int, 0, len(depth))
	for mrn, hops := range depth {
		if upstream {
			hops = -hops
		}
		mrns, depths = append(mrns, mrn), append(depths, hops)
	}
	return r.scanLineageNodes(ctx, tx, `
	SELECT a.id, a.name, a.mrn, a.type, a.providers, a.description,
		a.metadata, a.schema, a.sources, a.tags,
		a.created_by, a.created_at, a.updated_at, a.last_sync_at, a.is_stub,
		u.depth
	FROM unnest($1::text[], $2::integer[]) AS u(mrn, depth)
	JOIN assets a ON a.mrn = u.mrn
	ORDER BY a.mrn`, mrns, depths)
}

func (r *PostgresRepository) getLineageEdges(ctx context.Context, tx pgx.Tx, nodes []LineageNode, w *walk) ([]LineageEdge, error) {
	if len(nodes) == 0 {
		return []LineageEdge{}, nil
	}

	nodeMRNs := make([]string, len(nodes))
	shown := make(map[string]bool, len(nodes))
	for i, node := range nodes {
		shown[node.ID] = true
		if node.Asset.MRN != nil && *node.Asset.MRN != "" {
			nodeMRNs[i] = *node.Asset.MRN
		} else {
			nodeMRNs[i] = node.ID
		}
	}
	for partition := range w.table {
		nodeMRNs = append(nodeMRNs, partition)
	}

	rows, err := tx.Query(ctx, `
		SELECT DISTINCT
			e.id,
			e.source_mrn,
			e.target_mrn,
			e.job_mrn,
			COALESCE(e.type,
				CASE
					WHEN e.job_mrn IS NOT NULL THEN 'JOB'
					WHEN a1.type = 'Service' OR a2.type = 'Service' THEN 'SERVICE'
					ELSE 'DEFAULT'
				END
			) as type,
			e.origin,
			e.observation_count,
			e.last_seen_at,
			e.column_lineage, COALESCE(e.declared_by, '')
		FROM lineage_edges e
		JOIN assets a1 ON e.source_mrn = a1.mrn
		JOIN assets a2 ON e.target_mrn = a2.mrn
		WHERE e.source_mrn = ANY($1) AND e.target_mrn = ANY($1)
		ORDER BY e.source_mrn, e.target_mrn`, nodeMRNs)
	if err != nil {
		return nil, fmt.Errorf("querying edges: %w", err)
	}
	defer rows.Close()

	edges := []LineageEdge{}
	for rows.Next() {
		var edge LineageEdge
		var jobMRN *string
		var columnLineageJSON []byte
		if err := rows.Scan(&edge.ID, &edge.Source, &edge.Target, &jobMRN, &edge.Type, &edge.Origin, &edge.ObservationCount, &edge.LastSeenAt, &columnLineageJSON, &edge.DeclaredBy); err != nil {
			return nil, fmt.Errorf("scanning edge: %w", err)
		}
		if jobMRN != nil {
			edge.JobMRN = *jobMRN
		}
		if len(columnLineageJSON) > 0 {
			if err := json.Unmarshal(columnLineageJSON, &edge.ColumnLineage); err != nil {
				return nil, fmt.Errorf("unmarshaling column lineage: %w", err)
			}
		}
		edges = append(edges, edge)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating edges: %w", err)
	}

	return w.fold(ctx, edges, shown)
}

func (r *PostgresRepository) scanLineageNodes(ctx context.Context, tx pgx.Tx, query string, args ...interface{}) ([]LineageNode, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("querying nodes: %w", err)
	}
	defer rows.Close()

	nodes := []LineageNode{}
	for rows.Next() {
		var a asset.Asset
		var node LineageNode

		err := rows.Scan(
			&a.ID,
			&a.Name,
			&a.MRN,
			&a.Type,
			&a.Providers,
			&a.Description,
			&a.Metadata,
			&a.Schema,
			&a.Sources,
			&a.Tags,
			&a.CreatedBy,
			&a.CreatedAt,
			&a.UpdatedAt,
			&a.LastSyncAt,
			&a.IsStub,
			&node.Depth,
		)
		if err != nil {
			return nil, fmt.Errorf("scanning node: %w", err)
		}

		// Use MRN as the node ID for proper lineage relationships
		if a.MRN != nil && *a.MRN != "" {
			node.ID = *a.MRN
		} else {
			node.ID = a.ID
		}
		node.Type = a.Type
		node.Asset = &a
		nodes = append(nodes, node)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating nodes: %w", err)
	}

	return nodes, nil
}

func (r *PostgresRepository) StoreRunHistory(ctx context.Context, entry *RunHistoryEntry) error {
	runFacetsJSON, err := json.Marshal(entry.RunFacets)
	if err != nil {
		return fmt.Errorf("failed to marshal run facets: %w", err)
	}

	jobFacetsJSON, err := json.Marshal(entry.JobFacets)
	if err != nil {
		return fmt.Errorf("failed to marshal job facets: %w", err)
	}

	inputsJSON, err := json.Marshal(entry.Inputs)
	if err != nil {
		return fmt.Errorf("failed to marshal inputs: %w", err)
	}

	outputsJSON, err := json.Marshal(entry.Outputs)
	if err != nil {
		return fmt.Errorf("failed to marshal outputs: %w", err)
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return fmt.Errorf("failed to store run history: %w", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()

	eventTime, sentTime, known, err := dateRunEvent(ctx, tx, entry, time.Now().UTC())
	if err != nil {
		return fmt.Errorf("failed to store run history: %w", err)
	}
	if known {
		return nil
	}

	_, err = tx.Exec(ctx, `
		INSERT INTO run_history (
			id, asset_id, run_id, job_namespace, job_name,
			event_type, event_time, sent_time, producer, run_facets, job_facets,
			inputs, outputs, created_at
		) VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9, $10, $11, $12, $13, $14)
		ON CONFLICT (asset_id, run_id, event_type, event_time) DO NOTHING`,
		entry.ID, entry.AssetID, entry.RunID, entry.JobNamespace, entry.JobName,
		entry.EventType, eventTime, sentTime, entry.Producer, runFacetsJSON, jobFacetsJSON,
		inputsJSON, outputsJSON, entry.CreatedAt,
	)
	if err != nil {
		return fmt.Errorf("failed to store run history: %w", err)
	}
	if err := tx.Commit(ctx); err != nil {
		return fmt.Errorf("failed to store run history: %w", err)
	}
	return nil
}

// dateRunEvent says when an event of a run counts from, the date it was sent with when that is another, and whether the event is stored already. A run whose clock is less than a day ahead of the server's has all its events moved back by one amount, so their order and the run's duration hold. A date further ahead is no clock's, so only the event with it counts from when it came in.
func dateRunEvent(ctx context.Context, tx pgx.Tx, entry *RunHistoryEntry, received time.Time) (counts time.Time, sent *time.Time, known bool, err error) {
	// Two events of a run at once would each choose their own amount.
	if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1::text || ' ' || $2::text, 0))`, entry.AssetID, entry.RunID); err != nil {
		return time.Time{}, nil, false, fmt.Errorf("locking the run: %w", err)
	}
	at, received := entry.EventTime.Truncate(time.Microsecond), received.Truncate(time.Microsecond)
	var movedSent, movedTo *time.Time
	if err := tx.QueryRow(ctx, `
		SELECT EXISTS (SELECT 1 FROM run_history WHERE asset_id = $1 AND run_id = $2 AND event_type = $3 AND COALESCE(sent_time, event_time) = $4), moved.sent_time, moved.event_time
		FROM (SELECT 1) one LEFT JOIN LATERAL (
			SELECT sent_time, event_time FROM run_history WHERE asset_id = $1 AND run_id = $2 AND sent_time - INTERVAL '24 hours' < event_time LIMIT 1
		) moved ON true`, entry.AssetID, entry.RunID, entry.EventType, at).Scan(&known, &movedSent, &movedTo); err != nil {
		return time.Time{}, nil, false, fmt.Errorf("reading the run's events: %w", err)
	}
	if known {
		return time.Time{}, nil, true, nil
	}

	if !at.Before(received.Add(farAhead)) {
		return received, &at, false, nil
	}
	if at.Before(firstMovable) {
		return at, nil, false, nil
	}
	var by time.Duration
	if movedSent != nil {
		by = movedSent.Sub(*movedTo)
	}
	if at.Add(-by).After(received.Add(clockSkew)) {
		by = at.Sub(received)
		if err := moveRun(ctx, tx, entry.AssetID, entry.RunID, by, received); err != nil {
			return time.Time{}, nil, false, err
		}
	}
	if by == 0 {
		return at, nil, false, nil
	}
	return at.Add(-by), &at, false, nil
}

// farAhead is from when on a date is taken for a mistake and not for a clock that is ahead.
const farAhead = 24 * time.Hour

// firstMovable is the first date that can go back by farAhead and still be one JSON can say.
var firstMovable = time.Date(1, 1, 2, 0, 0, 0, 0, time.UTC)

// moveRun counts the stored events of a run from some time before the dates they were sent with, other than those dated far ahead.
func moveRun(ctx context.Context, tx pgx.Tx, assetID, runID string, by time.Duration, received time.Time) error {
	// By way of a time long ago, as one event may take the time another still has.
	for _, park := range []string{"1000 years", "0"} {
		if _, err := tx.Exec(ctx, `
			UPDATE run_history SET sent_time = COALESCE(sent_time, event_time), event_time = COALESCE(sent_time, event_time) - $3::interval - $4::text::interval
			WHERE asset_id = $1 AND run_id = $2 AND COALESCE(sent_time, event_time) >= $5 AND COALESCE(sent_time, event_time) < $6
				AND (sent_time IS NULL OR sent_time - INTERVAL '24 hours' < event_time OR event_time < sent_time - INTERVAL '900 years')`,
			assetID, runID, by, park, firstMovable, received.Add(farAhead)); err != nil {
			return fmt.Errorf("moving the run's events: %w", err)
		}
	}
	return nil
}

// RunInputs lists the input datasets every stored event of a run named, newest event first, so a later event that names an input only by namespace and name can be matched to the facets an earlier event gave it.
func (r *PostgresRepository) RunInputs(ctx context.Context, runID string) ([]Dataset, error) {
	rows, err := r.db.Query(ctx, `SELECT inputs FROM run_history WHERE run_id = $1 AND inputs <> '[]'::jsonb ORDER BY event_time DESC, created_at DESC`, runID)
	if err != nil {
		return nil, fmt.Errorf("reading run inputs: %w", err)
	}
	defer rows.Close()
	var out []Dataset
	for rows.Next() {
		var raw []byte
		if err := rows.Scan(&raw); err != nil {
			return nil, fmt.Errorf("scanning run inputs: %w", err)
		}
		var ds []Dataset
		if err := json.Unmarshal(raw, &ds); err != nil {
			continue
		}
		out = append(out, ds...)
	}
	return out, rows.Err()
}

// RunJob returns the MRN of the job asset that recorded a run.
func (r *PostgresRepository) RunJob(ctx context.Context, runID string) (string, error) {
	var m string
	err := r.db.QueryRow(ctx, `
		SELECT a.mrn FROM run_history rh JOIN assets a ON a.id = rh.asset_id
		WHERE rh.run_id = $1 LIMIT 1`, runID).Scan(&m)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("finding the job of run %s: %w", runID, err)
	}
	return m, nil
}

// ChildJobs lists the job assets whose runs name runID in their parent run facet.
func (r *PostgresRepository) ChildJobs(ctx context.Context, runID string) ([]string, error) {
	rows, err := r.db.Query(ctx, `
		SELECT DISTINCT a.mrn FROM run_history rh JOIN assets a ON a.id = rh.asset_id
		WHERE (rh.run_facets ? 'parent' OR rh.run_facets ? 'parentRun')
		  AND COALESCE(rh.run_facets->'parent'->'run'->>'runId', rh.run_facets->'parentRun'->'run'->>'runId') = $1`, runID)
	if err != nil {
		return nil, fmt.Errorf("finding the runs %s started: %w", runID, err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// BatchObservedLineage upserts a batch of runtime-observed edges in a single
// transaction. For each edge, if (source, target, type) already exists with
// origin='observed', observation_count is incremented and last_seen_at refreshed;
// otherwise a fresh edge + event row is inserted. Caller must ensure both
// asset MRNs exist; missing assets are skipped silently (best-effort runtime
// telemetry should not fail an agent run because a tool returned a stale MRN).
func (r *PostgresRepository) BatchObservedLineage(ctx context.Context, edges []ObservedEdge) ([]ObservedEdge, error) {
	if len(edges) == 0 {
		return nil, nil
	}

	tx, err := r.db.Begin(ctx)
	if err != nil {
		return nil, fmt.Errorf("starting transaction: %w", err)
	}
	defer tx.Rollback(ctx)

	// Filter out edges where either side does not exist as a real asset.
	mrns := make([]string, 0, len(edges)*2)
	for _, e := range edges {
		mrns = append(mrns, e.Source, e.Target)
	}
	rows, err := tx.Query(ctx, `SELECT mrn FROM assets WHERE mrn = ANY($1)`, mrns)
	if err != nil {
		return nil, fmt.Errorf("checking asset existence: %w", err)
	}
	known := make(map[string]struct{})
	for rows.Next() {
		var m string
		if err := rows.Scan(&m); err != nil {
			rows.Close()
			return nil, fmt.Errorf("scanning asset mrn: %w", err)
		}
		known[m] = struct{}{}
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating asset rows: %w", err)
	}

	var added []ObservedEdge
	now := time.Now()
	for _, e := range edges {
		if e.Type == "" {
			continue
		}
		if _, ok := known[e.Source]; !ok {
			continue
		}
		if _, ok := known[e.Target]; !ok {
			continue
		}

		eventID := uuid.New()
		edgeID := uuid.New()
		eventData, err := json.Marshal(map[string]interface{}{
			"source": e.Source,
			"target": e.Target,
			"type":   e.Type,
			"origin": "observed",
		})
		if err != nil {
			return nil, fmt.Errorf("marshaling event data: %w", err)
		}

		// Insert the event up-front. If the edge already exists we end up with
		// a fresh event_id that is not pointed at; that is acceptable — events
		// are an audit log and orphan rows are rare.
		if _, err := tx.Exec(ctx, `
            INSERT INTO lineage_events (event_id, event_time, event_type, event_data)
            VALUES ($1, $2, $3, $4)`,
			eventID, now, "OBSERVED", eventData,
		); err != nil {
			return nil, fmt.Errorf("inserting lineage event: %w", err)
		}

		// xmax is only set on a row that was there and got updated.
		var isNew bool
		if err := tx.QueryRow(ctx, `
            INSERT INTO lineage_edges (id, source_mrn, target_mrn, event_id, type, origin, observation_count, last_seen_at)
            VALUES ($1, $2, $3, $4, $5, 'observed', 1, $6)
            ON CONFLICT (source_mrn, target_mrn, type) WHERE origin = 'observed'
            DO UPDATE SET observation_count = lineage_edges.observation_count + 1,
                          last_seen_at = EXCLUDED.last_seen_at
            RETURNING xmax = 0`,
			edgeID, e.Source, e.Target, eventID, e.Type, now,
		).Scan(&isNew); err != nil {
			return nil, fmt.Errorf("upserting observed lineage edge: %w", err)
		}
		if isNew {
			added = append(added, e)
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, fmt.Errorf("committing transaction: %w", err)
	}
	return added, nil
}

func (r *PostgresRepository) GetImmediateNeighbors(ctx context.Context, assetMRN string, direction string) ([]string, error) {
	var query string
	switch direction {
	case "upstream":
		query = `SELECT DISTINCT source_mrn FROM lineage_edges WHERE target_mrn = $1`
	case "downstream":
		query = `SELECT DISTINCT target_mrn FROM lineage_edges WHERE source_mrn = $1`
	default:
		return nil, fmt.Errorf("invalid direction: %q", direction)
	}

	rows, err := r.db.Query(ctx, query, assetMRN)
	if err != nil {
		return nil, fmt.Errorf("querying immediate neighbors: %w", err)
	}
	defer rows.Close()

	mrns := []string{}
	for rows.Next() {
		var mrn string
		if err := rows.Scan(&mrn); err != nil {
			return nil, fmt.Errorf("scanning neighbor MRN: %w", err)
		}
		mrns = append(mrns, mrn)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating neighbors: %w", err)
	}

	return mrns, nil
}

// fillLastRunStatus sets each node's latest run outcome from its run history, so the canvas can mark assets whose last run failed. Only the newest event per asset is read, through the asset_id and event_time indexes.
func (r *PostgresRepository) fillLastRunStatus(ctx context.Context, tx pgx.Tx, nodes []LineageNode) error {
	if len(nodes) == 0 {
		return nil
	}
	ids := make([]string, 0, len(nodes))
	for _, n := range nodes {
		if n.Asset != nil && n.Asset.ID != "" {
			ids = append(ids, n.Asset.ID)
		}
	}
	// The latest run's outcome, a failure winning over a COMPLETE the producer sent after it.
	rows, err := tx.Query(ctx, `
		WITH latest AS (
			SELECT DISTINCT ON (asset_id) asset_id, run_id
			FROM run_history
			WHERE asset_id = ANY($1)
			ORDER BY asset_id, event_time DESC
		)
		SELECT l.asset_id,
			CASE
				WHEN bool_or(rh.event_type = 'FAIL') THEN 'FAIL'
				WHEN bool_or(rh.event_type = 'ABORT') THEN 'ABORT'
				WHEN bool_or(rh.event_type = 'COMPLETE') THEN 'COMPLETE'
				WHEN bool_or(rh.event_type IN ('START', 'RUNNING')) THEN 'RUNNING'
				ELSE 'OTHER'
			END
		FROM latest l
		JOIN run_history rh ON rh.asset_id = l.asset_id AND rh.run_id = l.run_id
		GROUP BY l.asset_id`, ids)
	if err != nil {
		return fmt.Errorf("querying last runs: %w", err)
	}
	defer rows.Close()

	status := make(map[string]string, len(ids))
	for rows.Next() {
		var id, eventType string
		if err := rows.Scan(&id, &eventType); err != nil {
			return fmt.Errorf("scanning last run: %w", err)
		}
		status[id] = RunStatusOf(eventType)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterating last runs: %w", err)
	}
	for i := range nodes {
		if nodes[i].Asset != nil {
			nodes[i].LastRunStatus = status[nodes[i].Asset.ID]
		}
	}
	return nil
}

// RunStatusOf maps an OpenLineage run event type onto the outcome the UI shows. Events that say nothing about the outcome, such as OTHER, read as empty.
func RunStatusOf(eventType string) string {
	switch strings.ToUpper(eventType) {
	case "COMPLETE":
		return "succeeded"
	case "FAIL", "ABORT":
		return "failed"
	case "START", "RUNNING":
		return "running"
	}
	return ""
}

// uniqueNodes keeps one node per asset. An asset that is both upstream and downstream of the root, such as a job that reads and writes the same table, is found by both walks; the copy nearest the root is kept.
func uniqueNodes(nodes []LineageNode) []LineageNode {
	index := make(map[string]int, len(nodes))
	out := make([]LineageNode, 0, len(nodes))
	for _, n := range nodes {
		key := n.ID
		if n.Asset != nil && n.Asset.MRN != nil {
			key = *n.Asset.MRN
		}
		if i, ok := index[key]; ok {
			if abs(n.Depth) < abs(out[i].Depth) {
				out[i] = n
			}
			continue
		}
		index[key] = len(out)
		out = append(out, n)
	}
	return out
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}
