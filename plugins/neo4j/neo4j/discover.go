package neo4j

import (
	"context"
	"fmt"
	"sort"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
)

// The statements discovery runs. Node and relationship counts are left out on purpose: they move with every write.
const (
	databasesQuery = `SHOW DATABASES YIELD name, type, access, default, currentStatus
RETURN name, type, access, default, currentStatus ORDER BY name`
	nodePropertiesQuery = `CALL db.schema.nodeTypeProperties() YIELD nodeLabels, propertyName, propertyTypes, mandatory
RETURN nodeLabels, propertyName, propertyTypes, mandatory`
	relPropertiesQuery = `CALL db.schema.relTypeProperties() YIELD relType, propertyName, propertyTypes, mandatory
RETURN relType, propertyName, propertyTypes, mandatory`
	constraintsQuery = `SHOW CONSTRAINTS YIELD name, type, entityType, labelsOrTypes, properties
RETURN name, type, entityType, labelsOrTypes, properties ORDER BY name`
	indexesQuery = `SHOW INDEXES YIELD name, type, entityType, labelsOrTypes, properties, owningConstraint
RETURN name, type, entityType, labelsOrTypes, properties, owningConstraint ORDER BY name`
	// The schema visualisation's nodes and relationships are virtual, so each end is found by matching element ids against the nodes it returns.
	graphQuery = `CALL db.schema.visualization() YIELD nodes, relationships
UNWIND relationships AS r
RETURN DISTINCT type(r) AS type,
  [n IN nodes WHERE elementId(n) = elementId(startNode(r)) | labels(n)[0]][0] AS start_label,
  [n IN nodes WHERE elementId(n) = elementId(endNode(r)) | labels(n)[0]][0] AS end_label`
)

// property is what the schema procedures say about one property of a label or relationship type.
type property struct {
	types     map[string]bool
	mandatory bool
	// seen counts the label combinations that carry the property, so a property missing from one combination is not mandatory for the label.
	seen int
}

// entity is a label or relationship type being assembled.
type entity struct {
	name        string
	combos      int
	props       map[string]*property
	otherLabels map[string]bool
	outgoing    map[string]bool
	incoming    map[string]bool
	starts      map[string]bool
	ends        map[string]bool
	patterns    map[string]bool
	constraints []SchemaObject
	indexes     []SchemaObject
	keys        map[string]bool
	required    map[string]bool
}

func newEntity(name string) *entity {
	return &entity{
		name: name, props: map[string]*property{}, otherLabels: map[string]bool{},
		outgoing: map[string]bool{}, incoming: map[string]bool{}, starts: map[string]bool{}, ends: map[string]bool{},
		patterns: map[string]bool{}, keys: map[string]bool{}, required: map[string]bool{},
	}
}

// addCombo records one label combination's (or relationship type's) property, or none when name is empty.
func (e *entity) addProperty(name string, types []string, mandatory bool) {
	if name == "" {
		return
	}
	p := e.props[name]
	if p == nil {
		p = &property{types: map[string]bool{}, mandatory: true}
		e.props[name] = p
	}
	for _, t := range types {
		p.types[t] = true
	}
	p.mandatory = p.mandatory && mandatory
	p.seen++
}

// schema is one database's graph schema.
type schema struct {
	labels map[string]*entity
	rels   map[string]*entity
}

func discover(ctx context.Context, config *Config, c conn) (*pluginsdk.DiscoveryResult, error) {
	rows, err := c.read(ctx, systemDatabase, databasesQuery, nil)
	if err != nil {
		return nil, fmt.Errorf("listing databases: %w", err)
	}
	type dbInfo struct {
		row    map[string]any
		online bool
	}
	databases := map[string]*dbInfo{}
	var names []string
	for _, row := range rows {
		name := text(row, "name")
		// A cluster lists a database once per server hosting it.
		d := databases[name]
		if d == nil {
			d = &dbInfo{row: row}
			databases[name] = d
			names = append(names, name)
		}
		d.online = d.online || text(row, "currentStatus") == "online"
	}
	sort.Strings(names)
	for _, want := range config.Databases {
		if databases[want] == nil {
			return nil, fmt.Errorf("database %q is not on the server, or the user cannot see it", want)
		}
	}

	result := &pluginsdk.DiscoveryResult{}
	for _, name := range names {
		d := databases[name]
		dbType := text(d.row, "type")
		if !config.wantDatabase(name) || dbType == "system" {
			continue
		}
		// A composite database holds only aliases to other databases, which are catalogued where they live.
		if dbType == "composite" {
			log.Info().Str("database", name).Msg("Skipping composite database")
			continue
		}
		if !d.online {
			return nil, fmt.Errorf("database %q is not online", name)
		}
		s, err := readSchema(ctx, c, name)
		if err != nil {
			return nil, err
		}
		build(config, result, name, d.row, s)
	}
	return result, nil
}

// readSchema reads one database's labels, relationship types, constraints, indexes and graph shape. Any failure fails the run, so a missing privilege never withdraws what the catalog already holds.
func readSchema(ctx context.Context, c conn, database string) (*schema, error) {
	s := &schema{labels: map[string]*entity{}, rels: map[string]*entity{}}
	read := func(what, cypher string) ([]map[string]any, error) {
		rows, err := c.read(ctx, database, cypher, nil)
		if err != nil {
			return nil, fmt.Errorf("reading %s of database %q: %w", what, database, err)
		}
		return rows, nil
	}

	nodes, err := read("node properties", nodePropertiesQuery)
	if err != nil {
		return nil, err
	}
	// Rows come per label combination and property; a combination with no properties has a null property name.
	combos := map[string]bool{}
	for _, row := range nodes {
		labels := texts(row, "nodeLabels")
		sort.Strings(labels)
		combo := strings.Join(labels, "\x00")
		first := !combos[combo]
		combos[combo] = true
		for _, l := range labels {
			e := s.labels[l]
			if e == nil {
				e = newEntity(l)
				s.labels[l] = e
			}
			if first {
				e.combos++
				for _, other := range labels {
					if other != l {
						e.otherLabels[other] = true
					}
				}
			}
			e.addProperty(text(row, "propertyName"), texts(row, "propertyTypes"), flag(row, "mandatory"))
		}
	}

	rels, err := read("relationship properties", relPropertiesQuery)
	if err != nil {
		return nil, err
	}
	for _, row := range rels {
		t := unquoteType(text(row, "relType"))
		if t == "" {
			continue
		}
		e := s.rels[t]
		if e == nil {
			e = newEntity(t)
			e.combos = 1
			s.rels[t] = e
		}
		e.addProperty(text(row, "propertyName"), texts(row, "propertyTypes"), flag(row, "mandatory"))
	}

	constraints, err := read("constraints", constraintsQuery)
	if err != nil {
		return nil, err
	}
	for _, row := range constraints {
		obj := SchemaObject{Name: text(row, "name"), Type: text(row, "type"), Properties: texts(row, "properties")}
		for _, e := range s.owners(row) {
			e.constraints = append(e.constraints, obj)
			switch obj.Type {
			case "NODE_KEY", "RELATIONSHIP_KEY":
				for _, p := range obj.Properties {
					e.keys[p] = true
					e.required[p] = true
				}
			case "NODE_PROPERTY_EXISTENCE", "RELATIONSHIP_PROPERTY_EXISTENCE":
				for _, p := range obj.Properties {
					e.required[p] = true
				}
			}
		}
	}

	indexes, err := read("indexes", indexesQuery)
	if err != nil {
		return nil, err
	}
	for _, row := range indexes {
		// Lookup indexes cover every label or type, and a constraint's own index is listed with the constraint.
		if text(row, "type") == "LOOKUP" || text(row, "owningConstraint") != "" {
			continue
		}
		obj := SchemaObject{Name: text(row, "name"), Type: text(row, "type"), Properties: texts(row, "properties")}
		for _, e := range s.owners(row) {
			e.indexes = append(e.indexes, obj)
		}
	}

	graph, err := read("the graph schema", graphQuery)
	if err != nil {
		return nil, err
	}
	for _, row := range graph {
		t, from, to := text(row, "type"), text(row, "start_label"), text(row, "end_label")
		r := s.rels[t]
		if r == nil || from == "" || to == "" {
			continue
		}
		r.starts[from] = true
		r.ends[to] = true
		r.patterns[fmt.Sprintf("(:%s)-[:%s]->(:%s)", from, t, to)] = true
		if l := s.labels[from]; l != nil {
			l.outgoing[t] = true
		}
		if l := s.labels[to]; l != nil {
			l.incoming[t] = true
		}
	}
	return s, nil
}

// owners returns the labels or relationship types a constraint or index row names.
func (s *schema) owners(row map[string]any) []*entity {
	pool := s.labels
	if text(row, "entityType") == "RELATIONSHIP" {
		pool = s.rels
	}
	var out []*entity
	for _, name := range texts(row, "labelsOrTypes") {
		if e := pool[name]; e != nil {
			out = append(out, e)
		}
	}
	return out
}

// unquoteType turns the procedure's ":`KNOWS`" into KNOWS.
func unquoteType(s string) string {
	s = strings.TrimPrefix(s, ":")
	if len(s) >= 2 && strings.HasPrefix(s, "`") && strings.HasSuffix(s, "`") {
		s = strings.ReplaceAll(s[1:len(s)-1], "``", "`")
	}
	return s
}

// build turns one database's schema into assets and lineage.
func build(config *Config, result *pluginsdk.DiscoveryResult, database string, row map[string]any, s *schema) {
	dbMRN := config.assetMRN(typeDatabase, database)
	result.Assets = append(result.Assets, asset(config, typeDatabase, dbMRN, database, map[string]any{
		"database":      database,
		"database_type": text(row, "type"),
		"access":        text(row, "access"),
		"default":       flag(row, "default"),
	}, nil))

	seen := map[string]string{}
	// keep refuses a second name whose MRN only differs in case, since MRNs are lower case.
	keep := func(kind, name, mrn string) bool {
		if prev, ok := seen[mrn]; ok {
			log.Warn().Str("database", database).Str(kind, name).Str("kept", prev).Msg("Two names differ only in case and share an MRN; keeping the first")
			return false
		}
		seen[mrn] = name
		return true
	}

	labelMRN := map[string]string{}
	for _, name := range sortedKeys(s.labels) {
		e := s.labels[name]
		mrn := config.assetMRN(typeLabel, database, name)
		if !keep("label", name, mrn) {
			continue
		}
		labelMRN[name] = mrn
		result.Assets = append(result.Assets, asset(config, typeLabel, mrn, name, map[string]any{
			"database":                    database,
			"label":                       name,
			"other_labels":                sortedKeys(e.otherLabels),
			"outgoing_relationship_types": sortedKeys(e.outgoing),
			"incoming_relationship_types": sortedKeys(e.incoming),
			"constraints":                 objects(e.constraints),
			"indexes":                     objects(e.indexes),
		}, e.columns()))
		result.Lineage = append(result.Lineage, pluginsdk.LineageEdge{Source: dbMRN, Target: mrn, Type: "CONTAINS"})
	}

	for _, name := range sortedKeys(s.rels) {
		e := s.rels[name]
		mrn := config.assetMRN(typeRelationship, database, name)
		if !keep("relationship_type", name, mrn) {
			continue
		}
		result.Assets = append(result.Assets, asset(config, typeRelationship, mrn, name, map[string]any{
			"database":          database,
			"relationship_type": name,
			"patterns":          sortedKeys(e.patterns),
			"start_labels":      sortedKeys(e.starts),
			"end_labels":        sortedKeys(e.ends),
			"constraints":       objects(e.constraints),
			"indexes":           objects(e.indexes),
		}, e.columns()))
		result.Lineage = append(result.Lineage, pluginsdk.LineageEdge{Source: dbMRN, Target: mrn, Type: "CONTAINS"})
		// A relationship type references the labels at both its ends, as a join table references the tables its keys point at. Edges only ever run from a type to a label, so the graph stays acyclic even for a type that joins a label to itself; which end is which is in the type's patterns.
		ends := map[string]bool{}
		for l := range e.starts {
			ends[l] = true
		}
		for l := range e.ends {
			ends[l] = true
		}
		for _, l := range sortedKeys(ends) {
			if target, ok := labelMRN[l]; ok {
				result.Lineage = append(result.Lineage, pluginsdk.LineageEdge{Source: mrn, Target: target, Type: "REFERENCES"})
			}
		}
	}
}

func asset(config *Config, assetType, mrn, name string, metadata map[string]any, columns []pluginsdk.Column) pluginsdk.Asset {
	a := pluginsdk.Asset{
		Type:      assetType,
		Name:      &name,
		MRN:       &mrn,
		Providers: []string{provider},
		Metadata:  metadata,
		Tags:      pluginsdk.InterpolateTags(config.Tags, metadata),
	}
	if columns != nil {
		_ = pluginsdk.SetColumns(&a, columns)
	}
	return a
}

// columns lists the properties in name order. A property is required when every node with the label (or every relationship of the type) has it, or a constraint demands it.
func (e *entity) columns() []pluginsdk.Column {
	cols := []pluginsdk.Column{}
	for _, name := range sortedKeys(e.props) {
		p := e.props[name]
		mandatory := p.mandatory && p.seen == e.combos
		cols = append(cols, pluginsdk.Column{
			Name:       name,
			DataType:   strings.Join(sortedKeys(p.types), " | "),
			Nullable:   !(mandatory || e.required[name]),
			PrimaryKey: e.keys[name],
		})
	}
	return cols
}

func objects(list []SchemaObject) []SchemaObject {
	if list == nil {
		return []SchemaObject{}
	}
	return list
}

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
