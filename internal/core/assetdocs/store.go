package assetdocs

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	ErrNotFound = errors.New("asset not found")
	ErrConflict = errors.New("asset already exists")
)

type Repository interface {
	GetDocumentation(ctx context.Context, mrn string) ([]Documentation, error)
	CreateDocumentation(ctx context.Context, doc Documentation) error
	CreateGlobalDocumentation(ctx context.Context, doc GlobalDocumentation) error
	GetGlobalDocumentation(ctx context.Context, source string) (string, error)
	ConfirmDocumentation(ctx context.Context, mrn, source, content string, open bool) error
	CloseDocumentation(ctx context.Context, mrn, source string) error
	DeleteDocumentation(ctx context.Context, mrn, source string) (bool, error)
}

type PostgresRepository struct {
	db *pgxpool.Pool
}

func NewPostgresRepository(db *pgxpool.Pool) Repository {
	return &PostgresRepository{db: db}
}

func (r *PostgresRepository) GetDocumentation(ctx context.Context, mrn string) ([]Documentation, error) {
	// A run records every document it finds, and stores only those that changed
	query := `
        SELECT d.id, d.mrn, d.content, d.source, d.global_docs, d.created_at, d.updated_at, COALESCE(d.open_as_of = d.updated_at, false),
               CASE WHEN document_plugin(d.source) <> '' THEN GREATEST(d.updated_at, (
                   SELECT c.created_at FROM runs r
                   JOIN run_checkpoints c ON c.run_id = r.id AND c.entity_type = 'documentation'
                       AND c.entity_mrn = 'documentation:' || split_part(d.source, '|', 2) || ':' || d.mrn
                       AND c.operation IN ('created', 'updated', 'unchanged')
                   WHERE r.pipeline_name = substring(d.source FROM '^run:([^|]*)/[^/|]+[|]')
                     AND r.source_name = replace(substring(d.source FROM '^run:[^|]*/([^/|]+)[|]'), ':', '/')
                   ORDER BY r.started_at DESC LIMIT 1)) END
        FROM documentation d
        WHERE d.mrn = $1
        ORDER BY d.created_at DESC`

	rows, err := r.db.Query(ctx, query, mrn)
	if err != nil {
		return nil, fmt.Errorf("querying documentation: %w", err)
	}
	defer rows.Close()

	docs := []Documentation{}
	for rows.Next() {
		var doc Documentation
		var readAt *time.Time
		err := rows.Scan(
			&doc.ID,
			&doc.MRN,
			&doc.Content,
			&doc.Source,
			&doc.GlobalDocs,
			&doc.CreatedAt,
			&doc.UpdatedAt,
			&doc.MarkedOpen,
			&readAt,
		)
		if err != nil {
			return nil, fmt.Errorf("scanning documentation: %w", err)
		}
		if readAt != nil {
			doc.ReadAt = *readAt
		}
		docs = append(docs, doc)
	}

	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterating documentation rows: %w", err)
	}

	return docs, nil
}

func (r *PostgresRepository) CreateDocumentation(ctx context.Context, doc Documentation) error {
	query := `
        INSERT INTO documentation (mrn, content, source, global_docs, created_at, updated_at, open_as_of)
        VALUES ($1, $2, $3, $4, $5, $5, CASE WHEN $6 THEN $5::timestamptz END)
        ON CONFLICT (mrn, source) 
        DO UPDATE SET 
            content = EXCLUDED.content,
            global_docs = EXCLUDED.global_docs,
            updated_at = EXCLUDED.updated_at,
            open_as_of = EXCLUDED.open_as_of`

	_, err := r.db.Exec(ctx, query,
		doc.MRN,
		doc.Content,
		doc.Source,
		doc.GlobalDocs,
		time.Now(),
		doc.MarkedOpen && mayMark(doc.Source),
	)

	if err != nil {
		return fmt.Errorf("creating documentation: %w", err)
	}
	return nil
}

// ConfirmDocumentation stores a document when the asset has none from that source yet. One that is there is opened only if it says the same, as another owner's run may have written it, and a mark vouches for nothing but the text it came with. It is closed whatever it says, since both are the same page.
func (r *PostgresRepository) ConfirmDocumentation(ctx context.Context, mrn, source, content string, open bool) error {
	_, err := r.db.Exec(ctx, `
        INSERT INTO documentation (mrn, content, source, created_at, updated_at, open_as_of)
        VALUES ($1, $2, $3, $4, $4, CASE WHEN $5 THEN $4::timestamptz END)
        ON CONFLICT (mrn, source) DO UPDATE SET open_as_of = CASE WHEN $5 THEN documentation.updated_at END
        WHERE (documentation.content = EXCLUDED.content OR NOT $5)
          AND COALESCE(documentation.open_as_of = documentation.updated_at, false) <> $5`,
		mrn, content, source, time.Now(), open && mayMark(source))
	if err != nil {
		return fmt.Errorf("confirming documentation: %w", err)
	}
	return nil
}

// CloseDocumentation takes back that everybody may see a document.
func (r *PostgresRepository) CloseDocumentation(ctx context.Context, mrn, source string) error {
	if _, err := r.db.Exec(ctx, `UPDATE documentation SET open_as_of = NULL WHERE mrn = marmot_canonical_asset_mrn($1) AND source = $2 AND open_as_of IS NOT NULL`, mrn, source); err != nil {
		return fmt.Errorf("closing documentation: %w", err)
	}
	return nil
}

// DeleteDocumentation deletes an asset's document from one source and reports whether there was one.
func (r *PostgresRepository) DeleteDocumentation(ctx context.Context, mrn, source string) (bool, error) {
	tag, err := r.db.Exec(ctx, `DELETE FROM documentation WHERE mrn = marmot_canonical_asset_mrn($1) AND source = $2`, mrn, source)
	if err != nil {
		return false, fmt.Errorf("deleting documentation: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

func (r *PostgresRepository) CreateGlobalDocumentation(ctx context.Context, doc GlobalDocumentation) error {
	query := `
        INSERT INTO global_documentation (content, source, created_at, updated_at)
        VALUES ($1, $2, $3, $3)
        ON CONFLICT (source) 
        DO UPDATE SET 
            content = EXCLUDED.content,
            updated_at = EXCLUDED.updated_at`

	_, err := r.db.Exec(ctx, query,
		doc.Content,
		doc.Source,
		time.Now(),
	)

	if err != nil {
		return fmt.Errorf("creating global documentation: %w", err)
	}
	return nil
}

func (r *PostgresRepository) GetGlobalDocumentation(ctx context.Context, source string) (string, error) {
	var content string
	err := r.db.QueryRow(ctx,
		`SELECT content FROM global_documentation WHERE source = $1`,
		source,
	).Scan(&content)

	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return "", ErrNotFound
		}
		return "", fmt.Errorf("getting global documentation: %w", err)
	}

	return content, nil
}
