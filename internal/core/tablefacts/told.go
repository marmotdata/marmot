package tablefacts

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
)

const foreignList = "foreign_keys"

// foreignTest is the line of a foreign key that only a test showed, for turning it off, or false for one that a source declares, which is put right there.
func foreignTest(columns []asset.SchemaColumn, k asset.ForeignKey) (refusal, bool) {
	if k.TestedBy == "" {
		return refusal{}, false
	}
	listed := k.Columns
	if len(columns) == 0 {
		listed = strings.Split(strings.ToLower(strings.Join(listed, "\x00")), "\x00")
	}
	names, typeOf, ok := columnsNamed(columns, listed)
	if !ok || len(names) != len(k.Columns) {
		return refusal{}, false
	}
	to := map[string]string{}
	for i, n := range names {
		if len(k.ReferencedColumns) > 0 {
			to[n] = strings.ToLower(k.ReferencedColumns[i])
		}
	}
	slices.Sort(names)
	f := refusal{path: joinRow{columns: names}.path(), Join: true}
	place := []string{strings.ToLower(k.ReferencedTable)}
	for _, n := range names {
		place = append(place, n, to[n])
		f.Types = append(f.Types, [2]string{typeOf[n]})
	}
	f.id = lineID(foreignList, "", place...)
	return f, true
}

// hasTest reports whether a test that showed such a key was turned off, with or without the columns it refers to.
func (list refusals) hasTest(columns []asset.SchemaColumn, k asset.ForeignKey) bool {
	k.TestedBy = "a test"
	for _, to := range [][]string{k.ReferencedColumns, nil} {
		k.ReferencedColumns = to
		if f, ok := foreignTest(columns, k); ok && list.has(f.id, f.Types...) {
			return true
		}
	}
	return false
}

// foreignTests are those of an asset's metadata.
func foreignTests(a *asset.Asset) []refusal {
	if !listsForeignTest(a) {
		return nil
	}
	keys, _ := asset.ForeignKeys(a.Metadata)
	var out []refusal
	columns := asset.Columns(a.Schema)
	for _, k := range keys {
		if f, ok := foreignTest(columns, k); ok {
			out = append(out, f)
		}
	}
	return out
}

func listsForeignTest(a *asset.Asset) bool {
	keys, _ := asset.ForeignKeys(a.Metadata)
	return slices.ContainsFunc(keys, func(k asset.ForeignKey) bool { return k.TestedBy != "" })
}

// ForAssistant is Told for what the API answers Ask Marmot, which passes on what it reads. Others get the metadata as its sources sent it, since a list written back without a key would become that person's own.
func (r *Reader) ForAssistant(ctx context.Context, list ...*asset.Asset) []*asset.Asset {
	if !origin.IsAssistant(ctx) {
		return list
	}
	told, err := r.Told(ctx, list...)
	if err != nil {
		log.Warn().Err(err).Msg("Could not read what was turned off of tables")
	}
	return told
}

// Told gives assets as people and models are told of them: without the unique and foreign keys that only a test showed and somebody turned off, or that are about a column that is gone. Those it changes are copies. However many there are, it asks the database once, and not at all where no test showed any. With an error none of what tests showed is left, since nobody knows what was turned off.
func (r *Reader) Told(ctx context.Context, list ...*asset.Asset) ([]*asset.Asset, error) {
	var ids []string
	for _, a := range list {
		if a != nil && (ListsTested(a.Metadata) || listsForeignTest(a)) {
			ids = append(ids, a.ID)
		}
	}
	if r == nil || len(ids) == 0 {
		return list, nil
	}
	off, err := r.store.refusedOf(ctx, ids)
	out := slices.Clone(list)
	for i, a := range out {
		if a != nil && slices.Contains(ids, a.ID) {
			out[i] = withoutTests(a, off[a.ID], err != nil)
		}
	}
	return out, err
}

// withoutTests is an asset without the keys that only a test showed and that are off, or without all of them.
func withoutTests(a *asset.Asset, off refusals, all bool) *asset.Asset {
	columns := asset.Columns(a.Schema)
	told := *a
	told.Metadata = maps.Clone(a.Metadata)
	leave := func(list string, is func(entry any) bool) {
		entries, _ := told.Metadata[list].([]any)
		if kept := slices.DeleteFunc(slices.Clone(entries), is); len(kept) == 0 && len(entries) > 0 {
			delete(told.Metadata, list)
		} else if len(kept) < len(entries) {
			told.Metadata[list] = kept
		}
	}
	leave(testedList, func(entry any) bool {
		only := map[string]any{testedList: []any{entry}}
		keys := testedOf(a.Schema, only)
		return len(keys) == 0 && len(testedIn(only)) > 0 || slices.ContainsFunc(keys, func(k Tested) bool { return all || off.has(k.ID, k.types...) })
	})
	leave(foreignList, func(entry any) bool {
		k, ok := asset.ReadForeignKey(entry)
		if !ok {
			return false
		}
		f, ok := foreignTest(columns, k)
		// One about a column that is gone has no line to turn off, and the page does not say it either
		return k.TestedBy != "" && (all || !ok || off.has(f.id, f.Types...))
	})
	return &told
}

func (s store) refusedOf(ctx context.Context, assetIDs []string) (map[string]refusals, error) {
	rows, err := s.db.Query(ctx, `SELECT asset_id, source, field_path, fact, measured_at FROM asset_facts WHERE asset_id = ANY($1) AND kind = '`+kindRefused+`' ORDER BY measured_at, source`, assetIDs)
	if err != nil {
		return nil, fmt.Errorf("reading what was turned off of tables: %w", err)
	}
	defer rows.Close()
	out := map[string]refusals{}
	for rows.Next() {
		var id string
		var f refusal
		var raw []byte
		if err := rows.Scan(&id, &f.id, &f.path, &raw, &f.at); err != nil {
			return nil, fmt.Errorf("reading what was turned off of tables: %w", err)
		}
		if err := json.Unmarshal(raw, &f); err != nil {
			return nil, fmt.Errorf("reading what was turned off of tables: %w", err)
		}
		out[id] = append(out[id], f)
	}
	return out, rows.Err()
}
