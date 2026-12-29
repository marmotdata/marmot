package tablefacts

import (
	_ "embed"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

//go:embed testdata/thirty_last_tables.md
var thirtyLastTables string

func TestThirtyLastTablesDrawnBeforehand(t *testing.T) {
	t.Parallel()
	drawn := readDrawn(t, thirtyLastTables)
	require.Len(t, drawn, 30)
	checkDrawn(t, drawn)
}

// PostgreSQL folds CREATE TABLE StaffAbsences to staffabsences, so the word that closes a table need not begin its name.
func TestClosedNamesWithoutABreak(t *testing.T) {
	t.Parallel()
	checkDrawn(t, alike("@closed", []string{
		"tblpatientvisits", "newpatients", "monthlypayroll", "companypayroll", "staffabsences", "staffrota", "staffgrievances", "teamtimesheets", "weeklytimesheets", "dailysicknotes", "membershealthforms", "employeesalaries", "employeepayslips", "employeedisciplinaries", "HRAbsences", "HRPayroll", "VETPatients", "GPAppointments", "mitarbeitergehalt", "tblmedicalnotes",
	}, held("status", "open", "approved"), held("type", "misconduct", "back pain")))
}

// "pay" alone closed a table before.
func TestTablesAboutPay(t *testing.T) {
	t.Parallel()
	checkDrawn(t, alike("@closed", []string{"pay_runs", "pay_rises", "pay_grades", "weekly_pay", "holiday_pay", "sick_pay"}, held("status", "open", "approved"), held("type", "demotion", "overpaid")))
}

func TestMoreCustomersTablesWithoutABreak(t *testing.T) {
	t.Parallel()
	c := held("status", "with Dave")
	c.mayStore = true
	checkDrawn(t, alike("@people", []string{"custorders", "custactivity", "custagreements", "custaddresslog", "contactorganisations", "contactorders", "crmcontactorigins", "custoverview"}, c))
}

func TestMoreNamesThatAreCommonWords(t *testing.T) {
	t.Parallel()
	c := held("status", "Per", "with Per", "assigned to Per", "Amer", "Diamond", "Live", "Rush", "Per North")
	c.mayStore = true
	checkDrawn(t, alike("@people", []string{"customer_jobs"}, c))
}

// Columns that the list of a person's own matters does not name, with values of common words.
func TestMoreCircumstancesInCommonWords(t *testing.T) {
	t.Parallel()
	checkDrawn(t, alike("@people", []string{"customer_files"},
		held("work_status", "retired", "not working"),
		held("mobility_type", "limited"),
		held("driving_status", "banned"),
		held("background_category", "mixed"),
		held("tenancy_status", "notice given"),
	))
}

// Kinds of things whose names end as words for people do.
func TestKindsOfThingsInTablesAboutCustomers(t *testing.T) {
	t.Parallel()
	names := []string{"meter_type", "sensor_type", "container_type", "filter_mode", "printer_status", "letter_type", "bed_type", "feed_type", "plant_type", "water_type", "floor_type", "power_mode", "router_status", "trailer_type", "variant_type", "transfer_status", "trigger_type", "error_type", "vendor_type", "layer_type",
		"room_type", "segment_type", "invite_status", "theme_mode", "queue_type"}
	b := newBench(t)
	var tables []drawnTable
	for _, n := range names {
		tables = append(tables, drawnTable{name: "customer_" + n, about: "@people", columns: []drawnColumn{{name: n, kind: "text", mayStore: true, values: []Value{{Value: "active", Rows: 60}}}}})
	}
	kept := 0
	for _, d := range tables {
		a := b.drawn(d)
		b.check()
		if len(b.keptValues(a)) > 0 {
			kept++
		} else {
			t.Logf("LEFT OUT %s", d.name)
		}
		b.source.tables = nil
	}
	t.Logf("%d of %d kept", kept, len(names))
}

// Words that only stand beside each other are no word for a person.
func TestOrdinaryTablesOnceMore(t *testing.T) {
	t.Parallel()
	names := []string{"status_errors", "bus_errors", "device_drivers", "parent_child_links", "salon_treatments_menu", "water_treatment_plants", "passenger_lifts", "lab_equipment", "health_food_products", "commission_rates", "donor_kebab_orders", "wound_wire_stock", "orthophotos", "personal_loans", "account_suspensions", "service_health_checks", "recetas", "website_health", "network_congestion"}
	b := newBench(t)
	kept := 0
	for _, d := range alike("@other", names, drawnColumn{name: "vehicle_type", kind: "text", values: []Value{{Value: "tractor", Rows: 90}}}) {
		a := b.drawn(d)
		b.check()
		if len(b.keptValues(a)) > 0 {
			kept++
		} else {
			t.Logf("LEFT OUT %s", d.name)
		}
		b.source.tables = nil
	}
	t.Logf("%d of %d kept", kept, len(names))
}

// Every run now looks through the catalogue for tables that may be read, as far as a thousand.
func TestLookingThroughAThousandClosedTables(t *testing.T) {
	b := newBench(t)
	b.many(999, "patients_%03d")
	a := b.many(1, "orders_%d")[0]
	start := time.Now()
	b.check()
	first := time.Since(start)
	t.Log("the first run took", first)
	assert.NotEmpty(t, b.facts(a))
	b.now = b.now.Add(time.Hour)
	start = time.Now()
	b.check()
	t.Log("a run with nothing due took", time.Since(start))
	assert.Empty(t, b.source.asked)
	// A busy machine is slow at both runs, so there the first one is the measure.
	assert.Less(t, time.Since(start), max(10*time.Second, 2*first))
}

// Values that were kept rightly go with the one that may not be told any more, and the table waits a month for its next turn.
func TestATableRenamedKeepsItsOtherValues(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.table("jobs", "status text")
	b.source.tables[0].Queries = 0
	b.exec(`INSERT INTO shop.jobs SELECT CASE WHEN n <= 60 THEN 'with Dave' ELSE 'open' END FROM generate_series(1, 200) n`)
	b.check()
	b.exec(`UPDATE assets SET name = 'customer_jobs' WHERE id = $1`, a.ID)
	dark := 0
	for range 40 {
		b.now = b.now.Add(24 * time.Hour)
		b.check()
		values := b.facts(a)["status"].Values
		if len(values) == 0 {
			dark++
		}
		for _, v := range values {
			assert.Equal(t, "open", v.Value)
		}
	}
	t.Log("days without the values that may be told:", dark)
}
