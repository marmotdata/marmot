package asset

import (
	"encoding/json"
	"slices"
	"strings"
	"time"
)

// Bounds on the keys read, past what databases allow or a person would model: metadata is whatever a source or an API client wrote.
const (
	maxReferenceKeys    = 200
	maxReferenceColumns = 32
)

// declaredIn is the metadata of a foreign key that says which source declares it, which is there once two sources list keys of the same table.
const declaredIn = "declared_in"

// ForeignKey is a key a table's metadata lists. ReferencedColumns pair with Columns by position, and are none when the metadata does not name them.
type ForeignKey struct {
	Columns           []string
	ReferencedTable   string
	ReferencedColumns []string
	// DeclaredIn is the source that declares it, where the metadata says which.
	DeclaredIn string
	// TestedBy is what tests the key where no source declares it, such as dbt, and Tested the day the test last passed, or empty when no result is known.
	TestedBy, Tested string
}

// Said is who says that there is such a key, or empty when that is not known.
func (k ForeignKey) Said() string {
	day, err := time.Parse(time.DateOnly, k.Tested)
	switch {
	case k.TestedBy != "" && err == nil:
		return "tested by " + k.TestedBy + " on " + day.Format("2 January 2006")
	case k.TestedBy != "":
		return k.TestedBy + " has a test, no result known"
	case k.DeclaredIn != "":
		return "declared in " + k.DeclaredIn
	}
	return ""
}

// Shown reports whether a source declares the key or a test of it passed. Of one whose test has no known result that has to be said.
func (k ForeignKey) Shown() bool {
	_, err := time.Parse(time.DateOnly, k.Tested)
	return k.TestedBy == "" || err == nil
}

// SameSource reports whether two keys are said by the same source.
func (k ForeignKey) SameSource(o ForeignKey) bool {
	return k.DeclaredIn == o.DeclaredIn && k.TestedBy == o.TestedBy
}

// ColumnReferences is what each column of a table points to by the table's foreign_keys metadata, such as "staff.id". A column of a key of several names the others, since a join on one of them alone is wrong: "bins.code (with warehouse)". A key that does not say its referenced columns gives the table alone. Where two sources say different things of a column, whatever case each writes it in, each is named with its own. The text holds no comma. all is whether every key could be read.
func ColumnReferences(metadata map[string]any) (refs map[string]string, all bool) {
	keys, all := ForeignKeys(metadata)
	if keys == nil {
		return nil, all
	}
	type use struct {
		key    ForeignKey
		column int
	}
	uses := map[string][]use{}
	for _, k := range keys {
		for i, column := range k.Columns {
			uses[strings.ToLower(column)] = append(uses[strings.ToLower(column)], use{k, i})
		}
	}
	refs = map[string]string{}
	for _, list := range uses {
		for _, u := range list {
			column := u.key.Columns[u.column]
			if refs[column] != "" {
				continue
			}
			// One source that writes a name in two cases means two columns, and two sources that do mean one
			here := slices.DeleteFunc(slices.Clone(list), func(o use) bool {
				return o.key.Columns[o.column] != column && slices.ContainsFunc(list, func(p use) bool {
					return p.key.Columns[p.column] == column && p.key.SameSource(o.key)
				})
			})
			disagree := slices.ContainsFunc(here, func(o use) bool { return !o.key.SameSource(here[0].key) })
			var out []string
			for _, o := range here {
				out = append(out, o.key.reference(o.column, disagree))
			}
			refs[column] = strings.ReplaceAll(strings.Join(out, " or "), ",", " ")
		}
	}
	return refs, all
}

// reference is what the column at i points to, with who says so where that is asked or a test has no known result.
func (k ForeignKey) reference(i int, who bool) string {
	ref := k.ReferencedTable
	if len(k.ReferencedColumns) > 0 {
		ref += "." + k.ReferencedColumns[i]
	}
	if others := slices.Delete(slices.Clone(k.Columns), i, i+1); len(others) > 0 {
		ref += " (with " + strings.Join(others, " and ") + ")"
	}
	if by := k.Said(); by != "" && (who || !k.Shown()) {
		ref += " (" + strings.ReplaceAll(by, ", ", ": ") + ")"
	}
	return ref
}

// storedKey is a foreign key as plugins store it. The Databricks and Unity Catalog plugins call the referenced table the parent.
type storedKey struct {
	Columns           []string `json:"columns"`
	ReferencedTable   string   `json:"referenced_table"`
	ReferencedColumns []string `json:"referenced_columns"`
	ParentTable       string   `json:"parent_table"`
	ParentColumns     []string `json:"parent_columns"`
	DeclaredIn        any      `json:"declared_in"`
	Source            any      `json:"source"`
	Tested            any      `json:"tested"`
}

func (k storedKey) read() (ForeignKey, bool) {
	table, columns := k.ReferencedTable, k.ReferencedColumns
	if table == "" {
		table, columns = k.ParentTable, k.ParentColumns
	}
	unnamed := !slices.ContainsFunc(columns, func(c string) bool { return c != "" })
	if table == "" || len(k.Columns) == 0 || len(k.Columns) > maxReferenceColumns || !unnamed && len(columns) != len(k.Columns) {
		return ForeignKey{}, false
	}
	if unnamed {
		columns = nil
	}
	read := ForeignKey{Columns: k.Columns, ReferencedTable: table, ReferencedColumns: columns}
	// Whatever else stands there is no reason to leave the key out
	read.DeclaredIn, _ = k.DeclaredIn.(string)
	if read.DeclaredIn == "" {
		read.TestedBy, _ = k.Source.(string)
		read.Tested, _ = k.Tested.(string)
	}
	return read, true
}

// ReadForeignKey reads one entry of the list.
func ReadForeignKey(entry any) (ForeignKey, bool) {
	raw, err := json.Marshal(entry)
	var k storedKey
	if err != nil || json.Unmarshal(raw, &k) != nil {
		return ForeignKey{}, false
	}
	return k.read()
}

// ForeignKeys are the keys of a table's foreign_keys metadata, or nil when it holds something else. all is whether every key could be read.
func ForeignKeys(metadata map[string]any) (read []ForeignKey, all bool) {
	raw, err := json.Marshal(metadata["foreign_keys"])
	if err != nil {
		return nil, false
	}
	var keys []storedKey
	if json.Unmarshal(raw, &keys) != nil {
		return nil, false
	}
	read, all = []ForeignKey{}, true
	if len(keys) > maxReferenceKeys {
		keys, all = keys[:maxReferenceKeys], false
	}
	for _, k := range keys {
		if key, ok := k.read(); ok {
			read = append(read, key)
		} else {
			all = false
		}
	}
	return read, all
}
