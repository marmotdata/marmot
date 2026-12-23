package tasks

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/llm"
)

func TestTheZonesAPersonNames(t *testing.T) {
	for says, want := range map[string][]string{
		"every monday 9am Toronto time, list the parcels":  {"America/Toronto"},
		"every monday 9am Toronto":                         {"America/Toronto"},
		"Each morning at 9 New York time count the orders": {"America/New_York"},
		"at 9am in London, list the vans":                  {"Europe/London"},
		"daily at 08:00 (Central European Summer Time)":    {"Europe/Berlin"},
		"9am ET every day":                                 {"America/New_York"},
		"9am est every day":                                {"America/New_York"},
		"every day at 17:00 UTC":                           {"UTC"},
		"every day at 17:00 utc+2":                         {"Etc/GMT-2"},
		"9:00 IST please":                                  {"Asia/Kolkata"},
		"at noon Singapore time and 8am London time":       {"Asia/Singapore", "Europe/London"},
		"7am LA time":                                      {"America/Los_Angeles"},
		"todos los días a las 9, hora de Madrid":           {"Europe/Madrid"},
		"tous les jours à 9h, heure de Paris":              {"Europe/Paris"},
		"at 9am my time":                                   {ownZone},
		"9am London time, not UTC time":                    {"Europe/London"},
		"every day at 9am list the Toronto parcels":        nil,
		"count the parcels in Toronto at 9am":              nil,
		"at 9am Toronto sales are counted":                 nil,
		"list the 10 CT scans":                             nil,
		"send the Toronto time sheets every friday":        nil,
		"how much lead time do we lose each day":           nil,
		"à 9:00 et 17:00 compter les colis":                nil,
		"at easter time count the eggs":                    nil,
		"la hora de la entrega, cada día a las 9:00":       nil,
		"vans older than 5 in London.":                     nil,
	} {
		assert.Equal(t, want, zonesIn(says), says)
	}
}

func TestADraftKeepsToTheClockThePersonNames(t *testing.T) {
	a := newActionHarness(t)
	for _, c := range []struct{ says, zone, cron, want string }{
		{"every monday 9am Toronto time, list the parcels", "America/Los_Angeles", "0 9 * * 1", "America/Toronto"},
		{"every monday at 9am, list the parcels", "America/Los_Angeles", "0 9 * * 1", "America/Los_Angeles"},
		{"every day at midday and again at 6 in the evening list the parcels", "America/Los_Angeles", "0 12,18 * * *", "America/Los_Angeles"},
		{"Hourly from 5 am to 9 pm list the parcels", "Asia/Calcutta", "0 5-21 * * *", "Asia/Kolkata"},
		{"every day at 9am list the parcels", "", "0 9 * * *", "UTC"},
	} {
		a.model.turns, a.model.replies = nil, []func(llm.Turn) *llm.Reply{proposes(map[string]any{"when": map[string]any{"type": "schedule", "cron": c.cron}})}
		d, err := a.svc.Draft(t.Context(), a.alice, DraftInput{Description: c.says, TimeZone: c.zone})
		require.NoError(t, err, c.says)
		assert.Equal(t, Trigger{Type: TriggerSchedule, Cron: c.cron, TimeZone: c.want}, d.Trigger, c.says)
		assert.Empty(t, d.Dropped, c.says)
		assert.Len(t, a.model.turns, 1, c.says)
		if c.want != "" {
			assert.Contains(t, a.model.turns[0].Text, `"time_zone":"`+c.want+`"`, "the model has nothing to convert")
		}
		a.clock = a.clock.Add(time.Hour)
	}
}

func TestAChangeKeepsTheClockOfTheAgent(t *testing.T) {
	a := newActionHarness(t)
	was := Trigger{Type: TriggerSchedule, Cron: "0 9 * * 1", TimeZone: "America/Toronto"}
	for _, c := range []struct {
		adds, cron string
		want       Trigger
	}{
		{"Run it at 10am.", "0 10 * * 1", Trigger{Type: TriggerSchedule, Cron: "0 10 * * 1", TimeZone: "America/Toronto"}},
		{"Run it at 10am my time.", "0 10 * * 1", Trigger{Type: TriggerSchedule, Cron: "0 10 * * 1", TimeZone: "America/Los_Angeles"}},
		{"Go by London time.", "0 9 * * 1", Trigger{Type: TriggerSchedule, Cron: "0 9 * * 1", TimeZone: "Europe/London"}},
		{"Keep it short.", "0 7 * * 1", was},
	} {
		a.model.turns, a.model.replies = nil, []func(llm.Turn) *llm.Reply{proposes(map[string]any{"when": map[string]any{"type": "schedule", "cron": c.cron}})}
		d, err := a.svc.Draft(t.Context(), a.alice, DraftInput{Description: "List the parcels that are late. " + c.adds, TimeZone: "America/Los_Angeles", Current: &DraftCurrent{Name: "Late parcels", Prompt: "List the parcels that are late.", Trigger: was}})
		require.NoError(t, err, c.adds)
		assert.Equal(t, c.want, d.Trigger, c.adds)
		a.clock = a.clock.Add(time.Hour)
	}
}

func TestADraftHoldsEveryTimeTheWordsList(t *testing.T) {
	a := newActionHarness(t)
	for _, c := range []struct {
		says, first, then, want, note string
	}{
		{"every day at midday and again at 6 in the evening list the parcels", "0 12 * * *", "0 12,18 * * *", "0 12,18 * * *", ""},
		{"every day at midday and again at 6 in the evening list the parcels", "0 12 * * *", "0 12 * * *", "0 12 * * *", "runs at 12:00 only"},
		{"every day at 12:15 and 18:30 list the parcels", "15 12 * * *", "", "15 12 * * *", "Make a second agent for 18:30"},
		{"every day at 12:15 and 18:30 list the parcels", "15,30 12,18 * * *", "15 12 * * *", "15 12 * * *", "Make a second agent for 18:30"},
		{"mondays at 9am and thursdays at 2pm list the parcels", "0 9 * * 1", "", "0 9 * * 1", "Make a second agent for 14:00"},
		{"every day at 8am list the parcels sent between 9am and 5pm", "0 8 * * *", "", "0 8 * * *", ""},
		{"every day at 8:00, 12:00 and 16:00 list the parcels", "0 8,12,16 * * *", "", "0 8,12,16 * * *", ""},
	} {
		a.model.turns, a.model.replies = nil, nil
		for _, cron := range []string{c.first, c.then, c.then} {
			if cron != "" {
				a.model.replies = append(a.model.replies, proposes(map[string]any{"when": map[string]any{"type": "schedule", "cron": cron}}))
			}
		}
		d, err := a.svc.Draft(t.Context(), a.alice, DraftInput{Description: c.says, TimeZone: "America/Los_Angeles"})
		require.NoError(t, err, c.says)
		assert.Equal(t, c.want, d.Trigger.Cron, c.says)
		if c.note == "" {
			assert.Empty(t, d.Dropped, c.says)
		} else if assert.Len(t, d.Dropped, 1, c.says) {
			assert.Contains(t, d.Dropped[0], c.note, c.says)
		}
		a.clock = a.clock.Add(time.Hour)
	}
}
