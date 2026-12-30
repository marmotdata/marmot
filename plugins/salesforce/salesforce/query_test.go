package salesforce

import (
	"context"
	"net/http"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadOnlyQuery(t *testing.T) {
	for _, ok := range []string{
		"SELECT Id FROM Account",
		"  select Id, Name from Account where Name = 'FOR UPDATE' limit 5",
		"SELECT Id FROM Account WHERE Name = 'it\\'s; fine'",
		"SELECT FIELDS(STANDARD) FROM Account LIMIT 10",
		"SELECT Name, (SELECT LastName FROM Contacts) FROM Account",
		"SELECT Id FROM Account WHERE Name = 'Zoë\u00a0AG'",
	} {
		_, err := readOnlyQuery(ok)
		assert.NoError(t, err, ok)
	}
	for stmt, want := range map[string]string{
		"SELECT Id FROM Account FOR UPDATE":                         "FOR UPDATE",
		"SELECT Id FROM Account LIMIT 1 FOR VIEW":                   "FOR VIEW",
		"SELECT Id FROM Account LIMIT 1 for   reference":            "FOR REFERENCE",
		"SELECT Title FROM FAQ__kav WHERE Id = 'x' UPDATE VIEWSTAT": "UPDATE VIEWSTAT",
		"SELECT Title FROM FAQ__kav UPDATE TRACKING":                "UPDATE TRACKING",
		"SELECT Id FROM Account LIMIT 1FOR VIEW":                    "FOR VIEW",
		"SELECT Id FROM Account LIMIT 1 FOR\u00a0VIEW":              "outside a string",
		"SELECT Id FROM Account LIMIT 1 FOR\vVIEW":                  "outside a string",
		"SELECT Id FROM Account; SELECT Id FROM Contact":            "semicolons",
		"FIND {acme} RETURNING Account":                             "only a single SOQL SELECT",
		"SELECT Id FROM Account WHERE Name = 'open":                 "not closed",
	} {
		_, err := readOnlyQuery(stmt)
		if assert.Error(t, err, stmt) {
			assert.Contains(t, err.Error(), want, stmt)
		}
	}
}

func TestPlanQuery(t *testing.T) {
	f := newFake(t)
	s := f.source()
	cfg := f.config(nil)
	for stmt, want := range map[string]struct {
		object     string
		incomplete bool
	}{
		"SELECT Id, Name FROM Account WHERE Industry = 'Banking'":           {"account", false},
		"SELECT Id, Account.Name FROM Contact":                              {"contact", true},
		"SELECT Name, (SELECT LastName FROM Contacts) FROM Account":         {"account", true},
		"SELECT Id FROM Account WHERE Id IN (SELECT AccountId FROM Case)":   {"account", true},
		"SELECT TYPEOF What WHEN Account THEN Name END FROM Event":          {"event", true},
		"SELECT Id, Account . Name FROM Contact":                            {"contact", true},
		"SELECT Id FROM Event WHERE CreatedDate > 2026-01-01T00:00:00.000Z": {"event", false},
		"SELECT Id FROM Invoice__c WHERE Total__c > 1.5":                    {"invoice__c", false},
	} {
		plan, err := s.PlanQuery(context.Background(), cfg, pluginsdk.QueryRequest{Statement: stmt})
		require.NoError(t, err, stmt)
		assert.Equal(t, []string{"mrn://asset/table/salesforce@acme/" + want.object}, plan.ReferencedMRNs, stmt)
		assert.Equal(t, want.incomplete, plan.Incomplete, stmt)
	}
	// Planning makes no call to Salesforce, not even a sign-in.
	assert.Empty(t, f.log)

	_, err := s.PlanQuery(context.Background(), cfg, pluginsdk.QueryRequest{Statement: "SELECT Id FROM Account FOR UPDATE"})
	require.Error(t, err)
}

func TestExecuteQuery(t *testing.T) {
	f := newFake(t)
	soql := "SELECT Id, Name, Account.Name, Account.Owner.Name FROM Contact"
	f.on(http.MethodGet, apiPrefix+"/query/", soql, 200, map[string]any{"totalSize": 3, "done": false, "nextRecordsUrl": apiPrefix + "/query/01gNEXT-2000", "records": []any{
		map[string]any{"attributes": map[string]any{"type": "Contact"}, "Id": "003A", "Name": "Ana", "Account": nil},
		map[string]any{"attributes": map[string]any{"type": "Contact"}, "Id": "003B", "Name": "Bo", "Account": map[string]any{"attributes": map[string]any{"type": "Account"}, "Name": "Acme", "Owner": map[string]any{"Name": "Kim"}}},
	}})
	f.on(http.MethodGet, apiPrefix+"/query/01gNEXT-2000", "", 200, map[string]any{"totalSize": 3, "done": true, "records": []any{
		map[string]any{"attributes": map[string]any{"type": "Contact"}, "Id": "003C", "Name": "Cy", "Account": map[string]any{"Name": "Globex", "Owner": nil}},
	}})
	var chunks []pluginsdk.QueryResultChunk
	err := f.source().ExecuteQuery(context.Background(), f.config(nil), pluginsdk.QueryRequest{Statement: soql}, func(c pluginsdk.QueryResultChunk) error {
		chunks = append(chunks, c)
		return nil
	})
	require.NoError(t, err)
	require.Len(t, chunks, 1)
	var cols []string
	for _, c := range chunks[0].Columns {
		cols = append(cols, c.Name)
	}
	assert.Equal(t, []string{"Id", "Name", "Account.Name", "Account.Owner.Name"}, cols)
	assert.Equal(t, [][]any{
		{"003A", "Ana", nil, nil},
		{"003B", "Bo", "Acme", "Kim"},
		{"003C", "Cy", "Globex", nil},
	}, chunks[0].Rows)

	// MaxRows stops reading pages once it is reached.
	f.log = nil
	chunks = nil
	err = f.source().ExecuteQuery(context.Background(), f.config(nil), pluginsdk.QueryRequest{Statement: soql, MaxRows: 1}, func(c pluginsdk.QueryResultChunk) error {
		chunks = append(chunks, c)
		return nil
	})
	require.NoError(t, err)
	assert.Len(t, chunks[0].Rows, 1)
	assert.Empty(t, f.calls(http.MethodGet, apiPrefix+"/query/01gNEXT-2000"))
}

func TestExecuteCountQuery(t *testing.T) {
	f := newFake(t)
	soql := "SELECT COUNT() FROM Case WHERE IsClosed = false"
	f.on(http.MethodGet, apiPrefix+"/query/", soql, 200, map[string]any{"totalSize": 42, "done": true, "records": []any{}})
	var got pluginsdk.QueryResultChunk
	err := f.source().ExecuteQuery(context.Background(), f.config(nil), pluginsdk.QueryRequest{Statement: soql}, func(c pluginsdk.QueryResultChunk) error {
		got = c
		return nil
	})
	require.NoError(t, err)
	assert.Equal(t, []pluginsdk.QueryColumn{{Name: "count"}}, got.Columns)
	assert.Equal(t, [][]any{{42}}, got.Rows)
}

func TestFetchSampleData(t *testing.T) {
	f := newFake(t)
	f.query("SELECT Id, Name, Industry, ParentId, OwnerId FROM Account LIMIT 10",
		map[string]any{"attributes": map[string]any{"type": "Account"}, "Id": "001A", "Name": "Acme", "Industry": "Retail", "ParentId": nil, "OwnerId": "005A"})
	asset := &pluginsdk.Asset{Type: "Table", Metadata: map[string]any{"object_name": "Account"}}
	cols, rows, err := f.source().FetchSampleData(context.Background(), f.config(nil), asset)
	require.NoError(t, err)
	assert.Equal(t, []string{"Id", "Name", "Industry", "ParentId", "OwnerId"}, cols)
	assert.Equal(t, [][]any{{"001A", "Acme", "Retail", nil, "005A"}}, rows)

	_, _, err = f.source().FetchSampleData(context.Background(), f.config(nil), &pluginsdk.Asset{Type: "Document"})
	require.Error(t, err)
	_, _, err = f.source().FetchSampleData(context.Background(), f.config(nil), &pluginsdk.Asset{Type: "Table", Metadata: map[string]any{"object_name": "Account FROM x"}})
	require.Error(t, err)
}

func TestSOQLString(t *testing.T) {
	assert.Equal(t, `'it\'s a \\ test\n'`, soqlString("it's a \\ test\n"))
}
