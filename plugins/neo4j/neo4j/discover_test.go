package neo4j

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func baseConfig() pluginsdk.RawConfig {
	return pluginsdk.RawConfig{"uri": "bolt://graph.internal:7687", "username": "marmot", "password": "secret", "zone": "prod"}
}

func row(kv ...any) map[string]any {
	m := map[string]any{}
	for i := 0; i+1 < len(kv); i += 2 {
		m[kv[i].(string)] = kv[i+1]
	}
	return m
}

// seeded is a server with one database holding the graph the e2e fixture builds, in the shapes Neo4j 5 returns.
func seeded() *fakeConn {
	f := newFake()
	f.set(systemDatabase, databasesQuery,
		row("name", "neo4j", "type", "standard", "access", "read-write", "default", true, "currentStatus", "online"),
		row("name", "system", "type", "system", "access", "read-write", "default", false, "currentStatus", "online"),
	)
	f.set("neo4j", nodePropertiesQuery,
		row("nodeLabels", list("Person"), "propertyName", "name", "propertyTypes", list("String"), "mandatory", true),
		row("nodeLabels", list("Person"), "propertyName", "born", "propertyTypes", list("Long"), "mandatory", true),
		row("nodeLabels", list("Employee", "Person"), "propertyName", "name", "propertyTypes", list("String"), "mandatory", true),
		row("nodeLabels", list("Employee", "Person"), "propertyName", "employee_id", "propertyTypes", list("String"), "mandatory", true),
		row("nodeLabels", list("Company"), "propertyName", "name", "propertyTypes", list("String"), "mandatory", true),
		row("nodeLabels", list("Company"), "propertyName", "ticker", "propertyTypes", list("String", "Long"), "mandatory", false),
		row("nodeLabels", list("Tag"), "propertyName", nil, "propertyTypes", nil, "mandatory", false),
	)
	f.set("neo4j", relPropertiesQuery,
		row("relType", ":`KNOWS`", "propertyName", "since", "propertyTypes", list("Long"), "mandatory", true),
		row("relType", ":`WORKS_AT`", "propertyName", nil, "propertyTypes", nil, "mandatory", false),
	)
	f.set("neo4j", constraintsQuery,
		row("name", "company_name", "type", "UNIQUENESS", "entityType", "NODE", "labelsOrTypes", list("Company"), "properties", list("name")),
		row("name", "person_key", "type", "NODE_KEY", "entityType", "NODE", "labelsOrTypes", list("Person"), "properties", list("name")),
	)
	f.set("neo4j", indexesQuery,
		row("name", "company_name", "type", "RANGE", "entityType", "NODE", "labelsOrTypes", list("Company"), "properties", list("name"), "owningConstraint", "company_name"),
		row("name", "index_1", "type", "LOOKUP", "entityType", "NODE", "labelsOrTypes", nil, "properties", nil, "owningConstraint", nil),
		row("name", "knows_since", "type", "RANGE", "entityType", "RELATIONSHIP", "labelsOrTypes", list("KNOWS"), "properties", list("since"), "owningConstraint", nil),
		row("name", "person_born", "type", "RANGE", "entityType", "NODE", "labelsOrTypes", list("Person"), "properties", list("born"), "owningConstraint", nil),
	)
	f.set("neo4j", graphQuery,
		row("type", "KNOWS", "start_label", "Person", "end_label", "Person"),
		row("type", "KNOWS", "start_label", "Person", "end_label", "Employee"),
		row("type", "WORKS_AT", "start_label", "Employee", "end_label", "Company"),
	)
	return f
}

func byMRN(t *testing.T, r *pluginsdk.DiscoveryResult) map[string]pluginsdk.Asset {
	t.Helper()
	out := map[string]pluginsdk.Asset{}
	for _, a := range r.Assets {
		_, dup := out[*a.MRN]
		require.False(t, dup, "duplicate MRN %s", *a.MRN)
		out[*a.MRN] = a
	}
	return out
}

func columns(t *testing.T, a pluginsdk.Asset) []pluginsdk.Column {
	t.Helper()
	var cols []pluginsdk.Column
	require.NoError(t, json.Unmarshal([]byte(a.Schema["columns"]), &cols))
	return cols
}

func TestDiscoverBuildsTheGraphSchema(t *testing.T) {
	r, err := sourceWith(seeded()).Discover(context.Background(), baseConfig())
	require.NoError(t, err)
	assets := byMRN(t, r)
	assert.Len(t, assets, 7, "the neo4j database, four labels and two relationship types; system is left out")

	db := assets["mrn://asset/database/neo4j@prod/neo4j"]
	assert.Equal(t, map[string]any{"database": "neo4j", "database_type": "standard", "access": "read-write", "default": true}, db.Metadata)

	person := assets["mrn://asset/node-label/neo4j@prod/neo4j.person"]
	assert.Equal(t, typeLabel, person.Type)
	assert.Equal(t, []pluginsdk.Column{
		// born is on every Person-only node but not on Employee:Person nodes, so it is optional for the label.
		{Name: "born", DataType: "Long", Nullable: true},
		{Name: "employee_id", DataType: "String", Nullable: true},
		{Name: "name", DataType: "String", Nullable: false, PrimaryKey: true},
	}, columns(t, person))
	assert.Equal(t, []string{"Employee"}, person.Metadata["other_labels"])
	assert.Equal(t, []string{"KNOWS"}, person.Metadata["outgoing_relationship_types"])
	assert.Equal(t, []string{"KNOWS"}, person.Metadata["incoming_relationship_types"])
	assert.Equal(t, []SchemaObject{{Name: "person_key", Type: "NODE_KEY", Properties: []string{"name"}}}, person.Metadata["constraints"])
	assert.Equal(t, []SchemaObject{{Name: "person_born", Type: "RANGE", Properties: []string{"born"}}}, person.Metadata["indexes"])

	employee := assets["mrn://asset/node-label/neo4j@prod/neo4j.employee"]
	assert.Equal(t, []pluginsdk.Column{
		{Name: "employee_id", DataType: "String"},
		{Name: "name", DataType: "String"},
	}, columns(t, employee))

	company := assets["mrn://asset/node-label/neo4j@prod/neo4j.company"]
	assert.Equal(t, []pluginsdk.Column{
		{Name: "name", DataType: "String"},
		{Name: "ticker", DataType: "Long | String", Nullable: true},
	}, columns(t, company))
	assert.Equal(t, []SchemaObject{}, company.Metadata["indexes"], "a constraint's own index is listed with the constraint")

	tag := assets["mrn://asset/node-label/neo4j@prod/neo4j.tag"]
	assert.Equal(t, []pluginsdk.Column{}, columns(t, tag))

	knows := assets["mrn://asset/relationship-type/neo4j@prod/neo4j.knows"]
	assert.Equal(t, typeRelationship, knows.Type)
	assert.Equal(t, []string{"(:Person)-[:KNOWS]->(:Employee)", "(:Person)-[:KNOWS]->(:Person)"}, knows.Metadata["patterns"])
	assert.Equal(t, []string{"Person"}, knows.Metadata["start_labels"])
	assert.Equal(t, []string{"Employee", "Person"}, knows.Metadata["end_labels"])
	assert.Equal(t, []SchemaObject{{Name: "knows_since", Type: "RANGE", Properties: []string{"since"}}}, knows.Metadata["indexes"])
	assert.Equal(t, []pluginsdk.Column{{Name: "since", DataType: "Long"}}, columns(t, knows))

	edges := map[string]bool{}
	for _, e := range r.Lineage {
		edges[e.Source+" "+e.Type+" "+e.Target] = true
	}
	p := "mrn://asset/"
	assert.Equal(t, map[string]bool{
		p + "database/neo4j@prod/neo4j CONTAINS " + p + "node-label/neo4j@prod/neo4j.company":                      true,
		p + "database/neo4j@prod/neo4j CONTAINS " + p + "node-label/neo4j@prod/neo4j.employee":                     true,
		p + "database/neo4j@prod/neo4j CONTAINS " + p + "node-label/neo4j@prod/neo4j.person":                       true,
		p + "database/neo4j@prod/neo4j CONTAINS " + p + "node-label/neo4j@prod/neo4j.tag":                          true,
		p + "database/neo4j@prod/neo4j CONTAINS " + p + "relationship-type/neo4j@prod/neo4j.knows":                 true,
		p + "database/neo4j@prod/neo4j CONTAINS " + p + "relationship-type/neo4j@prod/neo4j.works_at":              true,
		p + "relationship-type/neo4j@prod/neo4j.knows REFERENCES " + p + "node-label/neo4j@prod/neo4j.person":      true,
		p + "relationship-type/neo4j@prod/neo4j.knows REFERENCES " + p + "node-label/neo4j@prod/neo4j.employee":    true,
		p + "relationship-type/neo4j@prod/neo4j.works_at REFERENCES " + p + "node-label/neo4j@prod/neo4j.employee": true,
		p + "relationship-type/neo4j@prod/neo4j.works_at REFERENCES " + p + "node-label/neo4j@prod/neo4j.company":  true,
	}, edges)
	assert.Len(t, r.Lineage, len(edges), "no edge is sent twice")
	assert.Equal(t, []pluginsdk.ZoneBinding{{Provider: "Neo4j", Host: "graph.internal:7687", Zone: "prod"}}, r.ZoneBindings)
}

func TestDiscoverIsIdempotent(t *testing.T) {
	first, err := sourceWith(seeded()).Discover(context.Background(), baseConfig())
	require.NoError(t, err)
	second, err := sourceWith(seeded()).Discover(context.Background(), baseConfig())
	require.NoError(t, err)
	a, _ := json.Marshal(first)
	b, _ := json.Marshal(second)
	assert.JSONEq(t, string(a), string(b))
}

func TestDiscoverFailsOnAnyFailedRead(t *testing.T) {
	for _, q := range []string{nodePropertiesQuery, relPropertiesQuery, constraintsQuery, indexesQuery, graphQuery} {
		f := seeded()
		f.fail[key("neo4j", q)] = errors.New("permission denied")
		_, err := sourceWith(f).Discover(context.Background(), baseConfig())
		assert.ErrorContains(t, err, "permission denied", q)
	}
	f := seeded()
	f.fail[key(systemDatabase, databasesQuery)] = errors.New("no access to system")
	_, err := sourceWith(f).Discover(context.Background(), baseConfig())
	assert.ErrorContains(t, err, "listing databases")
}

func TestDiscoverDatabaseScope(t *testing.T) {
	f := seeded()
	f.set(systemDatabase, databasesQuery,
		row("name", "neo4j", "type", "standard", "currentStatus", "online"),
		row("name", "neo4j", "type", "standard", "currentStatus", "offline"),
		row("name", "fleet", "type", "composite", "currentStatus", "online"),
		row("name", "archive", "type", "standard", "currentStatus", "offline"),
	)

	raw := baseConfig()
	raw["databases"] = []any{"neo4j", "fleet"}
	r, err := sourceWith(f).Discover(context.Background(), raw)
	require.NoError(t, err, "a database online on one cluster member is read; a composite is skipped")
	assert.Len(t, r.Assets, 7)

	raw["databases"] = []any{"archive"}
	_, err = sourceWith(f).Discover(context.Background(), raw)
	assert.ErrorContains(t, err, `database "archive" is not online`)

	raw["databases"] = []any{"missing"}
	_, err = sourceWith(f).Discover(context.Background(), raw)
	assert.ErrorContains(t, err, `database "missing" is not on the server`)
}

func TestDiscoverKeepsTheFirstOfTwoLabelsDifferingInCase(t *testing.T) {
	f := seeded()
	f.set("neo4j", nodePropertiesQuery,
		row("nodeLabels", list("Person"), "propertyName", "name", "propertyTypes", list("String"), "mandatory", true),
		row("nodeLabels", list("person"), "propertyName", "id", "propertyTypes", list("Long"), "mandatory", true),
	)
	r, err := sourceWith(f).Discover(context.Background(), baseConfig())
	require.NoError(t, err)
	assets := byMRN(t, r)
	assert.Equal(t, "Person", *assets["mrn://asset/node-label/neo4j@prod/neo4j.person"].Name)
}

func TestUnquoteType(t *testing.T) {
	assert.Equal(t, "KNOWS", unquoteType(":`KNOWS`"))
	assert.Equal(t, "odd`name", unquoteType(":`odd``name`"))
	assert.Equal(t, "PLAIN", unquoteType("PLAIN"))
}

func TestMRNForms(t *testing.T) {
	cfg, err := loadConfig(baseConfig())
	require.NoError(t, err)
	assert.Equal(t, "mrn://asset/database/neo4j@prod/neo4j", cfg.assetMRN(typeDatabase, "neo4j"))
	assert.Equal(t, "mrn://asset/node-label/neo4j@prod/movies.person", cfg.assetMRN(typeLabel, "movies", "Person"))
	assert.Equal(t, "mrn://asset/relationship-type/neo4j@prod/movies.acted_in", cfg.assetMRN(typeRelationship, "movies", "ACTED_IN"))
}
