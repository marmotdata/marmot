package tasks

import (
	"fmt"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
)

// Sentences written, with what is right for each, before the code that reads them was looked at again.
func TestSecondWhoseClock(t *testing.T) {
	a := newActionHarness(t)
	const la, ny, london, berlin, madrid = "America/Los_Angeles", "America/New_York", "Europe/London", "Europe/Berlin", "Europe/Madrid"
	for _, c := range []struct {
		says, mine, cron, want string
		note                   bool
	}{
		{"can u send me the late parcels at 7am ET every weekday", la, "0 7 * * 1-5", ny, false},
		{"weekdays 8:30am PT pls, open orders by store", london, "30 8 * * 1-5", la, false},
		{"Each Monday at 6pm CET, summarise last week's returns.", la, "0 18 * * 1", berlin, false},
		{"every morning at 7 sydney time tell me what broke overnight", london, "0 7 * * *", "Australia/Sydney", false},
		{"check stock levels daily, 10pm Tokyo time", la, "0 22 * * *", "Asia/Tokyo", false},
		{"nightly at 23:00 UTC count the failed payments", ny, "0 23 * * *", "UTC", false},
		{"At 08:00 Eastern, list yesterday's refunds every day", london, "0 8 * * *", ny, false},
		{"every day at 5pm tell me how the Berlin warehouse did", ny, "0 17 * * *", ny, false},
		{"every day at 9am, Paris and Madrid store sales side by side", ny, "0 9 * * *", ny, false},
		{"daily 6am: orders that shipped after 4pm Chicago time", ny, "0 6 * * *", ny, true},
		{"every friday at 4pm list deliveries to Denver, Dallas and Boston", london, "0 16 * * 5", london, false},
		{"at 7am every day compare east and west regions", london, "0 7 * * *", london, false},
		{"every day at 8am list flights landing at noon in Dubai", london, "0 8 * * *", london, true},
		{"every tuesday 3pm local time list the open tickets", madrid, "0 15 * * 2", madrid, false},
		{"elke werkdag om 8:00 Amsterdamse tijd de late pakketten", london, "0 8 * * 1-5", "Europe/Amsterdam", true},
		{"elke dag om 9 uur de pakketten voor Londen", "Europe/Amsterdam", "0 9 * * *", "Europe/Amsterdam", false},
		{"jeden Tag um 7:30 Uhr die Lieferungen nach Paris auflisten", berlin, "30 7 * * *", berlin, false},
		{"jeden Montag um 9 Uhr Berliner Zeit die offenen Bestellungen", london, "0 9 * * 1", berlin, true},
		{"chaque jour à 8h, heure de Montréal, lister les colis en retard", "Europe/Paris", "0 8 * * *", "America/Toronto", false},
		{"chaque lundi à 9h lister les colis de Lyon et de Paris", "America/Toronto", "0 9 * * 1", "America/Toronto", false},
		{"todos los días a las 8:00 hora de México lista los pedidos", madrid, "0 8 * * *", "America/Mexico_City", true},
		{"cada lunes a las 10:00 lista los pedidos de Madrid", "America/Bogota", "0 10 * * 1", "America/Bogota", false},
	} {
		d := a.drafted(t, DraftInput{Description: c.says, TimeZone: c.mine}, onCron(c.cron))
		judge(t, c.says, d, Trigger{Type: TriggerSchedule, Cron: c.cron, TimeZone: c.want}, c.note)
	}
}

func TestSecondListsOfTimes(t *testing.T) {
	a := newActionHarness(t)
	for _, c := range []struct {
		says, cron string
		note       bool
	}{
		{"stock report at 7am, 1pm and 7pm every day", "0 7,13,19 * * *", false},
		{"at 8 in the morning and 8 at night tell me the queue length, every day", "0 8,20 * * *", false},
		{"every day at 7:15 and 7:45 list the buses that left late", "15,45 7 * * *", false},
		{"every day at 6am and 6:30pm count the orders", "0 6 * * *", true},
		{"fridays at 4pm and sundays at 8am list the open orders", "0 16 * * 5", true},
		{"every day at 10am list the shifts that start at 6am and 2pm", "0 10 * * *", false},
		{"every day at 8am count calls from 9am to noon and from 1pm to 5pm", "0 8 * * *", false},
		{"elke dag om 9:00 en om 17:00 de voorraad", "0 9,17 * * *", false},
		{"tous les jours à 8:00 et à 18:30 lister les retards", "0 8 * * *", true},
	} {
		d := a.drafted(t, DraftInput{Description: c.says, TimeZone: "Europe/London"}, onCron(c.cron))
		judge(t, c.says, d, Trigger{Type: TriggerSchedule, Cron: c.cron, TimeZone: "Europe/London"}, c.note)
	}
}

func TestSecondWatchAnother(t *testing.T) {
	a := newActionHarness(t)
	for _, name := range []string{"invoice-import", "stock-feed", "crm-sync"} {
		a.localPipeline(t, name, "postgresql")
	}
	a.access.perms = append(slices.Clone(a.access.perms), "ingestion:view")
	was := "Whenever invoice-import fails, tell me what the error was."
	for _, c := range []struct {
		was, adds string
		on, model []string
		want      []string
		note      bool
	}{
		{was, "actually forget invoice-import, i want stock-feed", []string{"invoice-import"}, []string{"stock-feed"}, []string{"stock-feed"}, false},
		{was, "Please follow crm-sync from now on, not invoice-import.", []string{"invoice-import"}, []string{"crm-sync"}, []string{"crm-sync"}, false},
		{was, "do the same for stock-feed", []string{"invoice-import"}, []string{"invoice-import", "stock-feed"}, []string{"invoice-import", "stock-feed"}, false},
		{was, "Mention whether crm-sync ran that day.", []string{"invoice-import"}, []string{"invoice-import"}, []string{"invoice-import"}, false},
		{was, "Compare it with the last error of stock-feed.", []string{"invoice-import"}, []string{"stock-feed"}, []string{"stock-feed"}, true},
		{was + " Watch stock-feed instead.", "nah switch back to invoice-import", []string{"stock-feed"}, []string{"invoice-import"}, []string{"invoice-import"}, false},
		{was, "Kijk voortaan naar stock-feed in plaats van invoice-import.", []string{"invoice-import"}, []string{"stock-feed"}, []string{"stock-feed"}, false},
		{was, "Überwache stattdessen crm-sync.", []string{"invoice-import"}, []string{"crm-sync"}, []string{"crm-sync"}, false},
		{was + " Watch stock-feed instead.", "Also say how long it ran.", []string{"stock-feed"}, []string{"stock-feed"}, []string{"stock-feed"}, false},
	} {
		d := a.drafted(t, DraftInput{Description: c.was + " " + c.adds, Current: &DraftCurrent{Name: "F", Prompt: c.was, Trigger: onRuns(ResultFailed, c.on...)}}, onPipelines("failed", c.model...))
		want := onRuns(ResultFailed, c.want...)
		judge(t, c.adds, d, want, c.note)
	}
}

func judge(t *testing.T, says string, d *Draft, want Trigger, note bool) {
	t.Helper()
	got, said := "RIGHT", len(d.Dropped)+len(d.Questions) > 0
	right := want.Words() == d.Trigger.Words() && want.TimeZone == d.Trigger.TimeZone
	switch {
	case !right && !said:
		got = "SILENT"
	case !right:
		got = "WRONG-SAID"
	case said != note:
		got = "NOTE"
	}
	fmt.Printf("JUDGE %s %q -> %s wanted %s; dropped=%q assumptions=%q\n", got, says, d.Trigger.Words()+" ["+d.Trigger.TimeZone+"]", want.Words()+" ["+want.TimeZone+"]", d.Dropped, d.Assumptions)
	assert.True(t, right, says)
}
