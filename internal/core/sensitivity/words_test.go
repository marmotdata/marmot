package sensitivity

import (
	"slices"
	"testing"
)

func TestWordsSplitsIdentifiersAndPhrases(t *testing.T) {
	for in, want := range map[string][]string{
		"first_name":       {"first", "name"},
		"firstName":        {"first", "name"},
		"First name":       {"first", "name"},
		"ip_address_count": {"ip", "address", "count"},
		"e-mail":           {"e", "mail"},
		"API_KEY":          {"api", "key"},
	} {
		if got := words(in); !slices.Equal(got, want) {
			t.Errorf("words(%q) = %v, want %v", in, got, want)
		}
	}
}

func TestSensitiveColumnNamesAreMatchedOnWholeWords(t *testing.T) {
	for name, want := range map[string]bool{
		"email":                     true,
		"customer_email":            true,
		"EmailAddress":              true,
		"e_mail":                    true,
		"phone_number":              true,
		"billing_address":           true,
		"ip_address":                true,
		"first_name":                true,
		"lastName":                  true,
		"date_of_birth":             true,
		"dob":                       true,
		"ssn":                       true,
		"national_insurance_number": true,
		"passport_no":               true,
		"salary":                    true,
		"iban":                      true,
		"account_number":            true,
		"card_number":               true,
		"password_hash":             true,
		"api_key":                   true,
		"refresh_token":             true,
		"medical_notes":             true,
		// A count or a sum says how many, not which: deliberate.
		"ip_address_count": false,
		"email_count":      false,
		"total_salary":     true,
		"salary_total":     false,
		// Not a word match.
		"emailed":     false,
		"zip":         false,
		"scorecard":   false,
		"shipped_at":  false,
		"order_id":    false,
		"status":      false,
		"name":        false,
		"description": false,
	} {
		if got := sensitiveColumnName(name); got != want {
			t.Errorf("sensitiveColumnName(%q) = %v, want %v", name, got, want)
		}
	}
}

func TestSensitiveLabelsAndText(t *testing.T) {
	for _, label := range []string{"not public, confidential", "non-EU personal data", "PII", "pii", "Personal data", "confidential", "Restricted", "GDPR"} {
		if !sensitiveLabel(label) {
			t.Errorf("%q is a sensitive label", label)
		}
	}
	for _, label := range []string{"not confidential", "Non-PII", "not personal data", "finance", "orders", "gold", "public"} {
		if sensitiveLabel(label) {
			t.Errorf("%q is not a sensitive label", label)
		}
	}
	if !sensitiveText("Holds each customer's email and phone") || !sensitiveText("Confidential: board figures") {
		t.Error("a description naming sensitive data is sensitive")
	}
	if sensitiveText("Daily order totals by region") {
		t.Error("a plain description is not")
	}
}

func TestSchemaColumnsReadsEveryShapePluginsEmit(t *testing.T) {
	cols := schemaColumns(map[string]string{
		"columns": `[{"column_name":"email","data_type":"text","comment":"contact"},{"column_name":"id","data_type":"int"}]`,
		"dbt":     `[{"name":"notes","description":"free text","tags":["pii"]}]`,
		"json":    `{"type":"object","properties":{"total":{"description":"order total"}}}`,
		"broken":  `not json`,
	})
	var names []string
	for _, c := range cols {
		names = append(names, c.Name)
	}
	if !slices.Equal(names, []string{"email", "id", "notes", "total"}) {
		t.Fatalf("columns: %v", names)
	}
	if cols[2].Labels[0] != "pii" || cols[0].Description != "contact" {
		t.Errorf("descriptions and tags come through: %+v", cols)
	}
}

func TestSensitiveReadNamesWhatMatched(t *testing.T) {
	orders := Asset{Name: "orders", Columns: []Column{{Name: "id"}, {Name: "total"}, {Name: "customer_email"}}}
	customers := Asset{Name: "customers", Columns: []Column{{Name: "id"}, {Name: "country"}}}
	for name, tc := range map[string]struct {
		t         Asset
		statement string
		columns   []string
		want      string
	}{
		"plain columns":          {orders, "SELECT id, total FROM orders", []string{"id", "total"}, ""},
		"a sensitive column":     {orders, "SELECT id, customer_email FROM orders", []string{"id", "customer_email"}, "Read orders.customer_email"},
		"an alias hides nothing": {orders, "SELECT customer_email AS e FROM orders", []string{"e"}, "Read orders.customer_email"},
		"select star":            {orders, "select * from orders", []string{"id"}, "Read orders.customer_email"},
		"a qualified star":       {orders, "SELECT o.* FROM orders o", nil, "Read orders.customer_email"},
		"count star is not":      {orders, "SELECT count(*) FROM orders", []string{"count"}, ""},
		"a sensitive result":     {Asset{Name: "events"}, "SELECT lower(x) AS email FROM events", []string{"email"}, "Read email from events"},
		"a tag":                  {Asset{Name: "orders", Tags: []string{"finance", "PII"}}, "SELECT 1", nil, "Read orders, tagged PII"},
		"a glossary term":        {Asset{Name: "orders", Terms: []string{"Personal data"}}, "SELECT 1", nil, "Read orders, marked Personal data"},
		"a description":          {Asset{Name: "leads", Description: "Inbound leads with phone numbers"}, "SELECT 1", nil, "Read leads, described as holding sensitive data"},
		"a tagged column":        {Asset{Name: "notes", Columns: []Column{{Name: "body", Labels: []string{"pii"}}}}, "SELECT body FROM notes", nil, "Read notes.body, tagged sensitive"},
		"a people table":         {customers, "SELECT country FROM customers", []string{"country"}, "Read customers.country"},
		"counting people is not": {customers, "SELECT count(*) AS customer_count FROM customers", []string{"customer_count"}, ""},
	} {
		if got := sensitiveRead(tc.t, tc.statement, tc.columns); got != tc.want {
			t.Errorf("%s: got %q, want %q", name, got, tc.want)
		}
	}
}
