package asset

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/marmotdata/plugin-sdk/mrn"
)

// protectedTag is put on an asset made by hand under the MRN of one whose marks kept it from a model. It says that and nothing else, as whoever makes it may not have been able to see the other.
const protectedTag = "sensitive"

// Protects says what people wrote that keeps an asset from a model: a tag, a term or a description, and what they noted of a column.
type Protects struct {
	Label, ColumnNote func(string) bool
}

// WithProtects sets how what people wrote is judged. Without it any of it protects.
func WithProtects(p Protects) ServiceOption {
	return func(s *service) { s.protects = p }
}

func (p Protects) label(said string) bool { return said != "" && (p.Label == nil || p.Label(said)) }
func (p Protects) column(said string) bool {
	return said != "" && (p.ColumnNote == nil || p.ColumnNote(said))
}

type protectedColumn struct{ schema, path string }

// protection reads what of the assets put away that had one of the MRNs, now or before, protects them: the columns, and whether something else does.
func protection(ctx context.Context, tx pgx.Tx, mrns []string, by Protects) (columns []protectedColumn, whole bool, err error) {
	rows, err := tx.Query(ctx, foundAway+`
		SELECT w.table_name, w.kept, COALESCE(g.name, '') FROM removed_rows w LEFT JOIN glossary_terms g ON g.id::text = w.kept->>'glossary_term_id'
		WHERE w.asset_id IN (SELECT asset_id FROM removed_rows JOIN found USING (id)) AND w.table_name IN ('`+describedRow+`', 'asset_contributions', 'asset_terms', 'asset_field_annotations', 'asset_field_terms')`, mrns)
	if err != nil {
		return nil, false, err
	}
	var table, term string
	var raw []byte
	_, err = pgx.ForEachRow(rows, []any{&table, &raw, &term}, func() error {
		var kept struct {
			UserDescription string `json:"user_description"`
			Fields          struct {
				Tags []string `json:"tags"`
			} `json:"fields"`
			Schema      string `json:"schema_name"`
			Path        string `json:"field_path"`
			PII         bool   `json:"pii"`
			Description string `json:"description"`
		}
		if err := json.Unmarshal(raw, &kept); err != nil {
			return err
		}
		switch table {
		case "asset_field_annotations", "asset_field_terms":
			c := protectedColumn{kept.Schema, kept.Path}
			if (kept.PII || by.label(term) || by.column(kept.Description)) && !slices.Contains(columns, c) {
				columns = append(columns, c)
			}
		default:
			whole = whole || by.label(term) || by.label(kept.UserDescription) || slices.ContainsFunc(kept.Fields.Tags, by.label)
		}
		return nil
	})
	return columns, whole, err
}

// hasColumn reports whether the asset itself lists a column. An older mark names no schema.
func (a *Asset) hasColumn(c protectedColumn) bool {
	for key, raw := range a.Schema {
		if (c.schema == "" || c.schema == key) && FieldsOf(key, raw).Has(c.path) {
			return true
		}
	}
	return false
}

// createProtected creates an asset together with what protected one that had its MRN and is put away. The marks are looked for once the asset is in, as a removal that was under way is over by then.
func (r *PostgresRepository) createProtected(ctx context.Context, a *Asset, by Protects) error {
	mrns := []string{*a.MRN}
	if m, err := mrn.ParseMRN(*a.MRN); err == nil && m.Zone != "" {
		mrns = append(mrns, m.WithZone("").String())
	}
	tags := a.Tags
	err := pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
		if err := (&PostgresRepository{db: tx, recorder: r.recorder}).Create(ctx, a); err != nil {
			return err
		}
		columns, whole, err := protection(ctx, tx, mrns, by)
		if err != nil {
			return fmt.Errorf("looking for marks: %w", err)
		}
		for _, c := range columns {
			// A column the asset doesn't have would be news of the other one.
			if !a.hasColumn(c) {
				whole = true
				continue
			}
			if _, err := tx.Exec(ctx, `INSERT INTO asset_field_annotations (asset_id, schema_name, field_path, pii) VALUES ($1, $2, $3, true) ON CONFLICT DO NOTHING`, a.ID, c.schema, c.path); err != nil {
				return fmt.Errorf("marking a column: %w", err)
			}
		}
		if !whole || slices.Contains(a.Tags, protectedTag) {
			return nil
		}
		a.Tags = append(slices.Clone(a.Tags), protectedTag)
		if _, err := tx.Exec(ctx, `WITH said AS (INSERT INTO asset_contributions (asset_id, writer, role, fields) VALUES ($1, '`+uiWriter+`', '`+RoleManual+`', jsonb_build_object('tags', ARRAY['`+protectedTag+`'])))
			UPDATE assets SET tags = $2 WHERE id = $1`, a.ID, a.Tags); err != nil {
			return fmt.Errorf("marking the asset: %w", err)
		}
		return nil
	})
	if err != nil {
		a.Tags = tags
	}
	return err
}
