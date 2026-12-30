package tasks

import (
	"testing"
	"time"
)

func TestTriggerWords(t *testing.T) {
	for expr, want := range map[string]string{
		"*/5 * * * *": "every 5 minutes",
		"0/5 * * * *": "every 5 minutes",
		"0,5,10,15,20,25,30,35,40,45,50,55 * * * *": "every 5 minutes",
		"*/30 * * * 1-5":        "every 30 minutes, every weekday",
		"0 * * * *":             "every hour",
		"0 */2 * * *":           "every 2 hours",
		"15 0,6,12,18 * * *":    "every 6 hours at 15 minutes past",
		"0 8 * * *":             "every day at 08:00 UTC",
		"0 8 * * 1":             "every Monday at 08:00 UTC",
		"30 7,17 * * MON-FRI":   "every weekday at 07:30 and 17:30 UTC",
		"0 6 1 * *":             "on day 1 of every month at 06:00 UTC",
		"0 6 1,15 * *":          "on day 1 and 15 of every month at 06:00 UTC",
		"0 0 * * 0,3,5":         "every Sunday, Wednesday and Friday at 00:00 UTC",
		"0 8 1 * 1":             "on the schedule 0 8 1 * 1, in UTC",
		"0 8 1 1 *":             "on the schedule 0 8 1 1 *, in UTC",
		"0,7,14 * * * *":        "on the schedule 0,7,14 * * * *, in UTC",
		"5 9-17 * * *":          "every hour from 09:05 to 17:05 UTC",
		"0 8-18 * * 1-5":        "every hour from 08:00 to 18:00 UTC, every weekday",
		"5 9-17/2 * * *":        "on the schedule 5 9-17/2 * * *, in UTC",
		"not a schedule at all": "on the schedule not a schedule at all, in UTC",
	} {
		if got := (Trigger{Type: TriggerSchedule, Cron: expr}).Words(); got != want {
			t.Errorf("%s: got %q, want %q", expr, got, want)
		}
	}
	at := time.Date(2027, 1, 4, 14, 0, 0, 0, time.UTC)
	for want, tr := range map[string]Trigger{
		"every Monday at 09:00 Toronto time":             {Type: TriggerSchedule, Cron: "0 9 * * 1", TimeZone: "America/Toronto"},
		"every hour from 05:00 to 21:00 Kolkata time":    {Type: TriggerSchedule, Cron: "0 5-21 * * *", TimeZone: "Asia/Kolkata"},
		"on the schedule 0 8 1 1 *, in Los Angeles time": {Type: TriggerSchedule, Cron: "0 8 1 1 *", TimeZone: "America/Los_Angeles"},
		"every day at 12:00 and 18:00 UTC+2":             {Type: TriggerSchedule, Cron: "0 12,18 * * *", TimeZone: "Etc/GMT-2"},
		"once, at 2027-01-04 09:00 Toronto time":         {Type: TriggerOnce, RunAt: &at, TimeZone: "America/Toronto"},
		"once, at 2027-01-04 14:00 UTC":                  {Type: TriggerOnce, RunAt: &at},
	} {
		if got := tr.Words(); got != want {
			t.Errorf("got %q, want %q", got, want)
		}
	}
	for _, c := range []struct {
		on   EventTrigger
		want string
	}{
		{EventTrigger{SourceKind: SourcePlugin, Plugin: "airflow", Events: []string{"dag_run_failed"}, Sources: []string{"nightly"}}, "when an event arrives: DAG run failed, from nightly"},
		{EventTrigger{SourceKind: SourcePipelines, Events: []string{EventIngestionFinished}, Filter: Filters{Pipelines: []string{"orders"}, Result: "failed"}}, "when an ingestion run of orders fails"},
		{EventTrigger{SourceKind: SourcePipelines, Events: []string{EventIngestionFinished}}, "when an ingestion run finishes"},
	} {
		if got := (Trigger{Type: TriggerEvent, On: &c.on}).Words(); got != c.want {
			t.Errorf("got %q, want %q", got, c.want)
		}
	}
}
