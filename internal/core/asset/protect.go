package asset

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/marmotdata/plugin-sdk/mrn"
)

// protectedTag is put on an asset that gets the MRN of one whose marks kept it from a model, and not the words that said so. It says that and nothing else, as whoever has the asset now may not have been able to see the other.
const protectedTag = "sensitive"

// Protects says what people wrote that keeps an asset from a model: a tag, a term or a description, and what they noted of a column.
type Protects struct {
	Label, ColumnNote func(string) bool
}

// WithProtects sets how what people wrote is judged. Without it any of it protects.
func WithProtects(p Protects) RepositoryOption {
	return func(r *PostgresRepository) { r.protects = p }
}

func (p Protects) label(said string) bool { return said != "" && (p.Label == nil || p.Label(said)) }
func (p Protects) column(said string) bool {
	return said != "" && (p.ColumnNote == nil || p.ColumnNote(said))
}

type protectedColumn struct{ schema, path string }

// protection reads what protects the assets put away that had one of the MRNs, now or before: the columns, and whether something else does. Of several that had the same one last it is the latest, which had got what protected the others. Of those in marked, whose marks the asset has, only what the words say counts.
func (r *PostgresRepository) protection(ctx context.Context, mrns, marked []string) (columns []protectedColumn, whole bool, err error) {
	latest, err := r.strings(ctx, foundAway+` SELECT DISTINCT ON (mrn) asset_id FROM found ORDER BY mrn, id DESC`, mrns)
	if err != nil {
		return nil, false, err
	}
	ids := slices.Concat(latest, marked)
	if len(ids) == 0 {
		return nil, false, nil
	}
	rows, err := r.db.Query(ctx, `
		SELECT w.table_name, w.asset_id = ANY($2), w.kept, COALESCE(g.name, '') FROM removed_rows w LEFT JOIN glossary_terms g ON g.id = (w.kept->>'glossary_term_id')::uuid
		WHERE w.asset_id = ANY($1) AND w.table_name IN ('`+describedRow+`', 'asset_contributions', 'asset_terms', 'asset_field_annotations', 'asset_field_terms')`, ids, marked)
	if err != nil {
		return nil, false, err
	}
	var table, term string
	var has bool
	var raw []byte
	by := r.protects
	_, err = pgx.ForEachRow(rows, []any{&table, &has, &raw, &term}, func() error {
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
			if (!has && (kept.PII || by.label(term)) || by.column(kept.Description)) && !slices.Contains(columns, c) {
				columns = append(columns, c)
			}
		default:
			whole = whole || by.label(kept.UserDescription) || !has && (by.label(term) || slices.ContainsFunc(kept.Fields.Tags, by.label))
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

// protect puts on an asset, which was just stored under its MRN, what protected those put away that had it. Every way an asset gets an MRN comes through here, in the transaction that gives it. The marks are looked for once the asset is stored, as a removal that was under way is over by then. marked are those whose marks it has already.
func (r *PostgresRepository) protect(ctx context.Context, a *Asset, marked ...string) error {
	mrns := append([]string{*a.MRN}, a.PreviousMRNs...)
	for i, name := range mrns {
		c, err := CanonicalMRN(name)
		if err != nil {
			continue
		}
		mrns[i] = c
		if m, err := mrn.ParseMRN(c); err == nil && m.Zone != "" {
			mrns = append(mrns, m.WithZone("").String())
		}
	}
	columns, whole, err := r.protection(ctx, mrns, append([]string{}, marked...))
	if err != nil {
		return fmt.Errorf("looking for marks: %w", err)
	}
	for _, c := range columns {
		// A column the asset doesn't have would be news of the other one.
		if !a.hasColumn(c) {
			whole = true
			continue
		}
		if _, err := r.db.Exec(ctx, `INSERT INTO asset_field_annotations (asset_id, schema_name, field_path, pii) VALUES ($1, $2, $3, true) ON CONFLICT (asset_id, schema_name, field_path) DO UPDATE SET pii = true`, a.ID, c.schema, c.path); err != nil {
			return fmt.Errorf("marking a column: %w", err)
		}
	}
	if !whole {
		return nil
	}
	// Noted even if a source sends the same tag, as it may stop.
	tags := a.Tags
	if !slices.Contains(tags, protectedTag) {
		tags = append(slices.Clone(tags), protectedTag)
	}
	if _, err := r.db.Exec(ctx, `WITH said AS (INSERT INTO asset_contributions AS c (asset_id, writer, role, fields) VALUES ($1, '`+uiWriter+`', '`+RoleManual+`', jsonb_build_object('tags', ARRAY['`+protectedTag+`']))
			ON CONFLICT (asset_id, writer) DO UPDATE SET fields = c.fields || jsonb_build_object('tags', COALESCE(NULLIF(c.fields->'tags', 'null'), '[]') - '`+protectedTag+`' || (EXCLUDED.fields->'tags')))
		UPDATE assets SET tags = $2 WHERE id = $1`, a.ID, tags); err != nil {
		return fmt.Errorf("marking the asset: %w", err)
	}
	a.Tags = tags
	return nil
}
