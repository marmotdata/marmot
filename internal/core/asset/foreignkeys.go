package asset

import (
	"cmp"
	"maps"
	"reflect"
	"slices"
	"strings"
)

// keyList and keyCount are the metadata that holds a table's foreign keys and how many there are when more than are listed.
const (
	keyList  = "foreign_keys"
	keyCount = "foreign_key_count"
)

// heldKey is a foreign key as one source says it.
type heldKey struct {
	ForeignKey
	raw interface{}
	// is stands for the columns, the table and its columns.
	is string
	// named is set when its referenced columns are from another source.
	named bool
}

// joinForeignKeys puts the foreign keys of every source into metadata in place of the best-ranked one's alone. Its keys come first, and what two say alike is there once. Where two disagree both stay, each with who says so. A person's list is the only one, so that they can take a wrong key away, and one that nobody can read is left as it is.
func joinForeignKeys(sorted []Contribution, metadata map[string]interface{}) {
	alone := func(c Contribution) {
		metadata[keyList] = c.Fields.Metadata[keyList]
		delete(metadata, keyCount)
		if n := c.Fields.Metadata[keyCount]; n != nil {
			metadata[keyCount] = n
		}
	}
	var from []Contribution
	var empty *Contribution
	living := false
	for i, c := range sorted {
		said := c.Fields.Metadata[keyList]
		// A deleted pipeline counts no more once another of its rank or a better one lists any, as with tags
		if said == nil || c.Past && living {
			continue
		}
		list, ok := said.([]interface{})
		if read, _ := ForeignKeys(map[string]any{keyList: said}); !ok || read == nil || c.Role == RoleManual {
			if len(from) == 0 && empty == nil {
				alone(c)
				return
			}
			continue
		}
		living = living || !c.Past
		if len(list) > 0 {
			from = append(from, c)
		} else if empty == nil {
			empty = &sorted[i]
		}
	}
	switch {
	case len(from) == 0 && empty != nil:
		alone(*empty)
		return
	case len(from) == 0:
		return
	case len(from) == 1:
		alone(from[0])
		return
	}

	var keys []heldKey
	most := 0
	for _, c := range from {
		list, _ := c.Fields.Metadata[keyList].([]interface{})
		if n, ok := c.Fields.Metadata[keyCount].(float64); ok {
			most = max(most, int(min(n, 1e6)))
		}
		if len(list) > maxReferenceKeys {
			most = max(most, len(list))
		}
		for _, raw := range list[:min(len(list), maxReferenceKeys)] {
			k := heldKey{raw: raw}
			if read, ok := ReadForeignKey(raw); ok {
				k.ForeignKey = read
				if k.DeclaredIn == "" && k.TestedBy == "" {
					k.DeclaredIn = strings.Join(c.Fields.Providers[:min(len(c.Fields.Providers), 1)], "")
					k.DeclaredIn = cmp.Or(k.DeclaredIn, WriterSource(c.Writer))
				}
			}
			keys = append(keys, k)
		}
	}
	nameKeys(keys, metadata)

	var joined []heldKey
	place := map[string]int{}
	for _, k := range keys {
		if k.is == "" {
			if !slices.ContainsFunc(joined, func(o heldKey) bool { return o.is == "" && reflect.DeepEqual(o.raw, k.raw) }) {
				joined = append(joined, k)
			}
			continue
		}
		i, was := place[k.is]
		switch {
		case !was:
			place[k.is] = len(joined)
			joined = append(joined, k)
		case k.standsBetter(joined[i]):
			joined[i] = k
		}
	}
	most = max(most, len(joined))
	joined = joined[:min(len(joined), maxReferenceKeys)]
	out := make([]interface{}, len(joined))
	for i, k := range joined {
		out[i] = k.stored()
	}
	metadata[keyList] = out
	delete(metadata, keyCount)
	if most > len(out) {
		metadata[keyCount] = float64(most)
	}
}

// standsBetter reports whether a key goes in the place of the same one said by a better-ranked writer: when it is declared and that one tested, or its test passed later.
func (k heldKey) standsBetter(o heldKey) bool {
	if o.TestedBy == "" {
		return false
	}
	return k.TestedBy == "" || k.Tested > o.Tested
}

// stored is the key as its writer sent it, with where it is declared and the columns that only another names.
func (k heldKey) stored() interface{} {
	entry, ok := k.raw.(map[string]interface{})
	if !ok || !k.named && (k.DeclaredIn == "" || entry[declaredIn] != nil) {
		return k.raw
	}
	entry = maps.Clone(entry)
	if k.DeclaredIn != "" && entry[declaredIn] == nil {
		entry[declaredIn] = k.DeclaredIn
	}
	if k.named {
		columns := make([]interface{}, len(k.ReferencedColumns))
		for i, c := range k.ReferencedColumns {
			columns[i] = c
		}
		list := "referenced_columns"
		if table, _ := entry["referenced_table"].(string); table == "" {
			list = "parent_columns"
		}
		entry[list] = columns
	}
	return entry
}

// nameColumns gives a key that does not say its referenced columns those of the only other one from the same columns to the same table that does, so that both are one.
func nameColumns(keys []heldKey) {
	columns := func(k heldKey) string {
		names := strings.Split(strings.ToLower(strings.Join(k.Columns, "\x00")), "\x00")
		slices.Sort(names)
		return strings.Join(names, "\x00") + k.is[strings.LastIndex(k.is, "\x02"):]
	}
	full := map[string][]heldKey{}
	for _, k := range keys {
		if len(k.ReferencedColumns) > 0 && !slices.ContainsFunc(full[columns(k)], func(o heldKey) bool { return o.is == k.is }) {
			full[columns(k)] = append(full[columns(k)], k)
		}
	}
	for i, k := range keys {
		if k.is == "" || len(k.ReferencedColumns) > 0 || len(full[columns(k)]) != 1 {
			continue
		}
		o := full[columns(k)][0]
		to := map[string]string{}
		for j, c := range o.Columns {
			to[strings.ToLower(c)] = o.ReferencedColumns[j]
		}
		keys[i].is, keys[i].named = o.is, true
		for _, c := range k.Columns {
			keys[i].ReferencedColumns = append(keys[i].ReferencedColumns, to[strings.ToLower(c)])
		}
	}
}

// nameKeys works out which keys are the same, whatever the case of their names and the order of their columns. A name that leaves out its schema or database is that of the one longer name it fits.
func nameKeys(keys []heldKey, metadata map[string]interface{}) {
	var own, names []string
	for _, part := range []string{"database", "schema"} {
		if s, _ := metadata[part].(string); s != "" {
			own = append(own, strings.ToLower(s))
		}
	}
	for _, k := range keys {
		if k.ReferencedTable != "" {
			names = append(names, strings.ToLower(k.ReferencedTable))
		}
	}
	called := fullNames(names, own)
	for i, k := range keys {
		if k.ReferencedTable == "" {
			continue
		}
		pairs := make([]string, len(k.Columns))
		for j, c := range k.Columns {
			pairs[j] = strings.ToLower(c) + "\x00"
		}
		for j, c := range k.ReferencedColumns {
			pairs[j] += strings.ToLower(c)
		}
		keys[i].is = strings.Join(slices.Sorted(slices.Values(pairs)), "\x01") + "\x02" + called[strings.ToLower(k.ReferencedTable)]
	}
	nameColumns(keys)
}

// fullNames gives each name of a table the longest of them that is of the same table: the only one that ends in it. own is where the table that has the keys is, which is where a table is that a name says nothing of.
func fullNames(names, own []string) map[string]string {
	alike := map[string][]string{}
	for _, n := range slices.Compact(slices.Sorted(slices.Values(names))) {
		last := n[strings.LastIndex(n, ".")+1:]
		alike[last] = append(alike[last], n)
	}
	out := map[string]string{}
	for _, list := range alike {
		slices.SortStableFunc(list, func(a, b string) int { return cmp.Compare(len(b), len(a)) })
		for i, short := range list {
			full := map[string]bool{}
			for _, long := range list[:i] {
				if fits(short, long, own) {
					full[out[long]] = true
				}
			}
			out[short] = short
			if len(full) == 1 {
				for n := range full {
					out[short] = n
				}
			}
		}
	}
	return out
}

// fits reports whether a longer name is the shorter one with its schema or database.
func fits(short, long string, own []string) bool {
	before, ok := strings.CutSuffix(long, "."+short)
	if !ok {
		return false
	}
	own = own[:max(0, len(own)-strings.Count(short, "."))]
	left := strings.Split(before, ".")
	for i := 1; i <= min(len(left), len(own)); i++ {
		if left[len(left)-i] != own[len(own)-i] {
			return false
		}
	}
	return true
}
