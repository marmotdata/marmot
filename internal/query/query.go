package query

// Query represents a parsed search query with specific conditions
type Query struct {
	FreeText string        // General text search
	Filters  []Filter      // Specific field filters
	Bool     *BooleanQuery // Boolean combinations of filters
}

// BooleanQuery represents a boolean combination of filters
type BooleanQuery struct {
	Must    []Filter      // AND conditions
	Should  []Filter      // OR conditions
	MustNot []Filter      // NOT conditions
	Nested  *BooleanQuery // Nested boolean query (for parentheses)
}

// Filter represents a single filter condition
type Filter struct {
	Field     []string    // Field to filter on (e.g., "metadata.owner")
	FieldType FieldType   // Type of field (metadata, type, provider, kind)
	Operator  Operator    // Operator (e.g., =, :, contains)
	Value     interface{} // Value to compare against
	Range     *RangeValue // Range values for range queries
	OrigQuery string
}

// FieldType represents the type of field being queried
type FieldType string

const (
	FieldMetadata  FieldType = "metadata"
	FieldAssetType FieldType = "type"
	FieldProvider  FieldType = "provider"
	FieldKind      FieldType = "kind"
	FieldName      FieldType = "name"
	// FieldTerm matches assets linked to a glossary term by the term's name.
	FieldTerm FieldType = "term"
	// FieldTag matches the tags on assets, glossary terms and data products.
	FieldTag FieldType = "tag"
)

// RangeValue represents a range query with optional bounds
type RangeValue struct {
	From      interface{}
	To        interface{}
	Inclusive bool
}

// Operator represents the type of filter operation
type Operator string

const (
	OpEquals       Operator = "="
	OpContains     Operator = "contains"
	OpNotEquals    Operator = "!="
	OpGreater      Operator = ">"
	OpLess         Operator = "<"
	OpGreaterEqual Operator = ">="
	OpLessEqual    Operator = "<="
	OpIn           Operator = "in"
	OpNotIn        Operator = "not in"
	OpRange        Operator = "range"
	OpWildcard     Operator = "wildcard"
	OpFreeText     Operator = "freetext"
)

// ExactNames lists the names that the conditions of a query ask for, whichever way they are combined, without those they rule out.
func (q *Query) ExactNames() []string {
	if q == nil {
		return nil
	}
	return append(namesIn(q.Filters), q.Bool.names()...)
}

func (b *BooleanQuery) names() []string {
	if b == nil {
		return nil
	}
	return append(append(namesIn(b.Must), namesIn(b.Should)...), b.Nested.names()...)
}

func namesIn(filters []Filter) []string {
	var names []string
	for _, f := range filters {
		if nested, ok := f.Value.(*BooleanQuery); ok {
			names = append(names, nested.names()...)
		}
		if name, ok := f.Value.(string); ok && f.FieldType == FieldName && (f.Operator == OpEquals || f.Operator == OpContains) {
			names = append(names, name)
		}
	}
	return names
}
