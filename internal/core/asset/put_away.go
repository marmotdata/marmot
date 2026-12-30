package asset

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"
)

// What people wrote on an asset that a run removes is put away in removed_rows, each row in the statement that deletes it, and given back when the asset returns. These name what is no row of a kept table there.
const (
	// recordRow is the asset's row of removed_assets, which the release before this one clears by itself. An asset has words put away as long as it has one.
	recordRow = "removed_assets"
	// writerRow names a source that had sent the asset. Only those bring the words back, and any other the marks alone.
	writerRow = "writer"
	// freedRow says that an administrator lets any source bring them back.
	freedRow = "give_back"
	// describedRow is the description people wrote.
	describedRow = "assets"
)

// ErrNotPutAway is returned for an asset of which nothing is put away.
var ErrNotPutAway = errors.New("nothing is put away under this ID")

// keptTable is a table that holds what people wrote on assets.
type keptTable struct {
	name string
	// rows is, in SQL, which rows t belong to the asset $1.
	rows string
	// set is, in SQL, what a column gets on return other than what it had. There x is the row as it was, a the asset as it is now and t what was put away.
	set map[string]string
	// still is, in SQL, whether what the row x refers to is there by then.
	still string
	// first says, in SQL, which rows are the same, when the newest of them is joined with one that is there already as joined says.
	first, joined string
}

const (
	assetOfRow  = `a.id`
	authorOfRow = `(SELECT id FROM users WHERE id = x.created_by)`
	termOfRow   = `EXISTS (SELECT 1 FROM glossary_terms WHERE id = x.glossary_term_id)`
)

// keptTables are given back in this order and put away in the opposite one, as a row needs those it refers to.
var keptTables = []keptTable{
	{
		name: "asset_contributions", rows: `t.asset_id = $1`, set: map[string]string{"asset_id": assetOfRow},
		first: `a.id, x.writer`,
		joined: `(asset_id, writer) DO UPDATE SET fields = EXCLUDED.fields || jsonb_strip_nulls(asset_contributions.fields - 'metadata') || jsonb_build_object(
			'metadata', COALESCE(NULLIF(EXCLUDED.fields->'metadata', 'null'), '{}') || COALESCE(NULLIF(asset_contributions.fields->'metadata', 'null'), '{}'),
			'tags', (SELECT COALESCE(jsonb_agg(DISTINCT v), '[]') FROM jsonb_path_query(jsonb_build_array(asset_contributions.fields, EXCLUDED.fields), '$[*].tags[*]') v),
			'external_links', (SELECT COALESCE(jsonb_agg(DISTINCT v), '[]') FROM jsonb_path_query(jsonb_build_array(asset_contributions.fields, EXCLUDED.fields), '$[*].external_links[*]') v))
			WHERE asset_contributions.role = 'manual'`,
	},
	{
		name: "asset_owners", rows: `t.asset_id = $1`, set: map[string]string{"asset_id": assetOfRow},
		still: `(EXISTS (SELECT 1 FROM users WHERE id = x.user_id) OR EXISTS (SELECT 1 FROM teams WHERE id = x.team_id))`,
	},
	{
		// A rule's own come back too, as the rule may take a while to run and a term can mark the asset as confidential.
		name: "asset_terms", rows: `t.asset_id = $1`, set: map[string]string{"asset_id": assetOfRow, "created_by": authorOfRow},
		still: termOfRow + ` AND (x.source NOT LIKE 'rule:%' OR EXISTS (SELECT 1 FROM asset_rules WHERE id::text = substring(x.source FROM 6)))`,
	},
	{
		name: "asset_field_annotations", rows: `t.asset_id = $1`, set: map[string]string{"asset_id": assetOfRow},
		first: `a.id, x.schema_name, x.field_path`,
		joined: `(asset_id, schema_name, field_path) DO UPDATE SET pii = asset_field_annotations.pii OR EXCLUDED.pii, certified = asset_field_annotations.certified OR EXCLUDED.certified, placed = asset_field_annotations.placed AND EXCLUDED.placed,
			description = CASE WHEN asset_field_annotations.description = EXCLUDED.description THEN EXCLUDED.description ELSE NULLIF(concat_ws(E'\n\n', NULLIF(asset_field_annotations.description, ''), EXCLUDED.description), '') END`,
	},
	{
		name: "asset_field_terms", rows: `t.asset_id = $1`, set: map[string]string{"asset_id": assetOfRow},
		still: termOfRow + ` AND EXISTS (SELECT 1 FROM asset_field_annotations f WHERE f.asset_id = a.id AND f.schema_name = x.schema_name AND f.field_path = x.field_path)`,
	},
	{
		name: "doc_pages", rows: `t.entity_type = 'asset' AND t.entity_id = (SELECT mrn FROM assets WHERE id = $1)`,
		set: map[string]string{
			"entity_id": `a.mrn`, "created_by": authorOfRow,
			"parent_id": `CASE WHEN x.parent_id::text IN (SELECT kept->>'id' FROM taken) OR EXISTS (SELECT 1 FROM doc_pages WHERE id = x.parent_id) THEN x.parent_id END`,
		},
	},
	{
		name: "doc_images", rows: `t.page_id IN (SELECT p.id FROM doc_pages p JOIN assets a ON a.mrn = p.entity_id WHERE p.entity_type = 'asset' AND a.id = $1)`,
		still: `EXISTS (SELECT 1 FROM doc_pages WHERE id = x.page_id)`,
	},
	{
		// A run's own go with what the run no longer sends. One that was sent anew meanwhile stands above the old one, so that neither is lost.
		name: "documentation", rows: `t.mrn = (SELECT mrn FROM assets WHERE id = $1) AND NOT starts_with(t.source, 'run:')`, set: map[string]string{"mrn": `a.mrn`},
		first:  `a.mrn, x.source`,
		joined: `(mrn, source) DO UPDATE SET content = documentation.content || E'\n\n' || EXCLUDED.content WHERE strpos(documentation.content, EXCLUDED.content) = 0`,
	},
	{
		// The rest is measured in the source, and measured again. That a table is not about people opens its rows, so these are never among the marks another source gets.
		name: "asset_facts", rows: `t.asset_id = $1 AND t.kind = 'refused'`, set: map[string]string{"asset_id": assetOfRow},
	},
	{
		name: "knowledge_links", rows: `t.target_id = $1`,
		set: map[string]string{
			"target_id": assetOfRow, "kind": `(SELECT kind FROM knowledge_entries WHERE asset_id = x.entry_id)`, "state_rank": `(SELECT state_rank FROM knowledge_entries WHERE asset_id = x.entry_id)`,
			"name_key": `(SELECT lower(COALESCE(name, '')) FROM assets WHERE id = x.entry_id)`, "seen": `CASE WHEN x.target_id = a.id THEN x.seen ELSE '{}' END`,
		},
		still: `x.entry_id <> a.id AND EXISTS (SELECT 1 FROM knowledge_entries WHERE asset_id = x.entry_id)`,
	},
}

// letGo are the other tables with a key to an asset or to a row that goes with one, and why nothing of them is put away.
var letGo = map[string]string{
	"agent_runs":               "what an agent did, which its own log holds",
	"agent_tool_calls":         "goes with agent_runs",
	"asset_identifiers":        "sent anew by the source",
	"asset_links":              "worked out from what sources send",
	"asset_partitions":         "worked out from lineage and tags",
	"asset_rule_memberships":   "worked out by the rules",
	"asset_schedules":          "which pipeline sends it, noted anew by its run",
	"asset_subscriptions":      "in the record",
	"asset_use":                "read anew from the source's own counters",
	"data_product_memberships": "in the record what a person put in, the rest by rules",
	"health_statements":        "what a source says is wrong now, read anew within a minute",
	"knowledge_checks":         "belongs to its entry, which stays, and is told again which asset it is about",
	"knowledge_entries":        "an asset that is an entry somebody confirmed stays",
	"knowledge_rules":          "belongs to an entry",
	"lineage_edges":            "what people drew is in removed_lineage, the rest is sent anew",
	"run_history":              "sent anew by the source",
	"source_clues":             "worked out from what the source sends",
	"tasks":                    "in the record",
}

// goneSentence starts the reason to look again at a fact about something a run removed. It never names that, as it may be closed to those who read the fact.
const goneSentence = "Something this is about was removed on "

// nameless takes a removed asset's name out of what stays in sight: the reason to look again at the facts about it, which the database would otherwise write with the name, and what checks found.
var nameless = []string{
	`UPDATE knowledge_entries k SET review_reason = '` + goneSentence + `' || to_char(NOW(), 'FMDD FMMonth YYYY') || '.'
		FROM knowledge_links l, assets a WHERE a.id = $1 AND l.target_id = a.id AND k.asset_id = l.entry_id AND k.kind = 'fact'
			AND (k.review_reason = '' AND k.state_rank IN (0, 4) OR EXISTS (SELECT 1 FROM unnest(ARRAY[a.name, a.mrn, l.seen->>'name']) n WHERE n <> '' AND strpos(k.review_reason, n) > 0))`,
	`UPDATE knowledge_checks c SET found = '', state = 'unknown', since = NULL FROM assets a WHERE a.id = $1 AND (c.asset_id = a.id OR c.found <> '' AND c.found IN (left(a.name, 200), left(a.mrn, 200)))`,
}

// sameSource is, in SQL, what a writer has in common with the runs of every scheduled pipeline of its name and plugin, as one that is set up again gets another ID. A name may hold any character, so only the last # counts, and no / comes after it, which stands before the plugin.
func sameSource(writer string) string {
	return `regexp_replace(` + writer + `, '^(run:.*#schedule:)[^#/]*$', '\1')`
}

// samePipeline is, in SQL, what a writer has in common with the runs of its scheduled pipeline and plugin under any name.
func samePipeline(writer string) string {
	return `substring(` + writer + ` FROM '^run:.*/([^#/]*#schedule:[^#/]+)$')`
}

// AsSchedule names, for PutAway and GiveBack, all that a scheduled pipeline is the same source as beside its own writer key: a pipeline of its name and plugin, and itself under another name. It is for the caller to know that a schedule runs it, as a key may be made to look like one's.
func AsSchedule(writer, scheduleID string) []string {
	source := strings.TrimSuffix(writer, scheduleID)
	return []string{source, source[strings.LastIndex(source, "/")+1:] + scheduleID}
}

// noteWriter remembers a source that had sent an asset, once.
const noteWriter = `INSERT INTO removed_rows (asset_id, table_name, kept) SELECT id, '` + writerRow + `', jsonb_build_object('writer', $2::text) FROM assets a
	WHERE id = $1 AND NOT EXISTS (SELECT 1 FROM removed_rows w WHERE w.asset_id = a.id AND w.table_name = '` + writerRow + `' AND w.kept->>'writer' = $2)`

// putAway moves what people wrote on an asset that is held and about to go. Its row of removed_assets is there by then.
func putAway(ctx context.Context, tx pgx.Tx, id, writer string) error {
	b := &pgx.Batch{}
	// As a merge does, since saving a document locks it and then its asset in the search index.
	b.Queue(`SELECT pg_advisory_xact_lock(document_lock(mrn)) FROM assets WHERE id = $1`, id)
	b.Queue(`SELECT 1 FROM documentation WHERE mrn = (SELECT mrn FROM assets WHERE id = $1) ORDER BY id FOR UPDATE`, id)
	// A picture that is being added waits for its page.
	b.Queue(`SELECT 1 FROM doc_pages WHERE entity_type = 'asset' AND entity_id = (SELECT mrn FROM assets WHERE id = $1) ORDER BY id FOR UPDATE`, id)
	for i := len(keptTables) - 1; i >= 0; i-- {
		k := keptTables[i]
		b.Queue(`WITH gone AS (DELETE FROM `+k.name+` t WHERE `+k.rows+` RETURNING t.*)
			INSERT INTO removed_rows (asset_id, table_name, kept) SELECT $1, '`+k.name+`', to_jsonb(gone) - 'search_text' FROM gone`, id)
	}
	b.Queue(`INSERT INTO removed_rows (asset_id, table_name, kept) SELECT asset_id, 'knowledge_checks', jsonb_build_object('id', id) FROM knowledge_checks WHERE asset_id = $1`, id)
	b.Queue(`INSERT INTO removed_rows (asset_id, table_name, kept) SELECT id, '`+describedRow+`', jsonb_build_object('user_description', user_description) FROM assets WHERE id = $1 AND user_description ~ '\S'`, id)
	b.Queue(`DELETE FROM removed_rows WHERE asset_id = $1 AND table_name IN ('`+recordRow+`', '`+freedRow+`')`, id)
	b.Queue(`INSERT INTO removed_rows (asset_id, table_name, kept) SELECT asset_id, '`+recordRow+`', to_jsonb(r) FROM removed_assets r WHERE asset_id = $1`, id)
	b.Queue(noteWriter, id, writer)
	if err := tx.SendBatch(ctx, b).Close(); err != nil {
		return fmt.Errorf("putting away what people wrote: %w", err)
	}
	return nil
}

// NoteWriter remembers a source that no longer sends an asset others still describe, as it may be the first to send it again once they stop too.
func (r *PostgresRepository) NoteWriter(ctx context.Context, assetID, writer string) error {
	if _, err := r.db.Exec(ctx, noteWriter, assetID, writer); err != nil {
		return fmt.Errorf("noting who had sent the asset: %w", err)
	}
	return nil
}

// hasRecord is, in SQL, whether what people wrote on the asset of that ID is put away.
func hasRecord(id string) string {
	return `EXISTS (SELECT 1 FROM removed_rows rec WHERE rec.asset_id = ` + id + ` AND rec.table_name = '` + recordRow + `')`
}

// lineageWriter sends OpenLineage events, which anything may mention an asset in.
const lineageWriter = "openlineage"

// mayTake is, in SQL, whether one of the writers in $2 may bring back what is put away in the record r. Any run may once an administrator said so, but no OpenLineage event.
var mayTake = `EXISTS (SELECT 1 FROM removed_rows w WHERE w.asset_id = r.asset_id AND (w.table_name = '` + freedRow + `' AND NOT '` + lineageWriter + `' = ALL($2::text[])
	OR w.table_name = '` + writerRow + `' AND (w.kept->>'writer' = ANY($2) OR ` + sameSource(`w.kept->>'writer'`) + ` = ANY($2) OR ` + samePipeline(`w.kept->>'writer'`) + ` = ANY($2))))`

// foundAway is, in SQL, the records of the assets put away that had one of the MRNs $1, now or before.
const foundAway = `
		WITH found AS (SELECT id, asset_id, kept->>'mrn' AS mrn FROM removed_rows WHERE table_name = '` + recordRow + `' AND kept->>'mrn' = ANY($1::text[])
			UNION SELECT id, asset_id, kept->>'mrn' FROM removed_rows WHERE table_name = '` + recordRow + `' AND kept->'old_mrns' ?| $1::text[])`

// ListPutAway lists the assets of which something is put away that had one of the MRNs, now or before, and says whether one of the writers brings back what people wrote on it or its marks alone. Of several that had the same MRN last it is the latest the writers may have.
func (r *PostgresRepository) ListPutAway(ctx context.Context, mrns, writers []string) ([]Removed, error) {
	if len(mrns) == 0 {
		return nil, nil
	}
	rows, err := r.db.Query(ctx, foundAway+`
		SELECT DISTINCT ON (r.kept->>'mrn') r.asset_id, r.kept->>'mrn', ARRAY(SELECT jsonb_array_elements_text(r.kept->'old_mrns')), COALESCE(r.kept->>'writer', ''), (r.kept->>'created_at')::timestamptz,
			CASE WHEN m.words THEN COALESCE(r.kept->'kept'->>'off', '{}') ELSE '{}' END, m.words, NOT m.words
		FROM removed_rows r JOIN found USING (id), LATERAL (SELECT `+mayTake+` AS words) m
		WHERE NOT EXISTS (SELECT 1 FROM assets a WHERE a.mrn = r.kept->>'mrn') AND NOT EXISTS (SELECT 1 FROM assets a WHERE a.id = r.asset_id)
		ORDER BY r.kept->>'mrn', m.words DESC, r.id DESC`, mrns, writers)
	if err != nil {
		return nil, fmt.Errorf("listing what is put away: %w", err)
	}
	found, err := pgx.CollectRows(rows, pgx.RowToStructByPos[Removed])
	if err != nil {
		return nil, fmt.Errorf("reading what is put away: %w", err)
	}
	return found, nil
}

// columnsOf gives the columns of the kept tables that a row can be written with, and the default of each, as the database has them now.
func columnsOf(ctx context.Context, tx pgx.Tx) (map[string][][2]string, error) {
	names := make([]string, len(keptTables))
	for i, k := range keptTables {
		names[i] = k.name
	}
	rows, err := tx.Query(ctx, `
		SELECT c.relname::text, quote_ident(a.attname), COALESCE(pg_get_expr(d.adbin, d.adrelid), '')
		FROM pg_attribute a JOIN pg_class c ON c.oid = a.attrelid LEFT JOIN pg_attrdef d ON d.adrelid = a.attrelid AND d.adnum = a.attnum
		WHERE c.oid IN (SELECT to_regclass(n) FROM unnest($1::text[]) n) AND a.attnum > 0 AND NOT a.attisdropped AND a.attgenerated = '' ORDER BY a.attnum`, names)
	if err != nil {
		return nil, err
	}
	out := map[string][][2]string{}
	var table, column, preset string
	_, err = pgx.ForEachRow(rows, []any{&table, &column, &preset}, func() error {
		out[table] = append(out[table], [2]string{column, preset})
		return nil
	})
	return out, err
}

// taking is, in SQL, the rows of a kind that are put away of the assets $1, taken out as they are written.
func taking(kind string) string {
	return `WITH taken AS (DELETE FROM removed_rows WHERE asset_id = ANY($1) AND table_name = '` + kind + `' RETURNING id, asset_id, kept) `
}

// back is the statement that writes the rows of the table that taken holds, the newest removal first.
func (k keptTable) back(taken string, columns [][2]string) string {
	names, values := make([]string, len(columns)), make([]string, len(columns))
	for i, c := range columns {
		name, preset := c[0], c[1]
		names[i], values[i] = name, "x."+name
		if own := k.set[name]; own != "" {
			values[i] = own
		} else if preset != "" {
			// The column may be younger than the row.
			values[i] = `CASE WHEN t.kept ? '` + strings.Trim(name, `"`) + `' THEN x.` + name + ` ELSE ` + preset + ` END`
		}
	}
	distinct, order, conflict := "", "t.id DESC", "DO NOTHING"
	if k.first != "" {
		distinct, order, conflict = "DISTINCT ON ("+k.first+") ", k.first+", t.id DESC", k.joined
	}
	still := k.still
	if still == "" {
		still = "true"
	}
	return taken + `INSERT INTO ` + k.name + ` (` + strings.Join(names, ", ") + `) SELECT ` + distinct + strings.Join(values, ", ") + `
		FROM taken t JOIN assets a ON a.id = t.asset_id, jsonb_populate_record(NULL::` + k.name + `, t.kept) x WHERE ` + still + ` ORDER BY ` + order + ` ON CONFLICT ` + conflict
}

// wordsBack gives back what is no row of a kept table. The description goes below one that is there by now, as in a merge, so that neither is lost.
var wordsBack = []string{
	taking(describedRow) + `UPDATE assets a SET user_description = CASE WHEN btrim(COALESCE(a.user_description, '')) = '' THEN d.said ELSE a.user_description || E'\n\n' || d.said END
		FROM (SELECT asset_id, string_agg(said, E'\n\n' ORDER BY id DESC) AS said FROM (SELECT asset_id, kept->>'user_description' AS said, max(id) AS id FROM taken GROUP BY 1, 2) s GROUP BY 1) d
		WHERE a.id = d.asset_id AND strpos(COALESCE(a.user_description, ''), d.said) = 0`,
	taking("knowledge_checks") + `UPDATE knowledge_checks c SET asset_id = t.asset_id FROM taken t WHERE c.id::text = t.kept->>'id' AND c.asset_id IS NULL AND c.entry_id <> t.asset_id`,
	// Unless it is about something else that is still away.
	`UPDATE knowledge_entries k SET review_reason = '' FROM removed_rows l WHERE l.asset_id = ANY($1) AND l.table_name = 'knowledge_links' AND k.asset_id = l.kept->>'entry_id' AND starts_with(k.review_reason, '` + goneSentence + `')
		AND NOT EXISTS (SELECT 1 FROM removed_rows o WHERE o.table_name = 'knowledge_links' AND o.kept->>'entry_id' = k.asset_id AND o.asset_id <> ALL($1))`,
}

// giveWords gives assets that are there again, and held, what people wrote on them. The record stays, for GiveBack to give the rest.
func giveWords(ctx context.Context, tx pgx.Tx, ids []string) error {
	columns, err := columnsOf(ctx, tx)
	if err != nil {
		return fmt.Errorf("reading the tables of what people wrote: %w", err)
	}
	b := &pgx.Batch{}
	for _, q := range wordsBack {
		b.Queue(q, ids)
	}
	for _, k := range keptTables {
		b.Queue(k.back(taking(k.name), columns[k.name]), ids)
	}
	if err := tx.SendBatch(ctx, b).Close(); err != nil {
		return fmt.Errorf("giving back what people wrote: %w", err)
	}
	return nil
}

// marks is, in SQL, what of a row that is put away in each table marks the asset: its terms, its tags, and which columns hold personal data, are certified or have a term.
var marks = map[string]string{
	"asset_contributions":     `CASE WHEN kept->'fields'->'tags' <> '[]' THEN kept || jsonb_build_object('fields', jsonb_build_object('tags', kept->'fields'->'tags')) END`,
	"asset_terms":             `kept`,
	"asset_field_annotations": `kept - 'description'`,
	"asset_field_terms":       `kept`,
}

// giveMarks puts on an asset the marks that are put away of another, which keeps them. A source that had not sent the other gets no more of it than that.
func giveMarks(ctx context.Context, tx pgx.Tx, from, to string) error {
	columns, err := columnsOf(ctx, tx)
	if err != nil {
		return fmt.Errorf("reading the tables of what people wrote: %w", err)
	}
	b := &pgx.Batch{}
	for _, k := range keptTables {
		if mark := marks[k.name]; mark != "" {
			b.Queue(k.back(`WITH taken AS (SELECT id, $2::text AS asset_id, m.kept FROM removed_rows r, LATERAL (SELECT `+mark+` AS kept) m WHERE r.asset_id = $1 AND table_name = '`+k.name+`' AND m.kept IS NOT NULL) `, columns[k.name]), from, to)
		}
	}
	if err := tx.SendBatch(ctx, b).Close(); err != nil {
		return fmt.Errorf("putting the marks people had made on it: %w", err)
	}
	return nil
}

// recordBack gives assets what their records keep, as back does, and clears them. The release before this one may have cleared the row of removed_assets. A writer that doesn't send the asset yet stays noted.
func recordBack(ctx context.Context, tx pgx.Tx, ids []string) error {
	b := &pgx.Batch{}
	b.Queue(`INSERT INTO removed_assets (asset_id, mrn, old_mrns, writer, created_at, removed_at, kept)
		SELECT DISTINCT ON (r.asset_id) r.asset_id, x.mrn, x.old_mrns, x.writer, x.created_at, x.removed_at, x.kept FROM removed_rows r, jsonb_populate_record(NULL::removed_assets, r.kept) x
		WHERE r.asset_id = ANY($1) AND r.table_name = '`+recordRow+`' ORDER BY r.asset_id, r.id DESC ON CONFLICT DO NOTHING`, ids)
	for _, give := range back {
		b.Queue(give.query, ids)
	}
	b.Queue(`DELETE FROM removed_rows w WHERE asset_id = ANY($1) AND (table_name <> '`+writerRow+`' OR EXISTS (SELECT 1 FROM asset_contributions c WHERE c.asset_id = w.asset_id AND `+sameSource("c.writer")+` = `+sameSource(`w.kept->>'writer'`)+`))`, ids)
	if err := tx.SendBatch(ctx, b).Close(); err != nil {
		return fmt.Errorf("giving back what people added: %w", err)
	}
	return nil
}

// marksBecome has the reasons Marmot marked an asset for, and those found on it, follow it to another.
const marksBecome = `UPDATE removed_marks SET asset_id = CASE WHEN asset_id = $1 THEN $2 ELSE asset_id END, of_id = CASE WHEN of_id = $1 THEN $2 ELSE of_id END WHERE $1 IN (asset_id, of_id)`

// noDigests forgets what was written on an asset that others are marked for, but not that they are, as a short word can be guessed from its digest.
const noDigests = `UPDATE removed_marks SET said = '' WHERE of_id = $1 AND asset_id <> $1`

// becomes has everything put away or kept of one asset belong to another.
func becomes(ctx context.Context, tx pgx.Tx, from, to string) error {
	for _, q := range []string{
		`UPDATE removed_rows SET asset_id = $2 WHERE asset_id = $1`,
		marksBecome,
		// The record has it all, and the other may have one of its own.
		`DELETE FROM removed_assets WHERE asset_id = $1 AND $2 <> $1`,
		`UPDATE removed_lineage SET source_id = CASE WHEN source_id = $1 THEN $2 ELSE source_id END, target_id = CASE WHEN target_id = $1 THEN $2 ELSE target_id END WHERE $1 IN (source_id, target_id)`,
	} {
		if _, err := tx.Exec(ctx, q, from, to); err != nil {
			return fmt.Errorf("moving what is put away: %w", err)
		}
	}
	return nil
}

// giveBackWords gives those of the assets that are there what is put away of them, as far as one of the writers may have it, and returns the ones people's words came back to. What was put away of another asset under the MRN one has now is that one's, such as when an event made it anew.
func (r *PostgresRepository) giveBackWords(ctx context.Context, ids, writers []string) ([]string, error) {
	rows, err := r.db.Query(ctx, `
		SELECT r.asset_id, a.id FROM removed_rows r, LATERAL (SELECT id FROM assets WHERE mrn = r.kept->>'mrn' UNION SELECT id FROM assets WHERE id = r.asset_id) a
		WHERE r.table_name = '`+recordRow+`' AND a.id = ANY($1) AND `+mayTake+` AND (a.id = r.asset_id OR NOT EXISTS (SELECT 1 FROM assets o WHERE o.id = r.asset_id)) ORDER BY a.id, r.id DESC`, ids, writers)
	if err != nil {
		return nil, fmt.Errorf("looking for what is put away: %w", err)
	}
	type move struct{ From, To string }
	moves, err := pgx.CollectRows(rows, pgx.RowToStructByPos[move])
	if err != nil {
		return nil, fmt.Errorf("looking for what is put away: %w", err)
	}
	from, live := map[string][]string{}, []string{}
	for _, m := range moves {
		if len(from[m.To]) == 0 {
			live = append(live, m.To)
		}
		from[m.To] = append(from[m.To], m.From)
	}
	var given []string
	failed := inParts(live, func(part []string) error {
		var some []string
		err := pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
			held, err := (&PostgresRepository{db: tx}).strings(ctx, `SELECT id FROM assets WHERE id = ANY($1) ORDER BY id FOR NO KEY UPDATE`, part)
			if err != nil {
				return fmt.Errorf("holding the assets: %w", err)
			}
			for _, to := range held {
				for _, m := range from[to] {
					if m != to {
						if err := becomes(ctx, tx, m, to); err != nil {
							return err
						}
					}
				}
			}
			if some, err = (&PostgresRepository{db: tx}).strings(ctx, `SELECT DISTINCT asset_id FROM removed_rows WHERE asset_id = ANY($1) AND table_name NOT IN ('`+recordRow+`', '`+writerRow+`', '`+freedRow+`')`, held); err != nil {
				return fmt.Errorf("looking for what people wrote: %w", err)
			}
			if len(some) > 0 {
				if err := giveWords(ctx, tx, some); err != nil {
					return err
				}
			}
			return recordBack(ctx, tx, held)
		})
		if err == nil {
			given = append(given, some...)
		}
		return err
	})
	return given, failed
}

// GiveTo gives an asset everything that is put away of another.
func (r *PostgresRepository) GiveTo(ctx context.Context, from, to string) error {
	err := pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
		held, err := tx.Exec(ctx, `SELECT 1 FROM assets WHERE id = $1 FOR NO KEY UPDATE`, to)
		if err != nil {
			return fmt.Errorf("holding the asset: %w", err)
		}
		if held.RowsAffected() == 0 {
			return ErrNotFound
		}
		away, err := tx.Exec(ctx, `SELECT 1 FROM removed_rows WHERE asset_id = $1 AND table_name = '`+recordRow+`' FOR UPDATE`, from)
		if err != nil {
			return fmt.Errorf("looking for what is put away: %w", err)
		}
		if away.RowsAffected() == 0 {
			return ErrNotPutAway
		}
		if err := becomes(ctx, tx, from, to); err != nil {
			return err
		}
		if err := giveWords(ctx, tx, []string{to}); err != nil {
			return err
		}
		return recordBack(ctx, tx, []string{to})
	})
	if err != nil {
		return err
	}
	return r.giveLineage(ctx, []string{to})
}

// PutAwayItem is an asset of which something is put away.
type PutAwayItem struct {
	ID        string    `json:"id"`
	MRN       string    `json:"mrn"`
	RemovedAt time.Time `json:"removed_at"`
	// Writers are the sources that had sent it.
	Writers []string `json:"writers"`
	// Rows is how much is put away of it.
	Rows int `json:"rows"`
	// Freed is set once an administrator lets any source bring it back.
	Freed bool `json:"freed"`
}

// ListAllPutAway lists every asset of which something is put away, the latest first, or only the one of an ID or those of an MRN.
func (r *PostgresRepository) ListAllPutAway(ctx context.Context, id string) ([]PutAwayItem, error) {
	rows, err := r.db.Query(ctx, `
		SELECT asset_id, COALESCE(max(kept->>'mrn') FILTER (WHERE table_name = '`+recordRow+`'), ''), max(removed_at),
			COALESCE(array_agg(kept->>'writer' ORDER BY id) FILTER (WHERE table_name = '`+writerRow+`'), '{}'),
			count(*) FILTER (WHERE table_name NOT IN ('`+recordRow+`', '`+writerRow+`', '`+freedRow+`')), COALESCE(bool_or(table_name = '`+freedRow+`'), false)
		FROM removed_rows WHERE $1 IN ('', asset_id) OR asset_id IN (SELECT asset_id FROM removed_rows WHERE table_name = '`+recordRow+`' AND kept->>'mrn' = $1) GROUP BY asset_id HAVING bool_or(table_name NOT IN ('`+writerRow+`', '`+freedRow+`')) ORDER BY 3 DESC, 1`, id)
	if err != nil {
		return nil, fmt.Errorf("listing what is put away: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[PutAwayItem])
}

// PutAwayWord is one row of what people wrote.
type PutAwayWord struct {
	Table string          `json:"table"`
	Kept  json.RawMessage `json:"kept"`
}

// PutAwayWords lists what people wrote on an asset that is away, without the data of pictures.
func (r *PostgresRepository) PutAwayWords(ctx context.Context, id string) ([]PutAwayWord, error) {
	rows, err := r.db.Query(ctx, `SELECT table_name, CASE WHEN table_name = 'doc_images' THEN kept - 'data' ELSE kept END FROM removed_rows
		WHERE asset_id = $1 AND table_name NOT IN ('`+recordRow+`', '`+writerRow+`', '`+freedRow+`') ORDER BY table_name, id`, id)
	if err != nil {
		return nil, fmt.Errorf("reading what is put away: %w", err)
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[PutAwayWord])
}

// Free lets any source bring back the assets of these IDs, and returns how many of them are away.
func (r *PostgresRepository) Free(ctx context.Context, ids []string) (int, error) {
	freed, err := r.db.Exec(ctx, `WITH away AS (SELECT DISTINCT asset_id FROM removed_rows WHERE asset_id = ANY($1) AND table_name = '`+recordRow+`'),
		freed AS (INSERT INTO removed_rows (asset_id, table_name, kept) SELECT asset_id, '`+freedRow+`', '{}' FROM away
			WHERE NOT EXISTS (SELECT 1 FROM removed_rows f WHERE f.asset_id = away.asset_id AND f.table_name = '`+freedRow+`'))
		SELECT asset_id FROM away`, ids)
	if err != nil {
		return 0, fmt.Errorf("letting any source bring back what is put away: %w", err)
	}
	return int(freed.RowsAffected()), nil
}

// ForgetPutAway deletes for good what is put away or kept of a removed asset.
func (r *PostgresRepository) ForgetPutAway(ctx context.Context, id string) error {
	return pgx.BeginFunc(ctx, r.db, func(tx pgx.Tx) error {
		gone, err := tx.Exec(ctx, `DELETE FROM removed_rows WHERE asset_id = $1`, id)
		if err != nil {
			return fmt.Errorf("forgetting what is put away: %w", err)
		}
		if gone.RowsAffected() == 0 {
			return ErrNotPutAway
		}
		if _, err := tx.Exec(ctx, `WITH record AS (DELETE FROM removed_assets WHERE asset_id = $1),
			marks AS (DELETE FROM removed_marks WHERE asset_id = $1 AND NOT EXISTS (SELECT 1 FROM assets WHERE id = $1) OR of_id = $1 AND asset_id IS NULL),
			digests AS (`+noDigests+`)
			DELETE FROM removed_lineage WHERE $1 IN (source_id, target_id)`, id); err != nil {
			return fmt.Errorf("forgetting what is put away: %w", err)
		}
		return nil
	})
}

// PutAway lists the assets of which something is put away that had one of the MRNs, now or before, as the writers may have them.
func (s *service) PutAway(ctx context.Context, mrns []string, writers ...string) ([]Removed, error) {
	return s.repo.ListPutAway(ctx, mrns, writers)
}

// GiveTo gives an asset everything that is put away of another, which then is known as this one, as after a merge.
func (s *service) GiveTo(ctx context.Context, from, to string) error {
	if unconfirmed, err := s.repo.AnyUnconfirmed(ctx, to); err != nil {
		return err
	} else if unconfirmed {
		return fmt.Errorf("%w: a fact nobody has confirmed cannot be given anything", ErrInvalidInput)
	}
	if err := s.repo.GiveTo(ctx, from, to); err != nil {
		if errors.Is(err, ErrNotFound) {
			return ErrAssetNotFound
		}
		return err
	}
	s.wordsCameBack(ctx, []string{to})
	return nil
}

// wordsCameBack has assets show what came back to them.
func (s *service) wordsCameBack(ctx context.Context, ids []string) {
	for _, id := range ids {
		if _, err := s.recompute(ctx, id, true); err != nil {
			log.Warn().Err(err).Str("asset_id", id).Msg("Could not show again the tags people had put on an asset")
		}
		s.searchChanged(ctx, id)
	}
}
