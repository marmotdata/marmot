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
		"phone1":           {"phone", "1"},
		"2faSecret":        {"2", "fa", "secret"},
		"Teléfono_Straße":  {"telefono", "strasse"},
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

func TestPlainWordsForPayAndContactDetails(t *testing.T) {
	for name, want := range map[string]bool{
		"pay": true, "employee.pay": true, "base_pay": true, "grossPay": true, "pay_rate": true, "compensation": true, "yearly_bonus": true,
		"tel": true, "homeTel": true, "PHONENUMBER": true, "postal_code": true, "street": true, "addr_line_1": true, "contact_name": true,
		"fname": true, "middle_name": true, "marital_status": true, "email1": true, "NetPay": true, "payload.pay.amount": true, "pwd": true,
		"sueldo_bruto": true, "teléfono_movil": true, "fecha_nacimiento": true, "Gehalt": true, "straße": true, "geburtsdatum": true,
		"salaire_brut": true, "prénom": true, "mot_de_passe": true, "salário": true, "endereco": true, "cpf": true,
		// Near to them and harmless
		"pay_method": false, "pay_date": false, "can_pay": false, "days_to_pay": false, "commission_pct": false, "net_income": false, "bonus_points": false,
		"street_lighting_zone": false, "zip_file_name": false, "cell_count": false, "contact_form_id": false, "staff_count": false, "account_type": false, "gl_acct_no": false,
		"direccion": true, "direccion_almacen": false,
		"metodo_pago": false, "nombre_producto": false, "zahlungsart": false, "lohnkosten_projekt": false, "nom_produit": false, "mode_paiement": false, "tipo_cartao": false,
	} {
		if got := sensitiveColumnName(name); got != want {
			t.Errorf("sensitiveColumnName(%q) = %v, want %v", name, got, want)
		}
	}
	for name, want := range map[string]bool{
		"staff": true, "hr_staff": true, "staff_members": true, "payroll": true, "dim_student": true, "clients": true, "empleados": true, "Mitarbeiter": true, "employés": true, "funcionarios": true,
		"client_configs": false, "staff_incidents": false, "payroll_calendar": false, "student_discounts": false, "lead_times": false, "candidate_keywords": false, "orders": false, "kundengruppen": false, "categorias_cliente": false,
	} {
		if got := personTable(name); got != want {
			t.Errorf("personTable(%q) = %v, want %v", name, got, want)
		}
	}
	for text, want := range map[string]bool{
		"Gross pay before tax": true, "Remuneration of board members": true,
		"How the customer chose to pay": false, "Compensation for late deliveries": false, "Nationality of the vessel": false, "Shipping rates per postal code zone": false, "Adresse de l'entrepôt": false,
	} {
		if got := sensitiveText(text); got != want {
			t.Errorf("sensitiveText(%q) = %v, want %v", text, got, want)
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
		if got := sensitiveRead(tc.t, tc.statement, tc.columns, false); got != tc.want {
			t.Errorf("%s: got %q, want %q", name, got, tc.want)
		}
	}
}
