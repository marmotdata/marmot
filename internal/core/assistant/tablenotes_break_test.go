package assistant

import (
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/assetdetail"
	"github.com/marmotdata/marmot/internal/core/tablefacts"
)

// What a table's owners say of how to count it is what the note is for, and this one is well inside what the note had room for before anything was added.
func TestHowToSumATableIsNotCutForItsKey(t *testing.T) {
	const rule = "Sum only rows whose record_type is Usage."
	about := "Each line of the cloud bill, as the provider sends it every night. A line is a charge, a credit, a tax or a rounding correction, and credits come as negative amounts that net off a charge of an earlier day. Lines of the current month change until the invoice is final on the fifth working day. Costs are in the currency of the billing account. " + rule
	a := &noteAsset{Name: "billing_lines", UserDescription: about,
		Schema:           map[string]string{"columns": `[{"column_name":"invoice_id","is_primary_key":true},{"column_name":"line_no","is_primary_key":true},{"column_name":"account_id"},{"column_name":"cost"}]`},
		Metadata:         map[string]any{"foreign_keys": []any{map[string]any{"columns": []any{"account_id"}, "referenced_table": "billing.accounts", "referenced_columns": []any{"id"}}}},
		FieldAnnotations: []assetdetail.FieldAnnotation{{Path: "cost", Description: new("Before tax and after discounts, in the currency of the billing account.")}}}
	const statement = "SELECT sum(cost) FROM billing_lines WHERE account_id = 7"
	if !strings.Contains(a.note(statement), rule) {
		t.Fatal("the rule was meant to be there without the facts")
	}
	if note := a.note(statement, a.facts(false).Lines(statement, tablefacts.Room)...); !strings.Contains(note, rule) {
		t.Errorf("the note lost how to sum the table:\n%s", note)
	}
}
