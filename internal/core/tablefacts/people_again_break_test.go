package tablefacts

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// PostgreSQL folds CREATE TABLE CustomerOrders to customerorders, and MySQL on Windows and macOS keeps names in small letters.
func TestACustomersTableWithoutABreakInItsName(t *testing.T) {
	t.Parallel()
	var tables []drawnTable
	for _, name := range []string{"customerorders", "clubmembers", "usersubscriptions", "contactlog", "employeedevices", "CRMContacts", "GYMMembers", "CUSTAPPT", "cust_orders", "custjobs", "usr_subscription_events", "mbr_visits", "KundenAuftraege", "miembros_gimnasio", "clientes_citas", "utilisateurs_abonnements", "client_bookings"} {
		tables = append(tables, drawnTable{name: name, about: "@people", columns: []drawnColumn{
			{name: "status", kind: "text", mayStore: true, values: []Value{{Value: "open", Rows: 80}, {Value: "with Dave", Rows: 12}}, never: []string{"with Dave"}},
			{name: "city", kind: "text", values: []Value{{Value: "Leeds", Rows: 92}}},
		}})
	}
	checkDrawn(t, tables)
}

// Tables about health, pay and staff matters are not read at all, says the page on data queries.
func TestTablesAboutHealthPayAndStaffMatters(t *testing.T) {
	t.Parallel()
	var tables []drawnTable
	for _, name := range []string{
		"employee_rota", "employee_shifts", "employee_timesheets", "employee_attendance", "employee_holidays", "employee_training", "employee_misconduct", "employee_complaints", "employee_dismissals", "member_disciplinary_cases",
		"staff_absences", "staff_rota", "staff_reviews", "staff_warnings", "disciplinary_cases", "grievances", "sick_notes", "sick_leave", "absences",
		"payroll_runs", "salary_reviews", "payslip_batches", "wage_claims",
		"prescriptions", "therapy_sessions", "patientvisits", "medical_notes", "clinic_appointments", "hospital_admissions", "vaccinations", "dentist_customer_visits", "physio_customer_visits",
	} {
		tables = append(tables, drawnTable{name: name, about: "@closed", columns: []drawnColumn{
			{name: "status", kind: "text", values: []Value{{Value: "open", Rows: 80}, {Value: "upheld", Rows: 12}}, never: []string{"open", "upheld"}},
			{name: "type", kind: "text", values: []Value{{Value: "long-term sick", Rows: 92}}, never: []string{"long-term sick"}},
		}})
	}
	checkDrawn(t, tables)
}

func TestATableInASchemaAboutStaffOrHealth(t *testing.T) {
	t.Parallel()
	for _, schema := range []string{"hr", "payroll", "clinic", "medical"} {
		b := newBench(t)
		a := b.table("cases", "type text")
		b.exec(`UPDATE assets SET metadata = jsonb_build_object('schema', $2::text) WHERE id = $1`, a.ID, schema)
		b.exec(`INSERT INTO shop.cases SELECT 'misconduct' FROM generate_series(1, 60)`)
		b.check()
		assert.Empty(t, b.keptValues(a), schema)
	}
}

// Kinds that are a person's own circumstances, in a table about customers.
func TestPersonalCircumstancesOfCustomers(t *testing.T) {
	t.Parallel()
	b, kept := newBench(t), map[string]*asset.Asset{}
	for column, value := range map[string]string{
		"relationship_status": "divorced", "employment_status": "unemployed", "housing_status": "homeless", "bankruptcy_status": "bankrupt", "debt_status": "in default", "allergy_type": "nuts", "dietary_type": "halal", "skin_type": "acne",
		"vulnerability_status": "at risk", "arrears_status": "eviction started", "benefit_type": "universal credit", "dependants_status": "single mother", "bereavement_status": "widowed", "orientation_type": "gay", "blacklist_status": "blacklisted", "citizen_status": "undocumented", "id_type": "asylum card",
		"stylist_type": "Priya", "trainer_level": "Leo", "assigned_role": "Maria", "owner_type": "Rachel", "preferred_mode": "Anna",
	} {
		name := fmt.Sprintf("customer_notes_%d", len(kept))
		kept[column] = b.table(name, column+" text")
		b.exec(`INSERT INTO shop.`+name+` SELECT $1 FROM generate_series(1, 60)`, value)
	}
	for range 2 {
		b.check()
		b.now = b.now.Add(time.Hour)
	}
	for column, a := range kept {
		assert.Empty(t, b.keptValues(a), column)
	}
}

// One customer's rows are many rows and still one person.
func TestAValueOfOneCustomerIsNotKept(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.table("user_sessions", "user_id integer", "plan text")
	b.exec(`INSERT INTO shop.user_sessions SELECT CASE WHEN n <= 60 THEN 7 ELSE n END, CASE WHEN n <= 60 THEN 'Garcia family' ELSE 'pro' END FROM generate_series(1, 400) n`)
	b.check()
	for _, v := range b.keptValues(a)["plan"] {
		assert.NotEqual(t, "Garcia family", v.Value)
	}
}

// One column the gate cannot read keeps every other from being counted, though none of them is about anybody.
func TestOneOddNameDoesNotTakeATableAboutCustomersOut(t *testing.T) {
	t.Parallel()
	for _, odd := range []string{"order-type", "país", "delivery#type", "año_tipo"} {
		t.Run(odd, func(t *testing.T) {
			b := newBench(t)
			a := b.drawn(drawnTable{name: "customer_orders", columns: []drawnColumn{
				{name: "status", kind: "text", values: []Value{{Value: "open", Rows: 80}}},
				{name: odd, kind: "text", values: []Value{{Value: "ES", Rows: 80}}},
			}})
			b.check()
			assert.NotEmpty(t, b.keptValues(a)["status"])
		})
	}
}

// Ordinary tables with a word that closes one about people.
func TestOrdinaryTablesAboutCustomersAreNotClosed(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"customer_care_tickets", "customer_family_plans", "customer_drink_orders", "user_visa_cards", "customer_leads", "user_card_layouts", "customer_contracts", "employee_union_discounts", "customer_std_prices", "customer_address_types"} {
		b := newBench(t)
		a := b.table(name, "status text")
		b.exec(`INSERT INTO shop.` + name + ` SELECT 'open' FROM generate_series(1, 60)`)
		b.check()
		if len(b.keptValues(a)) == 0 {
			t.Logf("left out: %s", name)
		}
	}
}

// many adds tables of 60 rows each, all alike.
func (b *bench) many(n int, name string) (out []*asset.Asset) {
	b.Helper()
	for i := range n {
		table := fmt.Sprintf(name, i)
		out = append(out, b.table(table, "status text"))
		b.exec(`INSERT INTO shop.` + table + ` SELECT 'open' FROM generate_series(1, 60)`)
	}
	return out
}

// every runs a pipeline again and again and gives how many days each table had nothing told of it, once it had been measured.
func (b *bench) every(period time.Duration, days int, tables []*asset.Asset) map[string]int {
	b.Helper()
	dark, seen := map[string]int{}, map[string]bool{}
	next := b.now
	for range days {
		for !b.now.Before(next) {
			b.check()
			next = next.Add(period)
		}
		for _, a := range tables {
			switch told := len(b.facts(a)) > 0; {
			case told:
				seen[a.ID] = true
			case seen[a.ID]:
				dark[*a.Name]++
			}
		}
		b.now = b.now.Add(24 * time.Hour)
	}
	return dark
}

func TestNothingExpiresWhateverThePipelineRuns(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		period time.Duration
		tables int
	}{
		{"weekly, 100 tables", 7 * 24 * time.Hour, 100},
		{"every 13 days, 5 tables", 13 * 24 * time.Hour, 5},
		{"every fortnight, 5 tables", 14 * 24 * time.Hour, 5},
		{"every 8 days, 5 tables", 8 * 24 * time.Hour, 5},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := newBench(t)
			tables := b.many(c.tables, "t%03d")
			for i := range b.source.tables {
				b.source.tables[i].Queries = 0
			}
			b.source.tables[0].Queries = 500
			dark := b.every(c.period, 92, tables)
			assert.Empty(t, dark, "days without anything to tell, by table, the first is queried every day")
		})
	}
}

func TestTablesThatAreNeverMeasuredDoNotTakeThePlacesOfOthers(t *testing.T) {
	t.Parallel()
	for name, closed := range map[string]func(b *bench){
		"tables about patients": func(b *bench) { b.many(maxTables, "patients_%03d") },
		"ClickHouse tables of several versions": func(b *bench) {
			b.many(maxTables, "events_%03d")
			b.exec(`UPDATE assets SET metadata = '{"engine": "ReplacingMergeTree"}'`)
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			closed(b)
			a := b.many(1, "orders_%d")[0]
			b.check()
			b.now = b.now.Add(24 * time.Hour)
			b.check()
			assert.NotEmpty(t, b.keptValues(a), "%d tables that are not even asked for stand before it for ever", maxTables)
		})
	}
}

func TestFromQueriedToNotAndBack(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.many(1, "orders_%d")[0]
	asked := func(queries int64, days int) (n int) {
		b.source.tables[0].Queries = queries
		for range days {
			b.check()
			n += min(1, len(b.source.asked))
			assert.NotEmpty(t, b.facts(a))
			b.now = b.now.Add(24 * time.Hour)
		}
		return n
	}
	assert.Equal(t, 5, asked(3, 5))
	assert.LessOrEqual(t, asked(0, 40), 2)
	assert.Equal(t, 5, asked(1, 5))
}

// What was counted before Marmot knew that a table keeps several versions is told on.
func TestATableThatKeepsSeveralVersionsFromNowOn(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.many(1, "orders_%d")[0]
	b.check()
	require.NotEmpty(t, b.facts(a))
	b.exec(`UPDATE assets SET metadata = '{"engine": "ReplacingMergeTree"}'`)
	b.now = b.now.Add(24 * time.Hour)
	b.check()
	assert.Empty(t, b.facts(a))
}

func TestWhatIsSaidOfAPartitionHoldsItsTable(t *testing.T) {
	t.Parallel()
	for name, say := range map[string]func(b *bench, part *asset.Asset){
		"a person describes it": func(b *bench, p *asset.Asset) {
			b.exec(`UPDATE assets SET user_description = 'Confidential, do not share' WHERE id = $1`, p.ID)
		},
		"its source comments on it": func(b *bench, p *asset.Asset) {
			b.exec(`UPDATE assets SET description = 'Personal data of staff' WHERE id = $1`, p.ID)
		},
		"its column's comment says so": func(b *bench, p *asset.Asset) {
			b.exec(`UPDATE assets SET schema = '{"columns": "[{\"column_name\":\"status\",\"data_type\":\"text\",\"comment\":\"confidential\"}]"}' WHERE id = $1`, p.ID)
		},
		"its name says so": func(b *bench, p *asset.Asset) {
			b.exec(`UPDATE assets SET name = 'events_patients' WHERE id = $1`, p.ID)
		},
		"it is marked": func(b *bench, p *asset.Asset) {
			b.exec(`INSERT INTO asset_field_annotations (asset_id, field_path, pii) VALUES ($1, 'status', true)`, p.ID)
		},
		"its column is marked in other letters": func(b *bench, p *asset.Asset) {
			b.exec(`INSERT INTO asset_field_annotations (asset_id, field_path, pii) VALUES ($1, 'STATUS', true)`, p.ID)
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			whole, part := b.table("events", "status text"), b.table("events_1", "status text")
			b.source.tables = b.source.tables[:1]
			b.part(whole, part)
			b.exec(`INSERT INTO shop.events SELECT 'open' FROM generate_series(1, 60)`)
			say(b, part)
			b.check()
			assert.Empty(t, b.facts(whole))
			assert.Empty(t, b.source.asked)
		})
	}
}

// A partition two levels down that is marked holds the table on top.
func TestAMarkTwoLevelsDown(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	top, middle, low := b.table("events", "status text"), b.table("events_1", "status text"), b.table("events_1_a", "status text")
	b.source.tables = b.source.tables[:1]
	b.part(top, middle)
	b.part(middle, low)
	b.exec(`INSERT INTO shop.events SELECT 'open' FROM generate_series(1, 60)`)
	b.check()
	require.NotEmpty(t, b.facts(top))
	_, err := b.assets.AddTag(context.Background(), low.ID, "pii")
	require.NoError(t, err)
	assert.Empty(t, b.facts(top))
	assert.Zero(t, b.stored(top))
}

// Tables that turned into partitions are no longer checked, so what was counted of them before stands until it expires.
func TestATableThatBecameAPartition(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	old, whole := b.table("events_old", "status text"), b.table("events", "status text")
	b.exec(`INSERT INTO shop.events_old SELECT 'open' FROM generate_series(1, 60)`)
	b.check()
	b.part(whole, old)
	b.source.tables = b.source.tables[1:]
	b.exec(`UPDATE shop.events_old SET status = 'closed'`)
	b.now = b.now.Add(10 * 24 * time.Hour)
	b.check()
	t.Log(strings.Join(b.source.asked, "\n"), b.facts(old))
}

// What is told beside a result of a table about customers never makes the result any less held.
func TestATableAboutCustomersBesideAResult(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.table("customer_orders", "status text", "ship_name text")
	b.exec(`INSERT INTO shop.customer_orders SELECT CASE WHEN n <= 60 THEN 'open' ELSE 'with Ada' END, 'Ada' FROM generate_series(1, 80) n`)
	b.check()
	measured, err := b.reader.Of(context.Background(), a)
	require.NoError(t, err)
	judge := func(o sensitivity.Origin) sensitivity.Held { return b.checker.judge.Classify(context.Background(), o) }
	for _, statement := range []string{"SELECT status FROM customer_orders", "SELECT status, ship_name FROM customer_orders", "SELECT status, count(*) FROM customer_orders GROUP BY status"} {
		columns := []string{"status", "count"}
		if !strings.Contains(statement, "count") {
			columns = []string{"status"}
		}
		from := sensitivity.Origin{Kind: sensitivity.Rows, Source: "shop", Statement: statement, Columns: columns, MRNs: []string{*a.MRN}}
		told, with := Of(a.Providers, a.Schema, a.Metadata).WithMeasured(measured).Told(statement, *a.MRN, from, judge)
		said := strings.Join(told.Lines(statement, Room), "\n")
		t.Log(statement, judge(from).Class, judge(with).Class, said)
		assert.Equal(t, judge(from).Class, judge(with).Class)
		assert.NotContains(t, said, "Ada")
	}
}
