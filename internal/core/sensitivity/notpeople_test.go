package sensitivity

import (
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assetdetail"
)

func TestWhatHasAWholeTableHeldIsNamed(t *testing.T) {
	for _, c := range []struct {
		of       Asset
		by, what string
	}{
		{Asset{Name: "orders", Tags: []string{"shop", "pii"}, Description: "Confidential."}, "tag", "pii"},
		{Asset{Name: "orders", Terms: []string{"Personal data"}}, "term", "Personal data"},
		{Asset{Name: "orders", Description: "Confidential. Ask before you use it."}, "description", ""},
		{Asset{Name: "orders", Description: "PostgreSQL table shop.orders in database shop"}, "", ""},
	} {
		if by, what := c.of.MarkedBy(); by != c.by || what != c.what {
			t.Errorf("%+v: held by %q %q", c.of, by, what)
		}
	}
}

// Only the sentence a plugin makes from the name is lifted with the name. What a person or a comment in the database says holds, however like it, and so does a word that stands for sensitive data in itself.
func TestWhatOnlyATablesNameHoldsIsLifted(t *testing.T) {
	for _, c := range []struct {
		name, description, person string
		by                        string
		lifted                    bool
	}{
		{name: "medical_devices", description: "PostgreSQL table shop.medical_devices in database shop", by: "name", lifted: true},
		{name: "medical_devices", description: "BigQuery external table shop.medical_devices in project acme-1", by: "name", lifted: true},
		{name: "medical_devices", description: "RisingWave materialized view public.medical_devices in database dev", by: "name", lifted: true},
		{name: "medical_devices", description: "MongoDB collection shop.medical_devices", by: "name", lifted: true},
		{name: "medical_devices", description: "Elasticsearch index medical_devices in cluster logs", by: "name", lifted: true},
		{name: "medical_devices", description: "PostgreSQL table shop.medical_devices in database shop", person: "What we rent out", by: "name", lifted: true},
		{name: "medical_devices", description: "PostgreSQL table shop.medical_devices in database shop", person: "Devices and the medical history of who wears them", by: "description"},
		{name: "medical_devices", description: "PostgreSQL table shop.medical_devices in database shop", person: "Confidential", by: "description"},
		{name: "medical_devices", description: "PostgreSQL table shop.medical_devices in database medical", by: "description"},
		{name: "medical_devices", description: "PostgreSQL table medical.medical_devices in database shop", by: "description"},
		{name: "devices", description: "PostgreSQL table medical.devices in database shop", by: "description"},
		{name: "medical_devices", description: "Medical devices and who wears them", by: "description"},
		{name: "medical_devices", description: "Our table medical_devices", by: "description"},
		{name: "payroll", description: "HR staff table payroll", by: "description"},
		{name: "health", description: "Ward 4 nurses table ann.lee.health", by: "description"},
		{name: "wages", description: "Real names table wages", by: "description"},
		{name: "medical_devices", description: "MySQL table shop.medical_devices in database shop", by: "description"},
		{name: "medical_devices", description: "PostgreSQL table shop.medical_devices in database shop. Never leaves the ward", by: "description"},
		{name: "medical_devices", description: "PostgreSQL table shop.medical_devices_2026 in database shop", by: "description"},
		{name: "medical", description: "The medical history of a patient", by: "description"},
		{name: "salaries", description: "PostgreSQL table shop.salaries in database shop", by: "name", lifted: true},
		{name: "app_secrets", description: "PostgreSQL table shop.app_secrets in database shop", by: "name"},
		{name: "medical_api_tokens", description: "PostgreSQL table shop.medical_api_tokens in database shop", by: "name"},
		{name: "bank_account", description: "PostgreSQL table shop.bank_account in database shop", by: "name"},
		{name: "pii_export", description: "PostgreSQL table shop.pii_export in database shop", by: "name"},
		{name: "confidential_medical", description: "PostgreSQL table shop.confidential_medical in database shop", by: "name"},
		{name: "medical_devices", description: "PostgreSQL table confidential.medical_devices in database shop", by: "description"},
	} {
		of := asset.Asset{Name: &c.name, Description: &c.description, Providers: []string{"PostgreSQL"}, Schema: map[string]string{"columns": `[{"column_name":"maker","data_type":"text"},{"column_name":"email","data_type":"text"}]`}}
		for _, provider := range []string{"BigQuery", "RisingWave", "MongoDB", "Elasticsearch"} {
			if strings.HasPrefix(c.description, provider) {
				of.Providers = []string{"dbt", provider}
			}
		}
		if c.person != "" {
			of.UserDescription = &c.person
		}
		a := Describe(&of, nil, nil)
		if by, _ := a.MarkedBy(); by != c.by {
			t.Errorf("%s, %q, %q: held by %q", c.name, c.description, c.person, by)
		}
		if a.HeldByName() != c.lifted || a.RowsHeld() != c.lifted || !a.ColumnHeld("maker") || !a.ReadHeld("maker") {
			t.Errorf("%s, %q, %q: held by name %v, rows %v", c.name, c.description, c.person, a.HeldByName(), a.RowsHeld())
		}
		if !a.Heed(assetdetail.NotPeople{Name: c.name, Signs: a.SignsOfPeople()}) {
			t.Fatalf("%s isn't heeded", c.name)
		}
		if held := !c.lifted; a.ColumnHeld("maker") != held || a.ReadHeld("maker") != held || markedWhole(*a) != held {
			t.Errorf("%s, %q, %q: a column still held %v, a read of it %v", c.name, c.description, c.person, a.ColumnHeld("maker"), a.ReadHeld("maker"))
		}
		if !a.ColumnHeld("email") || !a.ReadHeld("email") {
			t.Errorf("%s: a column that's personal by its own name is lifted", c.name)
		}
	}
}

// Whoever said it of a table was shown its name and not those of its partitions, some of which come later.
func TestAPartitionsNameIsLiftedOnlyWhereItSaysNoMoreThanItsTables(t *testing.T) {
	describe := func(name string) *Asset {
		description := "PostgreSQL table shop." + name + " in database shop"
		return Describe(&asset.Asset{Name: &name, Description: &description, Providers: []string{"PostgreSQL"}, Schema: map[string]string{"columns": `[{"column_name":"maker","data_type":"text"}]`}}, nil, nil)
	}
	for _, c := range []struct {
		partition, table string
		held             bool
	}{
		{"medical_devices_2026", "medical_devices", false},
		{"user_events_2026", "user_events", false},
		{"user_events_medical", "user_events", true},
		{"salaries", "user_events", true},
		{"staff_passwords", "user_events", true},
		{"medical_devices_salaries", "medical_devices", true},
		{"medical_records", "medical_devices", true},
		{"payroll", "pay", true},
		{"password_2026", "pass", true},
		{"health_payroll", "health_pay", true},
	} {
		said := assetdetail.NotPeople{Name: c.table, OfTable: true, TableSchema: map[string]string{"columns": `[{"column_name":"maker","data_type":"text"}]`}}
		part := describe(c.partition)
		part.Heed(said)
		if part.ReadHeld("maker") != c.held {
			t.Errorf("%s of %s by itself: held %v", c.partition, c.table, !c.held)
		}
		for _, first := range []bool{true, false} {
			table := describe(c.table)
			said.OfTable = false
			if first {
				table.Heed(said)
				table.AddPartition(describe(c.partition))
			} else {
				table.AddPartition(describe(c.partition))
				table.Heed(said)
			}
			if table.ReadHeld("maker") != c.held {
				t.Errorf("%s in what %s holds: held %v", c.partition, c.table, !c.held)
			}
		}
	}
}
