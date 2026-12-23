package assistant

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/marmotdata/marmot/internal/core/llm"
)

// keyedAsset is a table as the API answers it, with a * after the name of each column of its key.
func keyedAsset(t *testing.T, id, mrn, name string, metadata map[string]any, columns ...string) string {
	t.Helper()
	var list []map[string]any
	for _, c := range columns {
		column, key := strings.CutSuffix(c, "*")
		list = append(list, map[string]any{"column_name": column, "data_type": "integer", "is_primary_key": key})
	}
	cols, err := json.Marshal(list)
	if err != nil {
		t.Fatal(err)
	}
	a, err := json.Marshal(map[string]any{"id": id, "mrn": mrn, "name": name, "providers": []string{"PostgreSQL"}, "metadata": metadata, "schema": map[string]string{"columns": string(cols)}})
	if err != nil {
		t.Fatal(err)
	}
	return string(a)
}

// noteBeside is what the model reads of the tables beside a query's result, for tables by their MRNs and as the API answers them.
func noteBeside(t *testing.T, statement string, tables map[string]string) string {
	t.Helper()
	var result llm.ToolResult
	h := newHarness(t, PlanLimits{},
		calls(call("q1", "query_data", queryIn{Source: "shop", Statement: statement})),
		func(turn llm.Turn) *llm.Reply {
			result = turn.Results[0]
			return answer("Done.")
		}, answer("Done."))
	h.api.get = map[string]string{}
	read := "# Query result: 1 row(s)\n\n| n |\n| --- |\n| 7 |\n\n## What the catalog says about the tables read\n\n"
	for mrn, a := range tables {
		var asset struct{ ID, Name string }
		if err := json.Unmarshal([]byte(a), &asset); err != nil {
			t.Fatal(err)
		}
		read += fmt.Sprintf("- **%s** (Table) · `%s`\n", asset.Name, mrn)
		h.api.get[resolvePath(mrn)] = `{"kind":"asset","id":"` + asset.ID + `","mrn":"` + mrn + `"}`
		h.api.get["/api/v1/assets/"+asset.ID] = a
	}
	h.api.mcp = queryServer(read)
	ask(t, h, "", "How many?")
	_, note, _ := strings.Cut(result.Content, tableNoteHeading)
	return note
}

func TestAResultSaysWhatOneRowIsAndWhatItsColumnsPointTo(t *testing.T) {
	const lines = "mrn://table/postgresql/shop.public.order_lines"
	note := noteBeside(t, "SELECT count(*) AS n FROM order_lines WHERE product_id = 4", map[string]string{lines: keyedAsset(t, "lines", lines, "order_lines", map[string]any{
		"comment": "What each order holds.",
		"foreign_keys": []any{
			map[string]any{"columns": []string{"order_id"}, "referenced_table": "public.orders", "referenced_columns": []string{"id"}},
			map[string]any{"columns": []string{"product_id"}, "referenced_table": "public.products", "referenced_columns": []string{"id"}},
		},
	}, "order_id*", "line_no*", "product_id", "qty")})
	want := "- order_lines: What each order holds.\n  One row for each order_id and line_no together (primary key). One of them alone may repeat.\n  product_id points to public.products.id.\n"
	if !strings.HasPrefix(note, want) {
		t.Errorf("the note is\n%s\nwant\n%s", note, want)
	}
	if strings.Contains(note, "public.orders") {
		t.Errorf("it says what the statement has no use for:\n%s", note)
	}
}

// Without its schema a table's key would be read as that of the other.
func TestTwoTablesOfOneNameAreToldApart(t *testing.T) {
	const shop, archive = "mrn://table/postgresql/db.shop.orders", "mrn://table/postgresql/db.archive.orders"
	note := noteBeside(t, "SELECT count(*) AS n FROM shop.orders o JOIN archive.orders a ON a.id = o.id", map[string]string{
		shop:    keyedAsset(t, "a", shop, "orders", nil, "id*"),
		archive: keyedAsset(t, "b", archive, "orders", nil, "id*", "version*"),
	})
	for _, want := range []string{"- db.shop.orders\n  One row for each id (primary key).", "- db.archive.orders\n  One row for each id and version together (primary key)."} {
		if !strings.Contains(note, want) {
			t.Errorf("it lacks %q:\n%s", want, note)
		}
	}
}

func TestAFailedStatementHearsTheKeyAndEachReferenceOnce(t *testing.T) {
	a := &noteAsset{Name: "orders", Schema: map[string]string{"columns": `[{"column_name":"id","is_primary_key":true},{"column_name":"customer_id"}]`},
		Metadata: map[string]any{"foreign_keys": []any{map[string]any{"columns": []any{"customer_id"}, "referenced_table": "customers", "referenced_columns": []any{"id"}}}}}
	if got := a.facts("select customer_id from orders", true); len(got) != 1 || got[0] != "One row for each id (primary key)." {
		t.Errorf("facts = %q", got)
	}
}

func TestFactsTakeTheirRoomFromTheDescription(t *testing.T) {
	a := &noteAsset{Name: "orders", Description: strings.Repeat("Read the handbook first. ", 60), Schema: map[string]string{"columns": `[{"column_name":"id","is_primary_key":true},{"column_name":"at","comment":"In UTC."}]`}}
	note := a.note("select at from orders", a.facts("select at from orders", false)...)
	if n := utf8.RuneCountInString(note); n > maxNoteRunes+1 {
		t.Errorf("%d characters", n)
	}
	for _, want := range []string{"Read the handbook", "In UTC.", "One row for each id (primary key)."} {
		if !strings.Contains(note, want) {
			t.Errorf("it lacks %q: %s", want, note)
		}
	}
}
