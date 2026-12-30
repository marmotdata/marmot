package runs

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/rs/zerolog/log"
)

const (
	duplicateKeyErrorCode = "23505"
)

var (
	ErrNotFound = errors.New("run not found")
	ErrConflict = errors.New("run already exists")
)

type RunEntity struct {
	ID           string    `json:"id"`
	RunID        string    `json:"run_id"`
	EntityType   string    `json:"entity_type"`
	EntityMRN    string    `json:"entity_mrn"`
	EntityName   string    `json:"entity_name,omitempty"`
	Status       string    `json:"status"`
	ErrorMessage string    `json:"error_message,omitempty"`
	CreatedAt    time.Time `json:"created_at"`
} // @name RunEntity

type Repository interface {
	Create(ctx context.Context, run *plugin.Run) error
	Get(ctx context.Context, id string) (*plugin.Run, error)
	GetByRunID(ctx context.Context, runID string) (*plugin.Run, error)
	Update(ctx context.Context, run *plugin.Run) error
	List(ctx context.Context, pipelineName string, limit, offset int) ([]*plugin.Run, int, error)
	ListWithFilters(ctx context.Context, pipelines, statuses []string, limit, offset int) ([]*plugin.Run, int, []string, error)
	AddCheckpoint(ctx context.Context, runDBID string, checkpoint *plugin.RunCheckpoint) error
	DeleteCheckpoints(ctx context.Context, pipelineName, sourceName string) error
	GetLastRunCheckpoints(ctx context.Context, pipelineName, sourceName, owner, runID string) (map[string]*plugin.RunCheckpoint, string, error)
	ListOwners(ctx context.Context, pipelineName, sourceName string) ([]string, error)
	// IdleOwners returns when each other owner of the same person last ran a pipeline's source, leaving out one that ran in the last 30 days and since this owner's first run, which is another system still in use.
	IdleOwners(ctx context.Context, pipelineName, sourceName, owner string) (map[string]time.Time, error)
	// CheckpointedElsewhere reports whether the latest completed run of any other pipeline, source or owner still sends an entity. With samePipelineSource only the other owners of this pipeline and source are asked.
	CheckpointedElsewhere(ctx context.Context, entityType, entityMRN, pipelineName, sourceName, owner string, samePipelineSource bool) (bool, error)
	// CleanupStaleRuns fails the runs of owner, in any zone, that started longer ago than timeout and never ended, and returns them.
	CleanupStaleRuns(ctx context.Context, owner string, timeout time.Duration) ([]*plugin.Run, error)
	AddRunEntity(ctx context.Context, runDBID string, entity *RunEntity) error
	// QueueRecord queues an entity and its checkpoint, to be written with what they are about.
	QueueRecord(b *pgx.Batch, runDBID string, entity *RunEntity, checkpoint *plugin.RunCheckpoint)
	// RecordKept notes on a run that goes on what it kept for a person to say whether it is gone. KeptAssets lists what is left of that, and KeptBefore what is left of that of several runs, by their run IDs, as far as it was kept because its whole type was missing.
	RecordKept(ctx context.Context, runDBID string, missing *plugin.MissingAssets, mrns, names []string) error
	KeptAssets(ctx context.Context, runDBID string) ([]string, error)
	KeptBefore(ctx context.Context, runIDs []string) (map[string]bool, error)
	// HoldRuns holds up later runs of the same pipeline, source and owner, and gives nil when somebody else has them held up or a run is just looking. RemovalGoesOn tells a run whether it has to wait.
	HoldRuns(ctx context.Context, run *plugin.Run) (RemovalHold, error)
	RemovalGoesOn(ctx context.Context, run *plugin.Run) (bool, error)
	// ClaimMissing notes who has what a run kept removed, and reports false when that is settled or a later run of the same pipeline, source and owner has looked again or is looking now. NoteRemoval gives a sign of the work, or notes that it stopped, and FinishRemoval ends it.
	ClaimMissing(ctx context.Context, runDBID, by string) (bool, error)
	NoteRemoval(ctx context.Context, runDBID string, missing *plugin.MissingAssets, going bool) error
	FinishRemoval(ctx context.Context, run *plugin.Run) error
	// NotRemoved lists which of some assets the run does not record as removed.
	NotRemoved(ctx context.Context, runDBID string, mrns []string) ([]string, error)
	// ForgetLinks notes that links and documents a run kept are gone.
	ForgetLinks(ctx context.Context, runDBID string, keys []string) error
	// SettledAsEmpty gives the pipeline's last run whose missing assets a person had removed, or nil when a run has created an asset since.
	SettledAsEmpty(ctx context.Context, run *plugin.Run) (*plugin.Run, error)
	ListRunEntities(ctx context.Context, runDBID, entityType, status string, limit, offset int) ([]*RunEntity, int, error)
}

type PostgresRepository struct {
	db *pgxpool.Pool
	// removals has a place for each removal that may go on at once.
	removals chan struct{}
}

func NewPostgresRepository(db *pgxpool.Pool) *PostgresRepository {
	return &PostgresRepository{db: db, removals: make(chan struct{}, removalsAtOnce(db))}
}

func (r *PostgresRepository) Create(ctx context.Context, run *plugin.Run) error {
	configJSON, err := json.Marshal(run.Config)
	if err != nil {
		return fmt.Errorf("marshaling config: %w", err)
	}

	query := `
		INSERT INTO runs (id, pipeline_name, source_name, run_id, status, started_at, config, created_by, owner)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8, $9)`

	_, err = r.db.Exec(ctx, query,
		run.ID, run.PipelineName, run.SourceName, run.RunID,
		run.Status, run.StartedAt, configJSON, run.CreatedBy, run.Owner)

	if err != nil {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == duplicateKeyErrorCode {
			return ErrConflict
		}
		return fmt.Errorf("inserting run: %w", err)
	}

	return nil
}

func (r *PostgresRepository) Get(ctx context.Context, id string) (*plugin.Run, error) {
	return r.scanSingleRun(ctx, `
		SELECT id, pipeline_name, source_name, run_id, status, started_at,
		       completed_at, error_message, config, summary, created_by, owner
		FROM runs WHERE id = $1`, id)
}

func (r *PostgresRepository) GetByRunID(ctx context.Context, runID string) (*plugin.Run, error) {
	return r.scanSingleRun(ctx, `
		SELECT id, pipeline_name, source_name, run_id, status, started_at,
		       completed_at, error_message, config, summary, created_by, owner
		FROM runs WHERE run_id = $1`, runID)
}

// MaskStoredSecrets masks the sensitive fields of run configs stored before secrets were masked on write, leaving runs whose plugin is not loaded as they are, and reports how many runs it changed
func (r *PostgresRepository) MaskStoredSecrets(ctx context.Context) (int, error) {
	const pageSize = 500
	type storedRun struct {
		id, source string
		config     []byte
	}
	changed := 0
	after := "00000000-0000-0000-0000-000000000000"
	for {
		rows, err := r.db.Query(ctx, `
			SELECT id::text, source_name, config FROM runs
			WHERE config IS NOT NULL AND id > $1::uuid
			ORDER BY id LIMIT $2`, after, pageSize)
		if err != nil {
			return changed, fmt.Errorf("listing run configs: %w", err)
		}
		var page []storedRun
		for rows.Next() {
			var sr storedRun
			if err := rows.Scan(&sr.id, &sr.source, &sr.config); err != nil {
				rows.Close()
				return changed, fmt.Errorf("scanning run config: %w", err)
			}
			page = append(page, sr)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return changed, fmt.Errorf("listing run configs: %w", err)
		}

		for _, sr := range page {
			var config plugin.RawPluginConfig
			if err := json.Unmarshal(sr.config, &config); err != nil || config == nil {
				continue
			}
			masked := plugin.MaskConfigForPlugin(sr.source, config)
			if masked == nil || reflect.DeepEqual(masked, config) {
				continue
			}
			data, err := json.Marshal(masked)
			if err != nil {
				return changed, fmt.Errorf("marshaling run config: %w", err)
			}
			if _, err := r.db.Exec(ctx, `UPDATE runs SET config = $1 WHERE id = $2::uuid`, data, sr.id); err != nil {
				return changed, fmt.Errorf("masking run %s: %w", sr.id, err)
			}
			changed++
		}

		if len(page) < pageSize {
			return changed, nil
		}
		after = page[len(page)-1].id
	}
}

func (r *PostgresRepository) Update(ctx context.Context, run *plugin.Run) error {
	var summaryJSON []byte
	var err error
	if run.Summary != nil {
		summaryJSON, err = json.Marshal(run.Summary)
		if err != nil {
			return fmt.Errorf("marshaling summary: %w", err)
		}
	}

	query := `
		UPDATE runs 
		SET status = $1, completed_at = $2, error_message = $3, summary = $4
		WHERE id = $5`

	commandTag, err := r.db.Exec(ctx, query,
		run.Status, run.CompletedAt, run.ErrorMessage, summaryJSON, run.ID)

	if err != nil {
		return fmt.Errorf("updating run: %w", err)
	}

	if commandTag.RowsAffected() == 0 {
		return ErrNotFound
	}

	return nil
}

func (r *PostgresRepository) List(ctx context.Context, pipelineName string, limit, offset int) ([]*plugin.Run, int, error) {
	var total int
	countQuery := "SELECT COUNT(*) FROM runs"
	countArgs := []interface{}{}

	if pipelineName != "" {
		countQuery += " WHERE pipeline_name = $1"
		countArgs = append(countArgs, pipelineName)
	}

	err := r.db.QueryRow(ctx, countQuery, countArgs...).Scan(&total)
	if err != nil {
		return nil, 0, fmt.Errorf("counting runs: %w", err)
	}

	query := `
		SELECT id, pipeline_name, source_name, run_id, status, started_at,
		       completed_at, error_message, config, summary, created_by, owner
		FROM runs`

	args := []interface{}{}
	if pipelineName != "" {
		query += " WHERE pipeline_name = $1 ORDER BY started_at DESC LIMIT $2 OFFSET $3"
		args = append(args, pipelineName, limit, offset)
	} else {
		query += " ORDER BY started_at DESC LIMIT $1 OFFSET $2"
		args = append(args, limit, offset)
	}

	runs, err := r.scanMultipleRuns(ctx, query, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("scanning runs: %w", err)
	}

	return runs, total, nil
}

const (
	addCheckpointQuery = `
		INSERT INTO run_checkpoints (id, run_id, entity_type, entity_mrn, operation, source_fields, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7)
		ON CONFLICT (run_id, entity_type, entity_mrn)
		DO UPDATE SET operation = $5, source_fields = $6, created_at = $7`
	addRunEntityQuery = `
		INSERT INTO run_entities (id, run_id, entity_type, entity_mrn, entity_name, status, error_message, created_at)
		VALUES ($1, $2, $3, $4, $5, $6, $7, $8)
		ON CONFLICT (run_id, entity_type, entity_mrn)
		DO UPDATE SET status = $6, error_message = $7, created_at = $8`
)

func checkpointValues(runDBID string, c *plugin.RunCheckpoint) []any {
	return []any{c.ID, runDBID, c.EntityType, c.EntityMRN, c.Operation, c.SourceFields, c.CreatedAt}
}

func entityValues(runDBID string, e *RunEntity) []any {
	return []any{e.ID, runDBID, e.EntityType, e.EntityMRN, e.EntityName, e.Status, e.ErrorMessage, e.CreatedAt}
}

func (r *PostgresRepository) QueueRecord(b *pgx.Batch, runDBID string, entity *RunEntity, checkpoint *plugin.RunCheckpoint) {
	b.Queue(addRunEntityQuery, entityValues(runDBID, entity)...)
	b.Queue(addCheckpointQuery, checkpointValues(runDBID, checkpoint)...)
}

func (r *PostgresRepository) AddCheckpoint(ctx context.Context, runDBID string, checkpoint *plugin.RunCheckpoint) error {
	_, err := r.db.Exec(ctx, addCheckpointQuery, checkpointValues(runDBID, checkpoint)...)

	if err != nil {
		return fmt.Errorf("inserting checkpoint: %w", err)
	}

	return nil
}

// sendsAll holds for a run that is known to send all it finds: a server's own, or one of a marmot ingest that gave signs of life.
func sendsAll(run string) string {
	return `(` + run + `.owner LIKE 'schedule:%' OR EXISTS (SELECT 1 FROM ingestion_job_runs j WHERE j.plugin_run_id = ` + run + `.id AND j.claimed_by IS NOT NULL))`
}

// lastRunCheckpointsQuery reads the checkpoints of the run that forms the
// baseline for staleness and for the deletion guard, and over them what the
// owner's runs that ended since then began wrote before they were cut short.
// One of marmot ingest that dies ends only minutes later, and may see the
// next one come and go before. Such a run counts only between runs that send
// all they find: a script may send a part at a time, and the parts another run
// leaves out are not gone. $4 is the run that asks, or empty for all there is.
var lastRunCheckpointsQuery = `
		WITH last_successful_run AS (
			SELECT r.id, r.run_id, r.owner
			FROM runs r
			WHERE r.pipeline_name = $1 AND r.source_name = $2 AND r.status = 'completed'
			  -- This owner's own runs, or failing those the same person's runs before they set a zone, or the runs from before runs had owners, which the owner's first run takes over.
			  AND (r.owner = $3 OR ((r.owner = '' OR ($3 <> '' AND split_part(r.owner, '/', 1) = split_part($3, '/', 1))) AND NOT EXISTS (
			      SELECT 1 FROM runs o WHERE o.pipeline_name = $1 AND o.source_name = $2 AND o.owner = $3 AND o.status = 'completed'
			        AND EXISTS (SELECT 1 FROM run_checkpoints oc WHERE oc.run_id = o.id))))
			  -- Skip a run that recorded nothing. A harvest can come back
			  -- empty because a source was unreachable or a credential
			  -- lapsed, and treating that as the new baseline would tell the
			  -- next run that the catalog was always empty, so nothing looks
			  -- stale and nothing looks like a mass deletion.
			  AND EXISTS (SELECT 1 FROM run_checkpoints c WHERE c.run_id = r.id)
			ORDER BY (r.owner = $3) DESC, (r.owner <> '') DESC, r.completed_at DESC
			LIMIT 1
		), known AS (
			SELECT id, run_id, owner FROM last_successful_run
			UNION ALL
			(SELECT r.id, r.run_id, r.owner FROM runs r
			WHERE r.pipeline_name = $1 AND r.source_name = $2 AND r.owner = $3 AND r.status IN ('failed', 'cancelled')
			  AND NOT EXISTS (SELECT 1 FROM last_successful_run l JOIN runs b ON b.id = l.id WHERE l.owner <> $3 OR b.started_at >= COALESCE(r.completed_at, r.started_at))
			  AND EXISTS (SELECT 1 FROM run_checkpoints c WHERE c.run_id = r.id)
			  AND ($4 = '' OR (` + sendsAll("r") + ` AND EXISTS (SELECT 1 FROM runs asks WHERE asks.id = NULLIF($4, '')::uuid AND ` + sendsAll("asks") + `)))
			-- A pipeline that has failed for months has many, and each that got as far as writing goes over what the ones before wrote.
			ORDER BY r.started_at DESC LIMIT 10)
		), scripted AS MATERIALIZED (
			-- What a script sent too in a run it never completed is not gone because a run that died sent it last. Of links only the owner's own scripts matter, as settling a link asks what everybody else says of it. Read once, as an asset has a checkpoint in every run there ever was.
			SELECT DISTINCT c.entity_type, c.entity_mrn FROM runs s JOIN run_checkpoints c ON c.run_id = s.id
			WHERE s.pipeline_name = $1 AND s.source_name = $2 AND s.status <> 'completed' AND c.operation NOT IN ('deleted', 'failed') AND NOT ` + sendsAll("s") + `
			  AND (c.entity_type <> 'lineage' OR s.owner = $3)
			  AND EXISTS (SELECT 1 FROM known WHERE $4 <> '' AND id IS DISTINCT FROM (SELECT id FROM last_successful_run))
		)
		SELECT DISTINCT ON (c.entity_type, c.entity_mrn) c.id, c.entity_type, c.entity_mrn, c.operation, c.source_fields, c.created_at, k.run_id, k.owner
		FROM known k
		-- One run at a time by the index: the planner expects many runs here and would read the whole table.
		CROSS JOIN LATERAL (SELECT * FROM run_checkpoints WHERE run_id = k.id OFFSET 0) c
		LEFT JOIN scripted x ON x.entity_type = c.entity_type AND x.entity_mrn = c.entity_mrn
		WHERE k.id = (SELECT id FROM last_successful_run) OR c.operation = 'deleted' OR x.entity_mrn IS NULL
		ORDER BY c.entity_type, c.entity_mrn, c.created_at DESC`

// GetLastRunCheckpoints reads the checkpoints of the run that is the owner's baseline, and reports whose run that was: the owner's own, or "" when the owner has no runs yet and inherits the baseline from before runs had owners.
func (r *PostgresRepository) GetLastRunCheckpoints(ctx context.Context, pipelineName, sourceName, owner, runID string) (map[string]*plugin.RunCheckpoint, string, error) {
	rows, err := r.db.Query(ctx, lastRunCheckpointsQuery, pipelineName, sourceName, owner, runID)
	if err != nil {
		return nil, "", fmt.Errorf("querying checkpoints: %w", err)
	}
	defer rows.Close()

	checkpoints := make(map[string]*plugin.RunCheckpoint)
	baselineOwner := owner
	for rows.Next() {
		var checkpoint plugin.RunCheckpoint
		err := rows.Scan(
			&checkpoint.ID,
			&checkpoint.EntityType,
			&checkpoint.EntityMRN,
			&checkpoint.Operation,
			&checkpoint.SourceFields,
			&checkpoint.CreatedAt,
			&checkpoint.RunID,
			&baselineOwner,
		)
		if err != nil {
			return nil, "", fmt.Errorf("scanning checkpoint: %w", err)
		}

		// An earlier release may have noted a link under two spellings of its type, one of them as deleted.
		key := checkpoint.EntityMRN
		if checkpoint.EntityType == "lineage" {
			key = linkKeyNow(key)
		}
		if had := checkpoints[key]; had == nil || had.Operation == StatusDeleted {
			checkpoints[key] = &checkpoint
		}
	}
	if err := rows.Err(); err != nil {
		return nil, "", fmt.Errorf("reading checkpoints: %w", err)
	}

	return checkpoints, baselineOwner, nil
}

// overtakenRun is a run, r, that ended only after a later one of the same pipeline, source and owner had gone well.
const overtakenRun = `EXISTS (
	SELECT 1 FROM runs later
	WHERE later.pipeline_name = r.pipeline_name AND later.source_name = r.source_name AND later.owner = r.owner
	  AND later.status = 'completed' AND later.started_at > r.started_at AND later.completed_at <= r.completed_at)`

// Overtaken reports whether a later run of the same pipeline, source and owner had gone well by the time that this one ended.
func (r *PostgresRepository) Overtaken(ctx context.Context, run *plugin.Run) (bool, error) {
	var overtaken bool
	if err := r.db.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM runs r WHERE id = $1 AND `+overtakenRun+`)`, run.ID).Scan(&overtaken); err != nil {
		return false, fmt.Errorf("reading whether a later run went well: %w", err)
	}
	return overtaken, nil
}

// FailedBefore reports whether the run of the same pipeline, source and owner that ended before run failed. One that was cancelled says nothing about the pipeline, so it is passed over, as is a failure that a later run had made good.
func (r *PostgresRepository) FailedBefore(ctx context.Context, run *plugin.Run) (bool, error) {
	var status plugin.RunStatus
	err := r.db.QueryRow(ctx, `
		SELECT status FROM runs r
		WHERE pipeline_name = $1 AND source_name = $2 AND owner = $3 AND id <> $4
		  AND (status = 'completed' OR status = 'failed' AND NOT `+overtakenRun+`)
		  AND completed_at < (SELECT completed_at FROM runs WHERE id = $4)
		ORDER BY completed_at DESC LIMIT 1`, run.PipelineName, run.SourceName, run.Owner, run.ID).Scan(&status)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("reading how the run before ended: %w", err)
	}
	return status == plugin.StatusFailed, nil
}

// ListOwners returns everyone who has run a pipeline's source, including "" for runs from before runs had owners.
func (r *PostgresRepository) ListOwners(ctx context.Context, pipelineName, sourceName string) ([]string, error) {
	rows, err := r.db.Query(ctx, `SELECT DISTINCT owner FROM runs WHERE pipeline_name = $1 AND source_name = $2`, pipelineName, sourceName)
	if err != nil {
		return nil, fmt.Errorf("listing run owners: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (r *PostgresRepository) IdleOwners(ctx context.Context, pipelineName, sourceName, owner string) (map[string]time.Time, error) {
	rows, err := r.db.Query(ctx, `
		SELECT owner, MAX(started_at) FROM runs
		WHERE pipeline_name = $1 AND source_name = $2 AND owner <> $3 AND split_part(owner, '/', 1) = split_part($3, '/', 1)
		GROUP BY owner
		HAVING MAX(started_at) < GREATEST(NOW() - INTERVAL '30 days', (
			SELECT MIN(started_at) FROM runs WHERE pipeline_name = $1 AND source_name = $2 AND owner = $3 AND status = 'completed'))`,
		pipelineName, sourceName, owner)
	if err != nil {
		return nil, fmt.Errorf("listing idle run owners: %w", err)
	}
	defer rows.Close()
	idle := map[string]time.Time{}
	for rows.Next() {
		var other string
		var last time.Time
		if err := rows.Scan(&other, &last); err != nil {
			return nil, fmt.Errorf("scanning idle run owner: %w", err)
		}
		idle[other] = last
	}
	return idle, rows.Err()
}

func (r *PostgresRepository) CheckpointedElsewhere(ctx context.Context, entityType, entityMRN, pipelineName, sourceName, owner string, samePipelineSource bool) (bool, error) {
	var found bool
	err := r.db.QueryRow(ctx, `
		SELECT EXISTS (
			SELECT 1
			FROM run_checkpoints c
			JOIN runs r ON r.id = c.run_id
			WHERE c.entity_type = $1 AND c.entity_mrn = $2
			  AND c.operation NOT IN ('deleted', 'failed')
			  AND r.status = 'completed'
			  AND NOT (r.pipeline_name = $3 AND r.source_name = $4 AND r.owner = $5)
			  AND (NOT $6 OR (r.pipeline_name = $3 AND r.source_name = $4))
			  -- Only each writer's latest run that recorded anything counts, as for a baseline.
			  AND r.id = (
			      SELECT l.id FROM runs l
			      WHERE l.pipeline_name = r.pipeline_name AND l.source_name = r.source_name AND l.owner = r.owner
			        AND l.status = 'completed' AND EXISTS (SELECT 1 FROM run_checkpoints lc WHERE lc.run_id = l.id)
			      ORDER BY l.completed_at DESC
			      LIMIT 1))`,
		entityType, entityMRN, pipelineName, sourceName, owner, samePipelineSource).Scan(&found)
	if err != nil {
		return false, fmt.Errorf("checking other runs' checkpoints: %w", err)
	}
	return found, nil
}

func (r *PostgresRepository) CleanupStaleRuns(ctx context.Context, owner string, timeout time.Duration) ([]*plugin.Run, error) {
	cutoffTime := time.Now().Add(-timeout)

	query := `
		UPDATE runs 
		SET status = 'failed', 
		    completed_at = NOW(), 
		    error_message = 'Run timed out - CLI may have been terminated'
		WHERE status = 'running' 
		  AND started_at < $1
		  AND (owner = $2 OR starts_with(owner, $2 || '/'))
		RETURNING id, pipeline_name, source_name, run_id, status, started_at,
		          completed_at, error_message, config, summary, created_by, owner`

	stale, err := r.scanMultipleRuns(ctx, query, cutoffTime, owner)
	if err != nil {
		return nil, fmt.Errorf("cleaning up stale runs: %w", err)
	}

	return stale, nil
}

func (r *PostgresRepository) AddRunEntity(ctx context.Context, runDBID string, entity *RunEntity) error {
	_, err := r.db.Exec(ctx, addRunEntityQuery, entityValues(runDBID, entity)...)

	if err != nil {
		return fmt.Errorf("inserting run entity: %w", err)
	}

	return nil
}

func (r *PostgresRepository) ListRunEntities(ctx context.Context, runDBID, entityType, status string, limit, offset int) ([]*RunEntity, int, error) {
	countQuery := "SELECT COUNT(*) FROM run_entities WHERE run_id = $1"
	countArgs := []interface{}{runDBID}

	if entityType != "" {
		countQuery += " AND entity_type = $" + fmt.Sprintf("%d", len(countArgs)+1)
		countArgs = append(countArgs, entityType)
	}
	if status != "" {
		countQuery += " AND status = $" + fmt.Sprintf("%d", len(countArgs)+1)
		countArgs = append(countArgs, status)
	}

	var total int
	err := r.db.QueryRow(ctx, countQuery, countArgs...).Scan(&total)
	if err != nil {
		return nil, 0, fmt.Errorf("counting run entities: %w", err)
	}

	query := `
		SELECT id, run_id, entity_type, entity_mrn, entity_name, status, error_message, created_at
		FROM run_entities 
		WHERE run_id = $1`

	args := []interface{}{runDBID}

	if entityType != "" {
		query += " AND entity_type = $" + fmt.Sprintf("%d", len(args)+1)
		args = append(args, entityType)
	}
	if status != "" {
		query += " AND status = $" + fmt.Sprintf("%d", len(args)+1)
		args = append(args, status)
	}

	query += " ORDER BY created_at DESC LIMIT $" + fmt.Sprintf("%d", len(args)+1) +
		" OFFSET $" + fmt.Sprintf("%d", len(args)+2)
	args = append(args, limit, offset)

	rows, err := r.db.Query(ctx, query, args...)
	if err != nil {
		return nil, 0, fmt.Errorf("querying run entities: %w", err)
	}
	defer rows.Close()

	entities := []*RunEntity{}
	for rows.Next() {
		var entity RunEntity
		var entityName sql.NullString
		var errorMessage sql.NullString

		err := rows.Scan(
			&entity.ID,
			&entity.RunID,
			&entity.EntityType,
			&entity.EntityMRN,
			&entityName,
			&entity.Status,
			&errorMessage,
			&entity.CreatedAt,
		)
		if err != nil {
			return nil, 0, fmt.Errorf("scanning run entity: %w", err)
		}

		if entityName.Valid {
			entity.EntityName = entityName.String
		}
		if errorMessage.Valid {
			entity.ErrorMessage = errorMessage.String
		}

		entities = append(entities, &entity)
	}

	return entities, total, nil
}

func (r *PostgresRepository) scanSingleRun(ctx context.Context, query string, args ...interface{}) (*plugin.Run, error) {
	row := r.db.QueryRow(ctx, query, args...)
	return r.scanRun(ctx, row)
}

func (r *PostgresRepository) scanMultipleRuns(ctx context.Context, query string, args ...interface{}) ([]*plugin.Run, error) {
	rows, err := r.db.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("querying runs: %w", err)
	}
	defer rows.Close()

	runs := []*plugin.Run{}
	for rows.Next() {
		run, err := r.scanRun(ctx, rows)
		if err != nil {
			return nil, err
		}
		runs = append(runs, run)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("reading runs: %w", err)
	}

	return runs, nil
}

func (r *PostgresRepository) scanRun(ctx context.Context, row pgx.Row) (*plugin.Run, error) {
	var run plugin.Run
	var completedAt sql.NullTime
	var errorMessage sql.NullString
	var configJSON, summaryJSON []byte

	err := row.Scan(
		&run.ID, &run.PipelineName, &run.SourceName, &run.RunID,
		&run.Status, &run.StartedAt, &completedAt, &errorMessage,
		&configJSON, &summaryJSON, &run.CreatedBy, &run.Owner,
	)

	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, fmt.Errorf("scanning run: %w", err)
	}

	if completedAt.Valid {
		run.CompletedAt = &completedAt.Time
	}

	if errorMessage.Valid {
		run.ErrorMessage = errorMessage.String
	}

	if len(configJSON) > 0 {
		if err := json.Unmarshal(configJSON, &run.Config); err != nil {
			log.Warn().Err(err).Msg("Failed to unmarshal run config")
			run.Config = make(plugin.RawPluginConfig)
		}
		// Runs started before secrets were masked on write still hold them in plaintext.
		run.Config = maskedConfig(run.SourceName, run.Config)
	}

	if len(summaryJSON) > 0 {
		var summary plugin.RunSummary
		if err := json.Unmarshal(summaryJSON, &summary); err != nil {
			log.Warn().Err(err).Msg("Failed to unmarshal run summary")
		} else {
			run.Summary = &summary
		}
	}

	return &run, nil
}

func (r *PostgresRepository) ListWithFilters(ctx context.Context, pipelines, statuses []string, limit, offset int) ([]*plugin.Run, int, []string, error) {
	baseWhere := "WHERE 1=1"
	var args []interface{}

	filters := []string{}

	if len(pipelines) > 0 {
		placeholders := make([]string, len(pipelines))
		for i, pipeline := range pipelines {
			placeholders[i] = fmt.Sprintf("$%d", len(args)+1)
			args = append(args, pipeline)
		}
		filters = append(filters, fmt.Sprintf("pipeline_name IN (%s)", strings.Join(placeholders, ",")))
	}

	if len(statuses) > 0 {
		placeholders := make([]string, len(statuses))
		for i, status := range statuses {
			placeholders[i] = fmt.Sprintf("$%d", len(args)+1)
			args = append(args, status)
		}
		filters = append(filters, fmt.Sprintf("status IN (%s)", strings.Join(placeholders, ",")))
	}

	whereClause := baseWhere
	if len(filters) > 0 {
		whereClause += " AND " + strings.Join(filters, " AND ")
	}

	countQuery := "SELECT COUNT(*) FROM runs " + whereClause
	var total int
	err := r.db.QueryRow(ctx, countQuery, args...).Scan(&total)
	if err != nil {
		return nil, 0, nil, fmt.Errorf("counting runs: %w", err)
	}

	query := `SELECT id, pipeline_name, source_name, run_id, status, started_at,
		       completed_at, error_message, config, summary, created_by, owner
		FROM runs ` + whereClause +
		fmt.Sprintf(" ORDER BY started_at DESC LIMIT $%d OFFSET $%d", len(args)+1, len(args)+2)

	args = append(args, limit, offset)

	runs, err := r.scanMultipleRuns(ctx, query, args...)
	if err != nil {
		return nil, 0, nil, fmt.Errorf("scanning runs: %w", err)
	}

	availablePipelines, err := r.GetPipelines(ctx)
	if err != nil {
		return nil, 0, nil, fmt.Errorf("getting pipelines: %w", err)
	}

	return runs, total, availablePipelines, nil
}

func (r *PostgresRepository) GetPipelines(ctx context.Context) ([]string, error) {
	query := `
		SELECT DISTINCT pipeline_name 
		FROM runs 
		WHERE pipeline_name IS NOT NULL AND pipeline_name != ''
		ORDER BY pipeline_name`

	rows, err := r.db.Query(ctx, query)
	if err != nil {
		return nil, fmt.Errorf("querying pipelines: %w", err)
	}
	defer rows.Close()

	pipelines := []string{}
	for rows.Next() {
		var pipeline string
		if err := rows.Scan(&pipeline); err != nil {
			return nil, fmt.Errorf("scanning pipeline: %w", err)
		}
		pipelines = append(pipelines, pipeline)
	}

	return pipelines, nil
}

func (r *PostgresRepository) DeleteCheckpoints(ctx context.Context, pipelineName, sourceName string) error {
	query := `
		DELETE FROM run_checkpoints 
		WHERE run_id IN (
			SELECT id FROM runs 
			WHERE pipeline_name = $1 AND source_name = $2
		)`

	_, err := r.db.Exec(ctx, query, pipelineName, sourceName)
	if err != nil {
		return fmt.Errorf("deleting checkpoints: %w", err)
	}

	return nil
}
