package glossary

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

// ManualWriter is the writer a person's create or edit in Marmot is recorded under. A term with it is never removed by a run, the way an asset a person edited outlives the pipelines that found it.
const ManualWriter = "ui"

// AddWriter records writer as describing each term. Recording it again is a no-op.
func (r *PostgresRepository) AddWriter(ctx context.Context, writer string, termIDs []string) error {
	if len(termIDs) == 0 {
		return nil
	}
	start := time.Now()
	_, err := r.db.Exec(ctx, `
		INSERT INTO glossary_term_writers (term_id, writer)
		SELECT id, $1 FROM unnest($2::uuid[]) AS id
		ON CONFLICT DO NOTHING`, writer, termIDs)
	r.recorder.RecordDBQuery(ctx, "glossary_add_writer", time.Since(start), err == nil)
	if err != nil {
		return fmt.Errorf("recording glossary term writer: %w", err)
	}
	return nil
}

// DeleteWriter removes writer from a term and returns how many writers the term still has.
func (r *PostgresRepository) DeleteWriter(ctx context.Context, termID, writer string) (int, error) {
	start := time.Now()
	var left int
	err := r.db.QueryRow(ctx, `
		WITH gone AS (DELETE FROM glossary_term_writers WHERE term_id = $1 AND writer = $2)
		SELECT COUNT(*) FROM glossary_term_writers WHERE term_id = $1 AND writer <> $2`, termID, writer).Scan(&left)
	r.recorder.RecordDBQuery(ctx, "glossary_delete_writer", time.Since(start), err == nil)
	if err != nil {
		return 0, fmt.Errorf("withdrawing glossary term writer: %w", err)
	}
	return left, nil
}

// loadWriters fills in who describes each of terms.
func (r *PostgresRepository) loadWriters(ctx context.Context, terms []*GlossaryTerm) error {
	byID := make(map[string]*GlossaryTerm, len(terms))
	ids := make([]string, len(terms))
	for i, t := range terms {
		byID[t.ID], ids[i] = t, t.ID
	}
	rows, err := r.db.Query(ctx, `SELECT term_id::text, writer FROM glossary_term_writers WHERE term_id = ANY($1::uuid[]) ORDER BY writer`, ids)
	if err != nil {
		return fmt.Errorf("reading who describes glossary terms: %w", err)
	}
	var id, writer string
	if _, err := pgx.ForEachRow(rows, []any{&id, &writer}, func() error {
		byID[id].Writers = append(byID[id].Writers, writer)
		return nil
	}); err != nil {
		return fmt.Errorf("reading who describes glossary terms: %w", err)
	}
	return nil
}

// TermsByWriter returns the live terms writer describes, each with the matching writers; a trailing * matches a writer prefix.
func (r *PostgresRepository) TermsByWriter(ctx context.Context, writer string) (map[string][]string, error) {
	start := time.Now()
	q := `SELECT w.term_id::text, w.writer FROM glossary_term_writers w
		JOIN glossary_terms t ON t.id = w.term_id AND t.deleted_at IS NULL
		WHERE w.writer = $1`
	arg := writer
	if prefix, ok := strings.CutSuffix(writer, "*"); ok {
		q = `SELECT w.term_id::text, w.writer FROM glossary_term_writers w
		JOIN glossary_terms t ON t.id = w.term_id AND t.deleted_at IS NULL
		WHERE starts_with(w.writer, $1)`
		arg = prefix
	}
	rows, err := r.db.Query(ctx, q, arg)
	if err != nil {
		r.recorder.RecordDBQuery(ctx, "glossary_terms_by_writer", time.Since(start), false)
		return nil, fmt.Errorf("listing glossary terms by writer: %w", err)
	}
	type pair struct {
		TermID string
		Writer string
	}
	pairs, err := pgx.CollectRows(rows, pgx.RowToStructByPos[pair])
	r.recorder.RecordDBQuery(ctx, "glossary_terms_by_writer", time.Since(start), err == nil)
	if err != nil {
		return nil, fmt.Errorf("listing glossary terms by writer: %w", err)
	}
	out := make(map[string][]string, len(pairs))
	for _, p := range pairs {
		out[p.TermID] = append(out[p.TermID], p.Writer)
	}
	return out, nil
}

// RecordWriter records writer as describing each term, so a later run that stops sending one can withdraw it.
func (s *service) RecordWriter(ctx context.Context, writer string, termIDs []string) error {
	return s.repo.AddWriter(ctx, writer, termIDs)
}

// TermsByWriter returns the live terms writer describes, each with the matching writers; a trailing * matches a writer prefix.
func (s *service) TermsByWriter(ctx context.Context, writer string) (map[string][]string, error) {
	return s.repo.TermsByWriter(ctx, writer)
}

// Withdraw removes writer from a term and deletes the term when nobody describes it any more, as an asset goes when its last contribution is withdrawn. It reports whether the term was deleted. A term a person made or edited is kept: such a term has ManualWriter, or, if it predates writers being recorded, an author or an owner, which only people set.
func (s *service) Withdraw(ctx context.Context, termID, writer string) (bool, error) {
	left, err := s.repo.DeleteWriter(ctx, termID, writer)
	if err != nil {
		return false, err
	}
	if left > 0 {
		return false, nil
	}
	term, err := s.load(ctx, termID)
	if errors.Is(err, ErrTermNotFound) || errors.Is(err, ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if term.CreatedBy != nil || len(term.Owners) > 0 {
		return false, nil
	}
	if err := s.Delete(ctx, termID); err != nil {
		if errors.Is(err, ErrTermNotFound) {
			return false, nil
		}
		return false, err
	}
	return true, nil
}
