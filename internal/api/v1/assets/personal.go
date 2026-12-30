package assets

import (
	"slices"
	"strings"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// PersonalColumn is a column that Marmot treats as personal data whether or not somebody marked it, and what tells it so.
type PersonalColumn struct {
	// Path is the column's dotted path, such as customer.email.
	Path string `json:"path"`
	// By is name, label for a tag or a glossary term, description, or field for one that is in or above it.
	By string `json:"by" enums:"name,label,description,field"`
} // @name PersonalColumn

// The reasons to hold a column for its own sake, the first of them told where there are several.
var personalBy = []string{"name", "label", "description"}

// personalColumns are those that Marmot holds for what the catalogue says of the column itself. A mark somebody set is not a reason of Marmot's, but holds the fields in and above it as well. That a whole table is held says nothing of its columns.
func personalColumns(a *asset.Asset, marks []assetdetail.FieldAnnotation) []PersonalColumn {
	about := sensitivity.Describe(a, nil, marks)
	// One column by itself is held for its own sake alone. One that is asked about for what is said of it has a name that says nothing.
	held := func(c sensitivity.Column) bool {
		return sensitivity.Asset{Columns: []sensitivity.Column{c}}.ColumnHeld(c.Name)
	}
	clean := func(path string) string { return strings.ReplaceAll(path, "[]", "") }
	// By the path without its case, as the judge takes two spellings for one
	by := map[string]int{}
	named := map[string]bool{}
	judge := func(c sensitivity.Column) {
		path := clean(c.Name)
		key := strings.ToLower(path)
		found := func(reason int) {
			if known, ok := by[key]; !ok || reason < known {
				by[key] = reason
			}
		}
		if !named[path] {
			named[path] = true
			if held(sensitivity.Column{Name: path}) {
				found(0)
			}
		}
		if len(c.Labels) > 0 && held(sensitivity.Column{Name: "x", Labels: c.Labels}) {
			found(1)
		}
		if c.Description != "" && held(sensitivity.Column{Name: "x", Description: c.Description}) {
			found(2)
		}
	}
	for _, c := range about.Columns {
		judge(c)
	}
	marked := map[string]bool{}
	for _, m := range marks {
		c := sensitivity.Column{Name: m.Path}
		for _, t := range m.Terms {
			c.Labels = append(c.Labels, t.Name)
		}
		if m.Description != nil {
			c.Description = *m.Description
		}
		judge(c)
		if m.PII {
			marked[strings.ToLower(clean(m.Path))] = true
		}
	}

	// A mark on the whole schema, or on a field that is gone, holds others beside those that somebody marked
	reached := map[string]bool{}
	for _, c := range about.Marked {
		if key := strings.ToLower(clean(c.Name)); slices.Contains(c.Labels, "pii") && !marked[key] {
			reached[key] = true
		}
	}

	around := map[string]bool{}
	above := func(key string) {
		for i := range key {
			if key[i] == '.' {
				around[key[:i]] = true
			}
		}
	}
	for key := range by {
		above(key)
	}
	for key := range marked {
		above(key)
	}
	for key := range reached {
		above(key)
	}
	within := func(key string) bool {
		for i := range key {
			if key[i] != '.' {
				continue
			}
			if _, ok := by[key[:i]]; ok || marked[key[:i]] {
				return true
			}
		}
		return false
	}
	var out []PersonalColumn
	told := map[string]bool{}
	for _, c := range about.Columns {
		path := clean(c.Name)
		if told[path] {
			continue
		}
		told[path] = true
		key := strings.ToLower(path)
		if reason, ok := by[key]; ok {
			out = append(out, PersonalColumn{Path: path, By: personalBy[reason]})
		} else if around[key] || reached[key] || within(key) {
			out = append(out, PersonalColumn{Path: path, By: "field"})
		}
	}
	return out
}
