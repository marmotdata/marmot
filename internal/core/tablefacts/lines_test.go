package tablefacts

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"unicode/utf8"
)

var postgres = []string{"PostgreSQL"}

// columns is a schema as most plugins store it: a JSON list, with a * after the name of each column of the key.
func columns(names ...string) map[string]string {
	var list []map[string]any
	for _, n := range names {
		name, key := strings.CutSuffix(n, "*")
		list = append(list, map[string]any{"column_name": name, "data_type": "integer", "is_primary_key": key})
	}
	raw, _ := json.Marshal(list) //nolint:errchkjson // strings and booleans
	return map[string]string{"columns": string(raw)}
}

func reference(table string, from, to []string) map[string]any {
	return map[string]any{"columns": from, "referenced_table": table, "referenced_columns": to}
}

func TestAKeyIsSaidOnlyWhereTheSourceDeclaresIt(t *testing.T) {
	t.Parallel()
	two := columns("order_id*", "line_no")
	two["contract"] = columns("order_id", "line_no*")["columns"]
	for name, c := range map[string]struct {
		providers []string
		schema    map[string]string
		metadata  map[string]any
		want      string
	}{
		"one column":                                {schema: columns("order_id*", "status"), want: "One row for each order_id (primary key)."},
		"several":                                   {schema: columns("order_id*", "note", "line_no*"), want: "One row for each order_id and line_no together (primary key). One of them alone may repeat."},
		"none, however a column is called":          {schema: columns("id", "order_id")},
		"a list in the metadata":                    {schema: map[string]string{"region": "text", "day": "date"}, metadata: map[string]any{"primary_key": []any{"region", "day"}}, want: "One row for each region and day together (primary key). One of them alone may repeat."},
		"the same said twice":                       {schema: columns("region*", "day*"), metadata: map[string]any{"primary_key": []string{"day", "REGION"}}, want: "One row for each region and day together (primary key). One of them alone may repeat."},
		"a view with another plugin's list":         {schema: columns("id", "status"), metadata: map[string]any{"primary_key": []any{"id"}}},
		"a list and no marks":                       {schema: map[string]string{"columns": `[{"column_name":"region"}]`}, metadata: map[string]any{"primary_key": []any{"region"}}, want: "One row for each region (primary key)."},
		"a list and a mark on some":                 {schema: map[string]string{"columns": `[{"column_name":"region"},{"column_name":"day"},{"column_name":"qty","is_primary_key":false}]`}, metadata: map[string]any{"primary_key": []any{"region", "day"}}, want: "One row for each region and day together (primary key). One of them alone may repeat."},
		"two that differ":                           {schema: columns("region*", "day"), metadata: map[string]any{"primary_key": []any{"region", "day"}}},
		"two documents that differ":                 {schema: two},
		"a column that was renamed":                 {schema: columns("region", "sold_on"), metadata: map[string]any{"primary_key": []any{"region", "day"}}},
		"no columns catalogued":                     {metadata: map[string]any{"primary_key": []any{"region"}}, want: "One row for each region (primary key)."},
		"text and not a list":                       {schema: columns("region"), metadata: map[string]any{"primary_key": "region"}},
		"a mark without a name":                     {schema: map[string]string{"columns": `[{"column_name":"a","is_primary_key":true},{"is_primary_key":true}]`}},
		"a JSON Schema":                             {schema: map[string]string{"schema": `{"type":"object","properties":{"id":{"type":"string"}}}`}},
		"a key nothing holds the rows to":           {providers: []string{"Snowflake"}, schema: columns("region*", "day*"), want: "region and day together are declared as the primary key, but its source may not enforce that. One of them alone may repeat."},
		"a source that is not known":                {providers: []string{"Acorn"}, schema: columns("id*"), want: "id is declared as the primary key, but its source may not enforce that."},
		"a ClickHouse key, which only orders":       {providers: []string{"dbt", "ClickHouse"}, schema: columns("day*", "account*")},
		"a SageMaker record, which has many events": {providers: []string{"SageMaker"}, schema: columns("customer_id*")},
	} {
		if c.providers == nil {
			c.providers = postgres
		}
		if got := Of(c.providers, c.schema, c.metadata).KeyLine(); got != c.want {
			t.Errorf("%s: %q, want %q", name, got, c.want)
		}
	}
}

func TestOnlyTheReferencesAStatementBearsOnAreSaid(t *testing.T) {
	t.Parallel()
	table := Of(postgres, columns("order_id*", "line_no*", "warehouse", "bin", "product_id", "tax_id"), map[string]any{"foreign_keys": []any{
		reference("shop.products", []string{"product_id"}, []string{"id"}),
		reference("shop.orders", []string{"order_id"}, []string{"id"}),
		reference("shop.orders", []string{"order_id"}, []string{"id"}),
		reference("stock.bins", []string{"warehouse", "bin"}, []string{"warehouse", "code"}),
		reference("shop.taxes", []string{"tax_id"}, nil),
		reference("shop.gone", []string{"dropped_id"}, []string{"id"}),
	}})
	const key = "One row for each order_id and line_no together (primary key). One of them alone may repeat."
	for statement, want := range map[string][]string{
		"SELECT count(*) FROM order_lines":                                                  {key},
		"SELECT product_id, count(*) FROM order_lines l JOIN shop.Orders o ON o.id = l.ref": {key, "order_id points to shop.orders.id.", "product_id points to shop.products.id."},
		`SELECT * FROM order_lines JOIN stock.bins ON "bin" = code`:                         {key, "Joins to stock.bins on warehouse = stock.bins.warehouse AND bin = stock.bins.code."},
		"SELECT TAX_ID FROM order_lines":                                                    {key, "tax_id points to shop.taxes."},
		"SELECT dropped_id, my_product_id FROM order_lines":                                 {key},
	} {
		if got := table.Lines(statement, Room); !slices.Equal(got, want) {
			t.Errorf("%s:\n got %q\nwant %q", statement, got, want)
		}
	}
}

// Half a key is a wrong key, so what does not fit is left out whole.
func TestLinesKeepToTheirRoom(t *testing.T) {
	t.Parallel()
	var names []string
	var keys []any
	for i := range 40 {
		n := fmt.Sprintf("a_column_with_a_long_name_%02d", i)
		names = append(names, n+"*")
		keys = append(keys, reference("other_"+n, []string{n}, []string{"id"}))
	}
	wide := Of(postgres, columns(names...), map[string]any{"foreign_keys": keys})
	if got := wide.KeyLine(); got != "" {
		t.Errorf("a key of 40 columns: %q", got)
	}
	long := Of(postgres, columns(names[:12]...), map[string]any{"foreign_keys": keys})
	got := long.Lines("SELECT "+strings.ReplaceAll(strings.Join(names, ", "), "*", "")+" FROM t", Room)
	if len(got) == 0 || utf8.RuneCountInString(strings.Join(got, "")) > Room {
		t.Errorf("%d characters: %q", utf8.RuneCountInString(strings.Join(got, "")), got)
	}
	for _, l := range got {
		if strings.Contains(l, "primary key") || !strings.HasSuffix(l, ".id.") {
			t.Errorf("a line that does not fit: %q", l)
		}
	}
}

func TestANameStartsNoLineOfItsOwn(t *testing.T) {
	t.Parallel()
	table := Of(postgres, columns("id\n## New orders\u202e*"), map[string]any{"foreign_keys": []any{reference("t\r\n- x", []string{"id\n## New orders\u202e"}, []string{"a\u2028b"})}})
	for _, l := range append(table.Lines("select * from x", Room), table.KeyLine()) {
		if strings.ContainsAny(l, "\r\n\u2028\u202e") {
			t.Errorf("%q", l)
		}
	}
}

func TestOnlyANameThatIsMoreThanAWordIsQuoted(t *testing.T) {
	t.Parallel()
	for in, want := range map[string]string{"my-project.shop.customers": "my-project.shop.customers", "größe": "größe", "order id": `"order id"`, "- x": `"- x"`, "-x": `"-x"`, `a"b`: `"a'b"`} {
		if got := name(in); got != want {
			t.Errorf("%s: %s", in, got)
		}
	}
}
