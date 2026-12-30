package knowledge

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
)

// seen is what a fact rested on when someone last vouched for it: the asset it is about and the columns it names with their types. An empty one was never looked at.
type seen struct {
	AssetID string            `json:"asset_id,omitempty"`
	Name    string            `json:"name,omitempty"`
	Stub    bool              `json:"stub,omitempty"`
	Columns map[string]string `json:"columns,omitempty"`
}

// target is what a link of a fact points at as it is now.
type target struct {
	id, name string
	stub     bool
	field    string
	schema   map[string]string
}

// look compares what a fact rested on with what is there now. It returns what the fact rests on from here, and why someone has to look at the fact or nothing. A new column is no reason, and nor is anything that happens to a column the fact does not name.
func look(text *words, was seen, now target) (seen, string) {
	columns, whole := assetdetail.Columns(now.schema)
	is := seen{AssetID: now.id, Name: now.name, Stub: now.stub, Columns: map[string]string{}}
	for _, c := range columns {
		if now.field != "" && assetdetail.IsAt(strings.ToLower(now.field), strings.ToLower(c.Name)) || now.field == "" && text.column(now.name, c.Name) {
			is.Columns[c.Name] = c.Type
		}
	}
	// A link that was moved to another asset, as when two are merged, is no change of either
	if was.AssetID != now.id {
		return is, ""
	}
	if now.stub && !was.Stub {
		return is, fmt.Sprintf("%s is no longer in its source.", was.Name)
	}
	if !sameName(was.Name, now.name) {
		return is, fmt.Sprintf("%s is now called %s.", was.Name, now.name)
	}
	for _, name := range slices.Sorted(maps.Keys(was.Columns)) {
		if now.field == "" && !text.column(was.Name, name) {
			continue
		}
		c, there := columnAt(columns, name)
		switch {
		case !there && whole:
			return is, fmt.Sprintf("%s no longer has the column %s.", now.name, name)
		case !there:
			is.Columns[name] = was.Columns[name]
		case !sameType(was.Columns[name], c.Type):
			return is, fmt.Sprintf("The column %s of %s is now %s and was %s.", name, now.name, asset.TypeAlone(c.Type), asset.TypeAlone(was.Columns[name]))
		case was.Columns[name] != "":
			// Kept, so that small steps do not add up to a change nobody hears of
			is.Columns[c.Name] = was.Columns[name]
		}
	}
	return is, ""
}

// sameName leaves out the case and the schema or folder a name is written with, which a source may add or drop.
func sameName(a, b string) bool {
	last := func(s string) string { return strings.ToLower(s[strings.LastIndexAny(s, "./")+1:]) }
	return last(a) == last(b)
}

// families are the names databases give one sort of value. A column that goes from one name to another of its family holds what it held.
var families = func() map[string]string {
	out := map[string]string{}
	for family, names := range map[string]string{
		"integer":   "int integer bigint smallint tinyint mediumint int2 int4 int8 int16 int32 int64 int128 int256 uint8 uint16 uint32 uint64 uint128 uint256 serial bigserial smallserial long short byteint",
		"decimal":   "number numeric decimal dec bignumeric decimal32 decimal64 decimal128 decimal256 money smallmoney float double real float4 float8 float16 float32 float64 double_precision",
		"text":      "text varchar character_varying char character bpchar string nvarchar nchar varchar2 nvarchar2 clob nclob ntext longtext mediumtext tinytext citext fixedstring keyword",
		"timestamp": "timestamp timestamptz timestamp_without_time_zone timestamp_with_time_zone timestamp_ntz timestamp_ltz timestamp_tz datetime datetime2 datetime64 datetimeoffset smalldatetime",
		"boolean":   "bool boolean bit",
		"object":    "json jsonb variant object struct record map super",
		"binary":    "bytea blob binary varbinary bytes longblob mediumblob tinyblob raw image",
		"uuid":      "uuid uniqueidentifier",
	} {
		for _, n := range strings.Fields(names) {
			out[n] = family
		}
	}
	return out
}()

var (
	wrapper   = regexp.MustCompile(`^(?:nullable|lowcardinality)\((.*)\)$`)
	inBracket = regexp.MustCompile(`\s*[(<].*[)>]`)
	noise     = regexp.MustCompile(`\s+(?:unsigned|signed|not null|null|zerofill)\b`)
)

// family is the sort of value a type is of, or the type itself when it is not known.
func family(t string) string {
	t = strings.ToLower(strings.TrimSpace(t))
	for {
		m := wrapper.FindStringSubmatch(t)
		if m == nil {
			break
		}
		t = m[1]
	}
	t = strings.TrimSpace(noise.ReplaceAllString(inBracket.ReplaceAllString(t, ""), ""))
	list := strings.HasSuffix(t, "[]") || strings.HasPrefix(t, "_")
	t = strings.TrimSpace(strings.Trim(t, "[]_"))
	if f := families[strings.ReplaceAll(t, " ", "_")]; f != "" {
		t = f
	}
	if list {
		t += "[]"
	}
	return t
}

// sameType reports whether two types hold the same sort of value, which they also do when one of them is not known or when a source that infers its types has seen one of several.
func sameType(a, b string) bool {
	if a == "" || b == "" {
		return true
	}
	for _, x := range strings.Split(a, " or ") {
		for _, y := range strings.Split(b, " or ") {
			if family(x) == family(y) {
				return true
			}
		}
	}
	return false
}

// factText is what a fact k with the asset a says, for the names in it.
const factText = `concat_ws(E'\n', ` + titleSQL + `, a.user_description, k.fields->>'question',
	(SELECT string_agg(left(dp.content, 20000), E'\n') FROM doc_pages dp WHERE dp.entity_type = 'asset' AND dp.entity_id = a.mrn))`

const (
	// maxSeen is how many links of a fact are looked at while it is saved. Upkeep looks at the rest.
	maxSeen = 100
	// stalePage is how many links are compared at a time.
	stalePage = 100
)

type factLink struct {
	entryID, relation, targetID string
	was                         seen
	raw                         []byte
	now                         target
}

// factWords returns the words of what each of the facts says.
func (r *PostgresRepository) factWords(ctx context.Context, links []factLink) (map[string]*words, error) {
	ids := make([]string, len(links))
	for i, l := range links {
		ids[i] = l.entryID
	}
	rows, err := r.db.Query(ctx, `SELECT k.asset_id, `+factText+` FROM knowledge_entries k JOIN assets a ON a.id = k.asset_id WHERE k.asset_id = ANY($1)`, ids)
	if err != nil {
		return nil, fmt.Errorf("reading what facts say: %w", err)
	}
	defer rows.Close()
	out := map[string]*words{}
	for rows.Next() {
		var id, text string
		if err := rows.Scan(&id, &text); err != nil {
			return nil, fmt.Errorf("reading what facts say: %w", err)
		}
		out[id] = wordsOf(text)
	}
	return out, rows.Err()
}

func (r *PostgresRepository) factLinks(ctx context.Context, where string, args ...any) ([]factLink, error) {
	rows, err := r.db.Query(ctx, `
		SELECT l.entry_id, l.relation, l.target_id, l.seen, COALESCE(x.name, x.mrn, ''), x.is_stub, l.field_path, x.schema
		FROM knowledge_links l JOIN knowledge_entries k ON k.asset_id = l.entry_id JOIN assets x ON x.id = l.target_id
		WHERE k.kind = 'fact' AND `+where, args...)
	if err != nil {
		return nil, fmt.Errorf("reading what facts are about: %w", err)
	}
	defer rows.Close()
	var out []factLink
	for rows.Next() {
		var l factLink
		var schema []byte
		if err := rows.Scan(&l.entryID, &l.relation, &l.targetID, &l.raw, &l.now.name, &l.now.stub, &l.now.field, &schema); err != nil {
			return nil, fmt.Errorf("reading what facts are about: %w", err)
		}
		l.now.id = l.targetID
		if err := json.Unmarshal(l.raw, &l.was); err != nil {
			return nil, fmt.Errorf("reading what a fact rested on: %w", err)
		}
		// One that cannot be read tells nothing of its columns
		l.now.schema, _ = decodeSchema(schema)
		out = append(out, l)
	}
	return out, rows.Err()
}

// forgetRest has what a fact rests on recorded anew, for when someone vouches for it.
func forgetRest(ctx context.Context, tx pgx.Tx, entryID string) error {
	if _, err := tx.Exec(ctx, `UPDATE knowledge_links SET seen = '{}' WHERE entry_id = $1 AND kind = 'fact'`, entryID); err != nil {
		return fmt.Errorf("forgetting what a fact rested on: %w", err)
	}
	return nil
}

// rest records what a fact rests on, for the links it has not looked at. It comes after the save and holds nothing up: what it does not get to, because the caller is gone or something failed, upkeep records.
func (r *PostgresRepository) rest(ctx context.Context, entryID string) {
	links, err := r.factLinks(ctx, `l.entry_id = $1 AND l.seen = '{}' LIMIT $2`, entryID, maxSeen)
	var says map[string]*words
	if err == nil && len(links) > 0 {
		says, err = r.factWords(ctx, links)
	}
	for _, l := range links {
		if err != nil || ctx.Err() != nil {
			break
		}
		if says[l.entryID] == nil {
			return
		}
		is, _ := look(says[l.entryID], seen{}, l.now)
		_, err = r.db.Exec(ctx, `UPDATE knowledge_links SET seen = $4 WHERE entry_id = $1 AND relation = $2 AND target_id = $3 AND seen = '{}' AND field_path = $5`, l.entryID, l.relation, l.targetID, is, l.now.field)
	}
	if err != nil && ctx.Err() == nil {
		log.Warn().Err(err).Str("asset_id", entryID).Msg("Could not record what a fact rests on")
	}
}

// FlagStale flags the facts about an asset, or about any when assetID is empty, that rest on something that is no longer so, and returns how many those are.
func (r *PostgresRepository) FlagStale(ctx context.Context, assetID string, now time.Time) (int, error) {
	flagged := 0
	var entry, relation, target string
	for {
		links, err := r.factLinks(ctx, `k.state_rank IN (0, 4) AND k.review_reason = '' AND ($1 = '' OR l.target_id = $1)
			AND (l.entry_id, l.relation, l.target_id) > ($2, $3, $4)
			ORDER BY l.entry_id, l.relation, l.target_id LIMIT $5`, assetID, entry, relation, target, stalePage)
		if err != nil {
			return flagged, err
		}
		says, err := r.factWords(ctx, links)
		if err != nil {
			return flagged, err
		}
		for _, l := range links {
			entry, relation, target = l.entryID, l.relation, l.targetID
			if says[l.entryID] == nil {
				continue
			}
			is, why := look(says[l.entryID], l.was, l.now)
			if why == "" {
				if raw, err := json.Marshal(is); err == nil && sameJSON(raw, l.raw) {
					continue
				}
				if _, err := r.db.Exec(ctx, `UPDATE knowledge_links SET seen = $4 WHERE entry_id = $1 AND relation = $2 AND target_id = $3 AND seen = $5`, l.entryID, l.relation, l.targetID, is, l.raw); err != nil {
					return flagged, fmt.Errorf("recording what a fact rests on: %w", err)
				}
				continue
			}
			// Someone may have vouched for it since it was read, and then what it rests on is another
			tag, err := r.db.Exec(ctx, `
				UPDATE knowledge_entries k SET review_reason = $5
				WHERE k.asset_id = $1 AND k.review_reason = '' AND k.state_rank IN (0, 4)
				  AND EXISTS (SELECT 1 FROM knowledge_links l WHERE l.entry_id = $1 AND l.relation = $2 AND l.target_id = $3 AND l.seen = $4)`,
				l.entryID, l.relation, l.targetID, l.raw, why+" Noticed on "+now.Format("2 January 2006")+".")
			if err != nil {
				return flagged, fmt.Errorf("flagging a fact: %w", err)
			}
			flagged += int(tag.RowsAffected())
		}
		if len(links) < stalePage {
			return flagged, nil
		}
	}
}

func sameJSON(a, b []byte) bool {
	var x, y seen
	return json.Unmarshal(a, &x) == nil && json.Unmarshal(b, &y) == nil && x.AssetID == y.AssetID && x.Name == y.Name && x.Stub == y.Stub && maps.Equal(x.Columns, y.Columns)
}

// Flag has a fact in force looked at again. One that is flagged keeps its first reason.
func (r *PostgresRepository) Flag(ctx context.Context, assetID, reason string) error {
	if _, err := r.db.Exec(ctx, `UPDATE knowledge_entries SET review_reason = $2 WHERE asset_id = $1 AND kind = 'fact' AND state_rank = 0 AND review_reason = ''`, assetID, reason); err != nil {
		return fmt.Errorf("flagging a fact: %w", err)
	}
	return nil
}
