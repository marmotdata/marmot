package assetdetail

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/marmotdata/marmot/internal/core/asset"
)

// Place is where markers on a field are kept: the key of the schema it is in and the one name it has, see asset.Field. sure is false for a field that no schema names, which is kept as it was given when it may be there all the same. The path may also be what the schema tab used to call the field, as long as that is the name of only one.
func Place(schema map[string]string, key, path string) (k, name string, sure bool, err error) {
	keys, meant := newNamed(schema).meant(key, path, false)
	names := slices.Sorted(maps.Keys(meant))
	switch len(names) {
	case 0:
		k, err = PlaceField(schema, key, path)
		return k, strings.TrimSpace(asset.FieldPath(path)), false, err
	case 1:
	default:
		return "", "", false, fmt.Errorf("%w: more than one column here is called %q. Did you mean %s?", ErrInvalidInput, clip(path), either(names))
	}
	name = names[0]
	in := meant[name]
	switch {
	case len(keys) == 1 && keys[0] == key:
		return key, name, true, nil
	case slices.Contains(in, columnsKey):
		return columnsKey, name, true, nil
	case len(in) == 1 && (name == asset.WholeSchema || !asset.OneType(schema[in[0]])):
		return in[0], name, true, nil
	}
	return key, name, true, nil
}

func either(names []string) string {
	var out []string
	for _, n := range names[:min(3, len(names))] {
		out = append(out, clip(n))
	}
	return strings.Join(out, " or ")
}

// named are the schemas of an asset with the fields of those that were asked for, each read once.
type named struct {
	schema map[string]string
	fields map[string]asset.Fields
}

func newNamed(schema map[string]string) named { return named{schema, map[string]asset.Fields{}} }

// meant are the names of the fields a path may mean, each with the keys of the schemas that have it, and the keys that were looked at: key alone when the asset has a schema of that key.
func (n named) meant(key, path string, old bool) (keys []string, meant map[string][]string) {
	if _, ok := n.schema[key]; ok {
		keys = []string{key}
	} else {
		keys = slices.Sorted(maps.Keys(n.schema))
	}
	meant = map[string][]string{}
	for _, k := range keys {
		fields, read := n.fields[k]
		if !read {
			fields = asset.FieldsOf(k, n.schema[k])
			n.fields[k] = fields
		}
		for _, name := range fields.Meant(path, old) {
			meant[name] = append(meant[name], k)
		}
	}
	return keys, meant
}

// underNames gives markers from before fields had one name to every field they may be on, so that none is lost and what was marked by a name that several share is marked on all of them, as the schema tab showed it. Those on a field that no schema names stay as they are.
func underNames(schema map[string]string, marks []FieldAnnotation) []FieldAnnotation {
	out := make([]FieldAnnotation, 0, len(marks))
	at := map[[2]string]int{}
	fields := newNamed(schema)
	for _, m := range marks {
		names := []string{m.Path}
		if !m.placed {
			if _, meant := fields.meant(m.Schema, m.Path, true); len(meant) > 0 {
				names = slices.Sorted(maps.Keys(meant))
			}
		}
		for _, name := range names {
			one := m
			one.Path = name
			i, twice := at[[2]string{m.Schema, name}]
			if !twice {
				at[[2]string{m.Schema, name}] = len(out)
				out = append(out, one)
				continue
			}
			o := &out[i]
			o.PII, o.Certified = o.PII || one.PII, o.Certified || one.Certified
			if o.Description == nil {
				o.Description = one.Description
			} else if one.Description != nil && *one.Description != *o.Description {
				both := *o.Description + "\n\n" + *one.Description
				o.Description = &both
			}
			o.Terms = slices.Clone(o.Terms)
			for _, t := range one.Terms {
				if !slices.Contains(o.Terms, t) {
					o.Terms = append(o.Terms, t)
				}
			}
			if one.UpdatedAt.After(o.UpdatedAt) {
				o.UpdatedAt, o.UpdatedBy = one.UpdatedAt, one.UpdatedBy
			}
		}
	}
	slices.SortStableFunc(out, func(a, b FieldAnnotation) int {
		if c := strings.Compare(a.Schema, b.Schema); c != 0 {
			return c
		}
		return strings.Compare(a.Path, b.Path)
	})
	return out
}

func schemaOf(raw []byte) (map[string]string, error) {
	if len(raw) == 0 {
		return nil, nil //nolint:nilnil // an asset may have none
	}
	var schema map[string]string
	if err := json.Unmarshal(raw, &schema); err != nil {
		return nil, fmt.Errorf("reading an asset's schema: %w", err)
	}
	return schema, nil
}

// settle stores what underNames gives for the older markers that may be on the field at path, before it is changed, and returns the asset's schema. The others stay as they are, since one of the fields they may be on can be away for a while.
func settle(ctx context.Context, tx pgx.Tx, assetID, key, path string) (map[string]string, error) {
	var raw []byte
	// Held as an update holds it: a run could delete the asset beside a weaker lock, and the marker with it.
	err := tx.QueryRow(ctx, `SELECT schema FROM assets WHERE id = $1 FOR NO KEY UPDATE`, assetID).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("%w: asset not found", ErrInvalidInput)
	}
	if err != nil {
		return nil, fmt.Errorf("reading an asset's schema: %w", err)
	}
	schema, err := schemaOf(raw)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `SELECT schema_name, field_path FROM asset_field_annotations WHERE asset_id = $1 AND NOT placed ORDER BY schema_name, field_path FOR UPDATE`, assetID)
	if err != nil {
		return nil, fmt.Errorf("reading older field annotations: %w", err)
	}
	older, err := pgx.CollectRows(rows, pgx.RowToStructByPos[struct{ Schema, Path string }])
	if err != nil {
		return nil, fmt.Errorf("reading older field annotations: %w", err)
	}
	fields := newNamed(schema)
	_, changed := fields.meant(key, path, false)
	for _, o := range older {
		_, meant := fields.meant(o.Schema, o.Path, true)
		concerned := o.Path == path
		for name := range meant {
			concerned = concerned || changed[name] != nil
		}
		if len(meant) == 0 || !concerned {
			continue
		}
		for _, name := range slices.Sorted(maps.Keys(meant)) {
			if name == o.Path {
				continue
			}
			for _, copied := range []string{`
				INSERT INTO asset_field_annotations AS f (asset_id, schema_name, field_path, pii, certified, description, updated_by, updated_at, placed)
				SELECT asset_id, schema_name, $4, pii, certified, description, updated_by, updated_at, true FROM asset_field_annotations
				WHERE asset_id = $1 AND schema_name = $2 AND field_path = $3
				ON CONFLICT (asset_id, schema_name, field_path) DO UPDATE SET pii = f.pii OR EXCLUDED.pii, certified = f.certified OR EXCLUDED.certified,
					description = CASE WHEN f.description = EXCLUDED.description THEN f.description ELSE NULLIF(concat_ws(E'\n\n', f.description, EXCLUDED.description), '') END`, `
				INSERT INTO asset_field_terms (asset_id, schema_name, field_path, glossary_term_id, source, created_by, created_at)
				SELECT asset_id, schema_name, $4, glossary_term_id, source, created_by, created_at FROM asset_field_terms
				WHERE asset_id = $1 AND schema_name = $2 AND field_path = $3
				ON CONFLICT DO NOTHING`} {
				if _, err := tx.Exec(ctx, copied, assetID, o.Schema, o.Path, name); err != nil {
					return nil, fmt.Errorf("naming an older field annotation: %w", err)
				}
			}
		}
		then := `DELETE FROM asset_field_annotations WHERE asset_id = $1 AND schema_name = $2 AND field_path = $3`
		if meant[o.Path] != nil {
			then = `UPDATE asset_field_annotations SET placed = true WHERE asset_id = $1 AND schema_name = $2 AND field_path = $3`
		}
		if _, err := tx.Exec(ctx, then, assetID, o.Schema, o.Path); err != nil {
			return nil, fmt.Errorf("naming an older field annotation: %w", err)
		}
	}
	return schema, nil
}
