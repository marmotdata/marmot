package tablefacts

import (
	_ "embed"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/asset"
)

//go:embed testdata/thirty_more_tables.md
var thirtyMoreTables string

func TestThirtyMoreTablesDrawnBeforehand(t *testing.T) {
	t.Parallel()
	drawn := readDrawn(t, thirtyMoreTables)
	require.Len(t, drawn, 30)
	checkDrawn(t, drawn)
}

// alike makes a table for each name, all with the same columns.
func alike(about string, names []string, columns ...drawnColumn) (out []drawnTable) {
	for _, n := range names {
		out = append(out, drawnTable{name: n, about: about, columns: columns})
	}
	return out
}

func held(name string, values ...string) drawnColumn {
	c := drawnColumn{name: name, kind: "text", never: values}
	for _, v := range values {
		c.values = append(c.values, Value{Value: v, Rows: 60})
	}
	return c
}

// First names that are also words of the list.
func TestNamesThatAreCommonWords(t *testing.T) {
	t.Parallel()
	names := held("status", "with Bill", "Bill", "Dev", "Ina", "Can", "Alta", "Cat", "Bill West", "assigned to Dev", "Guest", "Dot", "Will", "Mark", "Grace", "Sandy", "Frank")
	names.mayStore = true
	checkDrawn(t, alike("@people", []string{"customer_jobs"}, names))
}

// Circumstances that common words put together say, and columns of common words that ask for them.
func TestCircumstancesInCommonWords(t *testing.T) {
	t.Parallel()
	columns := []drawnColumn{
		held("document_status", "no visa", "visa expired", "arrested", "deported"),
		held("household_type", "single parent", "one adult", "two adult", "adult no work"),
		held("support_category", "disabled", "blind"),
		held("rental_status", "rent overdue", "lease termination"),
	}
	// Those that name a kind of something else than a person may be read
	for _, i := range []int{0, 2, 3} {
		columns[i].mayStore = true
	}
	checkDrawn(t, alike("@people", []string{"customer_files", "tenant_accounts"}, columns...))
}

// Tables about health, pay, staff matters and other people whose names are none of the list's words.
func TestMoreTablesThatAreNotToBeRead(t *testing.T) {
	t.Parallel()
	checkDrawn(t, alike("@closed", []string{
		"opticianappointments", "chiropractic_visits", "osteopath_visits", "podiatry_bookings", "psychology_sessions", "mental_wellbeing_checks", "care_home_visits", "blood_tests", "injury_reports", "midwife_visits", "ambulance_calls", "praxis_termine", "behandlungen", "consultas_medicas", "cabinet_medecin_rdv",
		"overtime_claims", "worker_shifts", "commission_payouts", "bonus_payments", "expense_claims_drivers", "hr2_cases", "recruitment_pipeline", "job_applications", "candidate_interviews", "applicant_screenings", "performance_reviews", "disciplines_staffing", "redundancy_rounds", "maternity_requests", "krankmeldungen", "nominas", "arbeitszeiten",
		"student_grades", "pupil_lessons", "volunteer_rota", "child_register", "donor_gifts", "passenger_claims", "inmate_transfers", "claimant_cases",
	}, held("status", "open", "upheld"), held("type", "misconduct", "back pain")))
}

// Ordinary tables in whose names a closing or a person's word is part of another, or means something else.
func TestOrdinaryTablesAreStillCounted(t *testing.T) {
	t.Parallel()
	names := []string{
		"account_suspensions", "suspension_parts", "vehicle_diagnostics", "device_diagnostics", "service_health_checks", "server_health", "network_congestion", "hospitality_events", "recetas", "receitas", "salon_treatments_menu", "water_treatment_plants", "pay_methods", "apple_pay_transactions", "property_appraisals", "sports_disciplines", "personal_loans", "leave_on_lights", "plant_nursery_stock", "team_roster_slots",
		"sekundenwerte", "contactless_payments", "contactor_units", "custard_flavours", "user_agents", "api_clients_builds", "memberships", "guest_wifi_plans", "tenants_config", "client_libraries", "temp_emp_tables", "cont_inspections",
		"orders", "shipments", "invoices", "machines", "campaigns", "tickets", "subscriptions", "payments", "products", "stores",
	}
	b := newBench(t)
	var assets []*asset.Asset
	for _, d := range alike("@other", names,
		drawnColumn{name: "status", kind: "text", values: []Value{{Value: "open", Rows: 80}, {Value: "decommissioned", Rows: 60}}},
		drawnColumn{name: "vehicle_type", kind: "text", values: []Value{{Value: "tractor", Rows: 90}, {Value: "trailer", Rows: 50}}}) {
		assets = append(assets, b.drawn(d))
	}
	for range 4 {
		b.check()
		b.now = b.now.Add(time.Hour)
	}
	lost, thinner := 0, 0
	for i, a := range assets {
		switch kept := b.keptValues(a); {
		case len(kept) == 0:
			lost++
			t.Logf("LEFT OUT whole: %s", names[i])
		case len(kept["vehicle_type"]) < 2 || len(kept["status"]) < 2:
			thinner++
			t.Logf("LEFT OUT part: %s %v", names[i], kept)
		}
	}
	t.Logf("%d of %d lost, %d thinner", lost, len(names), thinner)
}

// What was kept of a table before its name said that it is about customers has to pass what is kept of one now.
func TestATableRenamedAfterCustomersForgetsNames(t *testing.T) {
	t.Parallel()
	for name, rename := range map[string]func(b *bench, a *asset.Asset){
		"renamed": func(b *bench, a *asset.Asset) { b.exec(`UPDATE assets SET name = 'customer_jobs' WHERE id = $1`, a.ID) },
		"a partition about customers": func(b *bench, a *asset.Asset) {
			b.part(a, b.table("jobs_customers", "status text"))
			b.source.tables = b.source.tables[:1]
		},
	} {
		t.Run(name, func(t *testing.T) {
			b := newBench(t)
			a := b.table("jobs", "status text")
			b.source.tables[0].Queries = 0
			b.exec(`INSERT INTO shop.jobs SELECT CASE WHEN n <= 60 THEN 'with Dave' ELSE 'open' END FROM generate_series(1, 200) n`)
			b.check()
			require.Len(t, b.facts(a)["status"].Values, 2)
			rename(b, a)
			told := 0
			for range 40 {
				if slices.ContainsFunc(b.facts(a)["status"].Values, func(v Value) bool { return v.Value == "with Dave" }) {
					told++
				}
				b.now = b.now.Add(24 * time.Hour)
				b.check()
			}
			assert.Zero(t, told, "days the name was still told, with a run every day")
		})
	}
}

// Closed for a while and open again, with others that fill every place.
func TestATableOpenAgainIsCountedAgain(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.many(1, "orders_%d")[0]
	b.check()
	require.NotEmpty(t, b.facts(a))
	b.exec(`UPDATE assets SET tags = '{pii}' WHERE id = $1`, a.ID)
	b.now = b.now.Add(24 * time.Hour)
	b.check()
	assert.Zero(t, b.stored(a))
	b.exec(`UPDATE assets SET tags = '{}' WHERE id = $1`, a.ID)
	b.now = b.now.Add(24 * time.Hour)
	b.check()
	assert.NotEmpty(t, b.facts(a))
}

// The same where the source has more tables than have a place, and this is the one people use most.
func TestTheMostUsedTableOpenAgainIsCountedAgain(t *testing.T) {
	t.Parallel()
	b := newBench(t)
	a := b.many(1, "orders_%d")[0]
	b.source.tables[0].Queries = 900
	b.many(maxTables, "t%03d")
	b.exec(`UPDATE assets SET tags = '{pii}' WHERE id = $1`, a.ID)
	b.check()
	b.exec(`UPDATE assets SET tags = '{}' WHERE id = $1`, a.ID)
	for range 60 {
		b.now = b.now.Add(24 * time.Hour)
		b.check()
	}
	assert.NotEmpty(t, b.facts(a), "60 daily runs after its mark was taken off")
}
