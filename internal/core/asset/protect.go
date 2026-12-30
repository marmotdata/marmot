package asset

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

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

// reason is one thing people wrote on an asset that is put away, as a digest, so that no text of it is held twice.
type reason struct{ of, said string }

type protectedColumn struct {
	schema, path string
	why          []reason
}

// written is a row that is put away and may protect.
type written struct {
	of, table, term string
	kept            struct {
		UserDescription string `json:"user_description"`
		Fields          struct {
			Tags []string `json:"tags"`
		} `json:"fields"`
		TermID      string `json:"glossary_term_id"`
		Schema      string `json:"schema_name"`
		Path        string `json:"field_path"`
		PII         bool   `json:"pii"`
		Description string `json:"description"`
		CreatedAt   string `json:"created_at"`
		UpdatedAt   string `json:"updated_at"`
	}
}

func (w written) reason(what ...string) reason {
	sum := sha256.Sum256([]byte(w.table + "\x00" + strings.Join(what, "\x00")))
	return reason{w.of, hex.EncodeToString(sum[:])}
}

// reasons gives one for each tag, and otherwise one for the row. A term or a column marked once more is another one.
func (w written) reasons() []reason {
	k := w.kept
	switch w.table {
	case "asset_contributions":
		out := make([]reason, len(k.Fields.Tags))
		for i, tag := range k.Fields.Tags {
			out[i] = w.reason(tag)
		}
		return out
	case describedRow:
		return []reason{w.reason(k.UserDescription)}
	}
	return []reason{w.reason(k.TermID, k.Schema, k.Path, strconv.FormatBool(k.PII), k.Description, k.CreatedAt, k.UpdatedAt)}
}

// writtenOn reads what is put away of the assets and may protect.
func (r *PostgresRepository) writtenOn(ctx context.Context, ids []string) ([]written, error) {
	rows, err := r.db.Query(ctx, `
		SELECT w.asset_id, w.table_name, w.kept, COALESCE(g.name, '') FROM removed_rows w LEFT JOIN glossary_terms g ON g.id = (w.kept->>'glossary_term_id')::uuid
		WHERE w.asset_id = ANY($1) AND w.table_name IN ('`+describedRow+`', 'asset_contributions', 'asset_terms', 'asset_field_annotations', 'asset_field_terms')`, ids)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (written, error) {
		var w written
		var raw []byte
		if err := row.Scan(&w.of, &w.table, &raw, &w.term); err != nil {
			return w, err
		}
		err := json.Unmarshal(raw, &w.kept)
		return w, err
	})
}

// marksOf reads why Marmot put protectedTag on the assets, by asset, and what of that and of what is put away of them a person has settled by taking the tag off an asset with the first of the MRNs. It was settled for another of them only if that is the last one the item it was written on had, as an item may have a former name of another, or be the same in another zone.
func (r *PostgresRepository) marksOf(ctx context.Context, ids, mrns []string) (why map[string][]reason, settled map[reason]bool, err error) {
	rows, err := r.db.Query(ctx, `SELECT COALESCE(m.asset_id, ''), m.of_id, m.said FROM removed_marks m
		WHERE m.asset_id = ANY($1) OR m.asset_id IS NULL AND (m.of_id = ANY($1) OR m.of_id IN (SELECT of_id FROM removed_marks WHERE asset_id = ANY($1)))
			AND (m.mrn = ($2::text[])[1] OR m.mrn = ANY($2) AND EXISTS (SELECT 1 FROM removed_rows r WHERE r.asset_id = m.of_id AND r.table_name = '`+recordRow+`' AND r.kept->>'mrn' = m.mrn))`, ids, mrns)
	if err != nil {
		return nil, nil, err
	}
	why, settled = map[string][]reason{}, map[reason]bool{}
	var id string
	var one reason
	_, err = pgx.ForEachRow(rows, []any{&id, &one.of, &one.said}, func() error {
		if id == "" {
			settled[one] = true
		} else {
			why[id] = append(why[id], one)
		}
		return nil
	})
	return why, settled, err
}

// protection reads what protects the assets put away that had one of the MRNs, now or before: the columns, and what else does. Of several that had the same one last it is the latest, which had got what protected the others. Of those in marked, whose marks the asset has, only what the words say counts. What a person has settled protects nothing but a column by its own mark.
func (r *PostgresRepository) protection(ctx context.Context, mrns, marked []string) (columns []protectedColumn, whole []reason, err error) {
	latest, err := r.strings(ctx, foundAway+` SELECT DISTINCT ON (mrn) asset_id FROM found ORDER BY mrn, id DESC`, mrns)
	if err != nil {
		return nil, nil, err
	}
	ids := slices.Concat(latest, marked)
	if len(ids) == 0 {
		return nil, nil, nil
	}
	tagged, settled, err := r.marksOf(ctx, ids, mrns)
	if err != nil {
		return nil, nil, err
	}
	asked := slices.Clone(ids)
	for _, why := range tagged {
		for _, one := range why {
			asked = append(asked, one.of)
		}
	}
	rows, err := r.writtenOn(ctx, asked)
	if err != nil {
		return nil, nil, err
	}
	away := map[reason]bool{}
	for _, w := range rows {
		for _, one := range w.reasons() {
			away[one] = true
		}
	}
	// A tag Marmot put on stands for what it was put on for, as long as that is put away.
	stands := func(id string, itself reason) []reason {
		open := slices.DeleteFunc(slices.Clone(tagged[id]), func(one reason) bool { return settled[one] })
		if there := slices.DeleteFunc(slices.Clone(open), func(one reason) bool { return !away[one] }); len(open) == 0 || len(there) > 0 {
			return there
		}
		return []reason{itself}
	}
	by := r.protects
	for _, w := range rows {
		if !slices.Contains(ids, w.of) {
			continue
		}
		has, why := slices.Contains(marked, w.of), w.reasons()
		switch w.table {
		case "asset_field_annotations", "asset_field_terms":
			if (has || !w.kept.PII && !by.label(w.term)) && !by.column(w.kept.Description) {
				continue
			}
			i := slices.IndexFunc(columns, func(c protectedColumn) bool { return c.schema == w.kept.Schema && c.path == w.kept.Path })
			if i < 0 {
				i, columns = len(columns), append(columns, protectedColumn{schema: w.kept.Schema, path: w.kept.Path})
			}
			columns[i].why = append(columns[i].why, why...)
		case "asset_contributions":
			for i, tag := range w.kept.Fields.Tags {
				if tag == protectedTag && len(tagged[w.of]) > 0 {
					whole = append(whole, stands(w.of, why[i])...)
				} else if !has && by.label(tag) {
					whole = append(whole, why[i])
				}
			}
		default:
			if by.label(w.kept.UserDescription) || !has && by.label(w.term) {
				whole = append(whole, why...)
			}
		}
	}
	// Whoever took the tag off without settling it, such as an agent, leaves what it was put on for.
	for _, id := range ids {
		for _, one := range tagged[id] {
			if away[one] {
				whole = append(whole, one)
			}
		}
	}
	open := func(one reason) bool { return settled[one] }
	for i := range columns {
		columns[i].why = slices.DeleteFunc(columns[i].why, open)
	}
	return columns, slices.DeleteFunc(whole, open), nil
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

// withoutZones gives the MRNs and each of them without its zone.
func withoutZones(first string, more ...string) []string {
	mrns := append([]string{first}, more...)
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
	return mrns
}

// noteMarks remembers why protectedTag was put on an asset or, without one, that a person has settled it for an MRN.
func (r *PostgresRepository) noteMarks(ctx context.Context, asset, settledFor *string, why []reason) error {
	of, said := make([]string, len(why)), make([]string, len(why))
	for i, one := range why {
		of[i], said[i] = one.of, one.said
	}
	if _, err := r.db.Exec(ctx, `INSERT INTO removed_marks (asset_id, of_id, said, mrn) SELECT DISTINCT $1::text, w.of_id, w.said, $4::text FROM unnest($2::text[], $3::text[]) w(of_id, said)
		WHERE NOT EXISTS (SELECT 1 FROM removed_marks m WHERE m.of_id = w.of_id AND m.said = w.said AND m.asset_id IS NOT DISTINCT FROM $1::text AND m.mrn IS NOT DISTINCT FROM $4::text)`, asset, of, said, settledFor); err != nil {
		return fmt.Errorf("noting why the asset is marked: %w", err)
	}
	return nil
}

// Unprotect forgets why Marmot put protectedTag on an asset whose tag a person took off, and what it was put on for doesn't put it on that item again. It does on another, such as one that had the name before or that is in another zone. Words that aren't put away any more are not settled: whoever took the tag off beside them saw that they protect the asset.
func (r *PostgresRepository) Unprotect(ctx context.Context, assetID string) error {
	if err := r.settle(ctx, assetID); err != nil {
		return fmt.Errorf("settling what marked the asset: %w", err)
	}
	if _, err := r.db.Exec(ctx, `DELETE FROM removed_marks WHERE asset_id = $1`, assetID); err != nil {
		return fmt.Errorf("forgetting why the asset was marked: %w", err)
	}
	return nil
}

func (r *PostgresRepository) settle(ctx context.Context, assetID string) error {
	tagged, _, err := r.marksOf(ctx, []string{assetID}, nil)
	if err != nil {
		return err
	}
	var of []string
	for _, one := range tagged[assetID] {
		of = append(of, one.of)
	}
	if len(of) == 0 {
		return nil
	}
	rows, err := r.writtenOn(ctx, of)
	if err != nil {
		return err
	}
	var settled []reason
	for _, w := range rows {
		for _, one := range w.reasons() {
			if slices.Contains(tagged[assetID], one) {
				settled = append(settled, one)
			}
		}
	}
	names, err := r.strings(ctx, `SELECT mrn FROM assets WHERE id = $1`, assetID)
	if err != nil || len(names) == 0 {
		return err
	}
	if err := r.noteMarks(ctx, nil, &names[0], settled); err != nil {
		return err
	}
	// The tag also waits with others that had the MRN last and got it for the same.
	_, err = r.db.Exec(ctx, `
		WITH stale AS (SELECT m.asset_id FROM removed_marks m WHERE m.asset_id IN (SELECT asset_id FROM removed_rows WHERE table_name = '`+recordRow+`' AND kept->>'mrn' = $1) GROUP BY m.asset_id
			HAVING bool_and(EXISTS (SELECT 1 FROM removed_marks s WHERE s.asset_id IS NULL AND s.mrn = $1 AND s.of_id = m.of_id AND s.said = m.said))
				OR EXISTS (SELECT 1 FROM removed_marks s WHERE s.asset_id IS NULL AND s.mrn = $1 AND s.of_id = m.asset_id AND s.said = $2)),
		forgotten AS (DELETE FROM removed_marks WHERE asset_id IN (SELECT asset_id FROM stale))
		UPDATE removed_rows SET kept = jsonb_set(kept, '{fields,tags}', (kept->'fields'->'tags') - '`+protectedTag+`')
		WHERE asset_id IN (SELECT asset_id FROM stale) AND table_name = 'asset_contributions' AND kept->>'writer' = '`+uiWriter+`' AND jsonb_typeof(kept->'fields'->'tags') = 'array'`,
		names[0], written{table: "asset_contributions"}.reason(protectedTag).said)
	return err
}

// ProtectedByEarlier lists those of the assets that Marmot put protectedTag on for what people wrote on an earlier one.
func (r *PostgresRepository) ProtectedByEarlier(ctx context.Context, ids []string) ([]string, error) {
	marked, err := r.strings(ctx, `SELECT DISTINCT m.asset_id FROM removed_marks m JOIN assets a ON a.id = m.asset_id WHERE m.asset_id = ANY($1) AND '`+protectedTag+`' = ANY(a.tags)`, ids)
	if err != nil {
		return nil, fmt.Errorf("reading why assets are marked: %w", err)
	}
	return marked, nil
}

// ProtectedByEarlier lists those of the assets that Marmot tagged as sensitive for what people wrote on an earlier one.
func (s *service) ProtectedByEarlier(ctx context.Context, ids ...string) ([]string, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	return s.repo.ProtectedByEarlier(ctx, ids)
}

// protect puts on an asset, which was just stored under its MRN, what protected those put away that had it. Every way an asset gets an MRN comes through here, in the transaction that gives it. The marks are looked for once the asset is stored, as a removal that was under way is over by then. marked are those whose marks it has already.
func (r *PostgresRepository) protect(ctx context.Context, a *Asset, marked ...string) error {
	columns, whole, err := r.protection(ctx, withoutZones(*a.MRN, a.PreviousMRNs...), append([]string{}, marked...))
	if err != nil {
		return fmt.Errorf("looking for marks: %w", err)
	}
	for _, c := range columns {
		// A column the asset doesn't have would be news of the other one.
		if !a.hasColumn(c) {
			whole = append(whole, c.why...)
			continue
		}
		if _, err := r.db.Exec(ctx, `INSERT INTO asset_field_annotations (asset_id, schema_name, field_path, pii) VALUES ($1, $2, $3, true) ON CONFLICT (asset_id, schema_name, field_path) DO UPDATE SET pii = true`, a.ID, c.schema, c.path); err != nil {
			return fmt.Errorf("marking a column: %w", err)
		}
	}
	if len(whole) == 0 {
		return nil
	}
	if err := r.noteMarks(ctx, &a.ID, nil, whole); err != nil {
		return err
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
