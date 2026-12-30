package tasks

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestADraftAsksWhoseClockWhereTheWordsNameOneItCannotRead(t *testing.T) {
	a := newActionHarness(t)
	const london = "Europe/London"
	for _, says := range []string{
		"every day at 9am HQ time list the late parcels",
		"list late parcels every day at 7 in Huddersfield",
		"chk late parcels evry day 9am edinbrugh time",
		"every day at 6am where the Quito office is, list the late parcels",
		"every day at 9 their time send the Austin team the late parcels",
		"every day at 9 am local time in our Springfield office list the late parcels",
		"elke dag om 9:00 Utrechtse tijd de late pakketten",
		"sydny 9am daily, list the late parcels",
		"every day at 9 by the clock in Dublin list the late parcels",
		"we are in Singapore, every day at 9am our time list the late parcels",
		"毎日9時(札幌時間)に遅れた荷物を一覧にして",
	} {
		d := a.drafted(t, DraftInput{Description: says, TimeZone: london}, onCron("0 9 * * *"))
		require.Len(t, d.Questions, 1, says)
		assert.Equal(t, askZone, d.Questions[0].Question, says)
		assert.Equal(t, london, d.Trigger.TimeZone, says)
	}
	for _, says := range []string{
		"every day at 9 list the run time of each load",
		"every day at 9 check delivery time per store in Huddersfield",
		"every day at 9am local time list the late parcels",
		"every day at 9 in January list the late parcels",
		"every day at 9 o clock list the late parcels",
		"every day at 9am list the clock in times of the shop",
		"every day at 9 post the KPI report",
		"every day at 9 London time list the parcels for Huddersfield",
	} {
		d := a.drafted(t, DraftInput{Description: says, TimeZone: london}, onCron("0 9 * * *"))
		assert.Empty(t, d.Questions, says)
	}
}

func TestTheAnswerToWhoseClockIsTheClock(t *testing.T) {
	a := newActionHarness(t)
	in := DraftInput{Description: "every day at 9 their time send the Austin team the late parcels", TimeZone: "Europe/London"}
	d := a.drafted(t, in, onCron("0 9 * * *"))
	require.Len(t, d.Questions, 1)
	assert.Equal(t, []string{"Chicago time", "London time"}, d.Questions[0].Options)

	for answer, want := range map[string]string{
		"Chicago time": "America/Chicago", "London time": "Europe/London", "tokyo": "Asia/Tokyo", "It is in Berlin.": "Europe/Berlin", "Europe/Paris": "Europe/Paris",
	} {
		in.Guidance = askZone + " " + answer
		d := a.drafted(t, in, onCron("0 9 * * *"))
		assert.Empty(t, d.Questions, answer)
		assert.Equal(t, want, d.Trigger.TimeZone, answer)
	}

	// A place it does not know either is asked for once more in other words
	in.Guidance = askZone + " Huddersfield"
	d = a.drafted(t, in, onCron("0 9 * * *"))
	require.Len(t, d.Questions, 1)
	assert.Equal(t, askZoneAgain, d.Questions[0].Question)
	in.Guidance += "\n" + askZoneAgain + " Manchester"
	d = a.drafted(t, in, onCron("0 9 * * *"))
	assert.Empty(t, d.Questions)
	assert.Equal(t, "Europe/London", d.Trigger.TimeZone)
}
