package sensitivity

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
)

// Assets is what the lookup needs of the asset service.
type Assets interface {
	GetByMRN(ctx context.Context, mrn string) (*asset.Asset, error)
	GetTerms(ctx context.Context, assetID string) ([]asset.AssetTerm, error)
}

// FieldMarks is what people marked on an asset's columns, as assetdetail keeps it.
type FieldMarks interface {
	ListFieldAnnotations(ctx context.Context, assetID string) ([]assetdetail.FieldAnnotation, error)
}

// NewLookup reads assets with their glossary terms and what people marked on their columns. settings may be nil.
func NewLookup(assets Assets, marks FieldMarks, settings Settings) Lookup {
	return &lookup{assets: assets, marks: marks, settings: settings}
}

type lookup struct {
	assets   Assets
	marks    FieldMarks
	settings Settings
}

func (l *lookup) Setting(ctx context.Context, source, key string) (string, bool) {
	if l.settings == nil {
		return "", false
	}
	return l.settings.Setting(ctx, source, key)
}

func (l *lookup) Asset(ctx context.Context, mrn string) (*Asset, error) {
	a, err := l.assets.GetByMRN(ctx, mrn)
	if errors.Is(err, asset.ErrAssetNotFound) {
		return nil, nil //nolint:nilnil // nil is the documented answer for an MRN that is not catalogued
	}
	if err != nil {
		return nil, fmt.Errorf("reading the asset: %w", err)
	}
	terms, err := l.assets.GetTerms(ctx, a.ID)
	if err != nil {
		return nil, fmt.Errorf("reading the asset's glossary terms: %w", err)
	}
	marks, err := l.marks.ListFieldAnnotations(ctx, a.ID)
	if err != nil {
		return nil, fmt.Errorf("reading what is marked on the asset's columns: %w", err)
	}
	out, err := DescribeAsSaid(ctx, l.marks, a, terms, marks)
	if err != nil {
		return nil, err
	}
	out.MRN = mrn
	return out, nil
}

// DescribeAsSaid is Describe that heeds whether somebody said that the table isn't about people, where store can tell. When that can't be read, the description comes with the error and holds what it would if nobody had.
func DescribeAsSaid(ctx context.Context, store any, a *asset.Asset, terms []asset.AssetTerm, marks []assetdetail.FieldAnnotation) (*Asset, error) {
	out := Describe(a, terms, marks)
	said, err := SaidNotPeople(ctx, store, []string{a.ID})
	if err != nil {
		return out, err
	}
	out.Heed(said[a.ID])
	return out, nil
}

// Describe is what the catalogue says of an asset that bears on how sensitive it is, from the asset with its terms and what people marked on its columns.
func Describe(a *asset.Asset, terms []asset.AssetTerm, marks []assetdetail.FieldAnnotation) *Asset {
	out := &Asset{Tags: a.Tags, Columns: schemaColumns(a.Schema)}
	if a.MRN != nil {
		out.MRN = *a.MRN
	}
	if a.Name != nil {
		out.Name = *a.Name
	}
	said := func(keys ...string) string {
		for _, key := range keys {
			if s, _ := a.Metadata[key].(string); s != "" {
				return s
			}
		}
		return ""
	}
	out.Database, out.Schema, out.Collation = said("database", "project_id"), said("schema", "dataset_id"), said("collation")
	// A person's description stands beside the plugin's rather than in its place, since either may say what the data is
	for _, d := range []*string{a.UserDescription, a.Description} {
		if d != nil {
			out.Description += *d + "\n"
		}
	}
	out.unnamed = out.Description
	if a.Description != nil && namedOnly(*a.Description, out.Name, a.Providers) {
		out.byName, out.lifts, out.unnamed = true, !saysSensitive(*a.Description) && matchList(words(out.Name), ofNobody) == "", ""
		if a.UserDescription != nil {
			out.unnamed = *a.UserDescription + "\n"
		}
	}
	for _, t := range terms {
		out.Terms = append(out.Terms, t.TermName)
	}
	reach := &reaching{asset: out, schema: a.Schema, fields: map[string]asset.Fields{}}
	for _, m := range marks {
		c := Column{Name: m.Path}
		if m.PII {
			c.Labels = append(c.Labels, "pii")
		}
		for _, t := range m.Terms {
			c.Labels = append(c.Labels, t.Name)
		}
		if m.Description != nil {
			c.Description = *m.Description
		}
		out.Marked = append(out.Marked, c)
		if markedSo(c) {
			reach.mark(m)
		}
	}
	return &judged([]Asset{*out})[0]
}

// reaching finds what else the sensitive marks on an asset may be on, with each schema and the names of the columns read once.
type reaching struct {
	asset  *Asset
	schema map[string]string
	fields map[string]asset.Fields
	// listed are the names of the columns and ending those with the same last part, both without case.
	listed map[string]bool
	ending map[string][]string
}

// mark marks what else a sensitive mark may be on: every field of a schema that is marked as a whole, or the whole asset when its fields cannot be read, and every field of the same last name when the asset has none of the mark's own.
func (r *reaching) mark(m assetdetail.FieldAnnotation) {
	mark := func(name string) {
		r.asset.Marked = append(r.asset.Marked, Column{Name: name, Labels: []string{"pii"}})
	}
	fields, read := r.fields[m.Schema]
	if !read {
		fields = asset.FieldsOf(m.Schema, r.schema[m.Schema])
		r.fields[m.Schema] = fields
	}
	if in, whole := fields.Whole(m.Path); whole {
		for _, name := range in {
			mark(name)
		}
		if len(in) == 0 {
			r.asset.Tags = append(slices.Clone(r.asset.Tags), "pii")
		}
		return
	}
	if r.listed == nil {
		r.listed, r.ending = map[string]bool{}, map[string][]string{}
		for _, c := range r.asset.Columns {
			name := asset.FieldPath(c.Name)
			if low := strings.ToLower(name); !r.listed[low] {
				r.listed[low] = true
				r.ending[lastPart(low)] = append(r.ending[lastPart(low)], name)
			}
		}
	}
	name := asset.FieldPath(m.Path)
	low := strings.ToLower(name)
	if same := r.ending[lastPart(low)]; !r.listed[low] && len(same) > 0 && !r.asset.insideOpaque(name) {
		for _, other := range same {
			mark(other)
		}
	}
}

func lastPart(name string) string { return name[strings.LastIndex(name, ".")+1:] }

// insideOpaque reports whether a field is in a column whose own fields the schema does not list, such as one of JSON.
func (a *Asset) insideOpaque(name string) bool {
	return slices.ContainsFunc(a.Columns, func(c Column) bool {
		column := asset.FieldPath(c.Name)
		return len(name) > len(column) && within(name, column) && !slices.ContainsFunc(a.Columns, func(o Column) bool {
			inner := asset.FieldPath(o.Name)
			return len(inner) > len(column) && within(inner, column)
		})
	})
}
