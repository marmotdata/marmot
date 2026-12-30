package tasks

import (
	"errors"
	"reflect"
	"testing"
	"time"
)

func testService() *Service {
	return &Service{cfg: Config{
		Defaults: Limits{MaxSteps: 25, MaxQueries: 20, MaxRows: 200, MaxTokens: 300000, TimeoutSeconds: 600},
		Ceilings: Limits{MaxSteps: 50, MaxQueries: 50, MaxRows: 1000, MaxTokens: 2000000, TimeoutSeconds: 1800},
	}}
}

func validInput() Input {
	return Input{Name: "weekly orders", Prompt: "How many orders last week?", Trigger: Trigger{Type: TriggerSchedule, Cron: "0 9 * * 1"}}
}

func wantInvalid(t *testing.T, err error, field string) {
	t.Helper()
	var verr *ValidationError
	if !errors.As(err, &verr) {
		t.Fatalf("want a validation error on %s, got %v", field, err)
	}
	if verr.Field != field {
		t.Fatalf("want field %s, got %s (%s)", field, verr.Field, verr.Message)
	}
}

func TestDefinitionDefaults(t *testing.T) {
	s := testService()
	task, err := s.definition(validInput())
	if err != nil {
		t.Fatal(err)
	}
	if !task.Enabled {
		t.Error("a task is enabled unless it says otherwise")
	}
	if task.Limits != s.cfg.Defaults {
		t.Errorf("absent limits take the defaults: %+v", task.Limits)
	}
	if task.Sources == nil {
		t.Error("lists are never nil")
	}
	if task.Trigger.CooldownSeconds != 0 {
		t.Error("cooldown is only set for event triggers")
	}
}

func TestLimitsAboveCeilingAreRefusedNotClamped(t *testing.T) {
	s := testService()
	in := validInput()
	in.Limits.MaxRows = 1001
	_, err := s.definition(in)
	wantInvalid(t, err, "limits.max_rows")

	in.Limits = Limits{MaxRows: -1}
	_, err = s.definition(in)
	wantInvalid(t, err, "limits.max_rows")

	in.Limits = Limits{MaxRows: 1000, MaxTokens: 5}
	task, err := s.definition(in)
	if err != nil {
		t.Fatal(err)
	}
	if task.Limits.MaxRows != 1000 || task.Limits.MaxTokens != 5 || task.Limits.MaxSteps != 25 {
		t.Errorf("set limits are kept, others defaulted: %+v", task.Limits)
	}
}

func TestTriggerValidation(t *testing.T) {
	s := testService()
	cases := []struct {
		name  string
		tr    Trigger
		field string
	}{
		{"missing type", Trigger{}, "trigger.type"},
		{"unknown type", Trigger{Type: "hourly"}, "trigger.type"},
		{"no cron", Trigger{Type: TriggerSchedule}, "trigger.cron"},
		{"bad cron", Trigger{Type: TriggerSchedule, Cron: "every day"}, "trigger.cron"},
		{"too often", Trigger{Type: TriggerSchedule, Cron: "*/2 * * * *"}, "trigger.cron"},
		{"time zone", Trigger{Type: TriggerSchedule, Cron: "TZ=Europe/Amsterdam 0 9 * * *"}, "trigger.cron"},
		{"no source", Trigger{Type: TriggerEvent}, "trigger.on"},
		{"no events", Trigger{Type: TriggerEvent, On: &EventTrigger{SourceKind: SourceCatalogue}}, "trigger.on.events"},
		{"unknown kind", Trigger{Type: TriggerEvent, On: &EventTrigger{SourceKind: "rows", Events: []string{"row.inserted"}}}, "trigger.on.source_kind"},
		{"unknown event", Trigger{Type: TriggerEvent, On: &EventTrigger{SourceKind: SourceCatalogue, Events: []string{"asset.renamed"}}}, "trigger.on.events"},
		{"legacy unknown event", Trigger{Type: TriggerEvent, Events: []string{"asset.renamed"}}, "trigger.on.events"},
		{"legacy mixed", Trigger{Type: TriggerEvent, Events: []string{EventAssetCreated, legacyIngestionFailed}}, "trigger.events"},
		{"filter for another kind", Trigger{Type: TriggerEvent, On: &EventTrigger{SourceKind: SourceCatalogue, Events: []string{EventAssetCreated}, Filter: Filters{Namespaces: []string{"x"}}}}, "trigger.on.filter.namespaces"},
		{"bad result", Trigger{Type: TriggerEvent, On: &EventTrigger{SourceKind: SourcePipelines, Events: []string{EventIngestionFinished}, Filter: Filters{Result: "maybe"}}}, "trigger.on.filter.result"},
		{"bad plugin event", Trigger{Type: TriggerEvent, On: &EventTrigger{SourceKind: SourcePlugin, Plugin: "kubernetes", Events: []string{"Crash Loop"}}}, "trigger.on.events"},
		{"alert provider", Trigger{Type: TriggerEvent, On: &EventTrigger{SourceKind: SourceAlert, Plugin: "pagerduty", Events: []string{EventAlertFiring}}}, "trigger.on.plugin"},
		{"bad matcher", Trigger{Type: TriggerEvent, On: &EventTrigger{SourceKind: SourceAlert, Plugin: ProviderAlertmanager, Events: []string{EventAlertFiring}, Filter: Filters{Matchers: []LabelMatcher{{Name: "a", Op: "=~", Value: "("}}}}}, "trigger.on.filter.matchers[0].value"},
		{"short cooldown", Trigger{Type: TriggerEvent, On: &EventTrigger{SourceKind: SourceCatalogue, Events: []string{EventAssetCreated}}, Repeat: RepeatAfterCooldown, CooldownSeconds: 10}, "trigger.cooldown_seconds"},
		{"unknown repeat", Trigger{Type: TriggerEvent, On: &EventTrigger{SourceKind: SourceCatalogue, Events: []string{EventAssetCreated}}, Repeat: "sometimes"}, "trigger.repeat"},
		{"unknown concurrency", Trigger{Type: TriggerEvent, On: &EventTrigger{SourceKind: SourceCatalogue, Events: []string{EventAssetCreated}}, Concurrency: "cancel"}, "trigger.concurrency"},
		{"queue too long", Trigger{Type: TriggerEvent, On: &EventTrigger{SourceKind: SourceCatalogue, Events: []string{EventAssetCreated}}, QueueLimit: 51}, "trigger.queue_limit"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			in := validInput()
			in.Trigger = tc.tr
			_, err := s.definition(in)
			wantInvalid(t, err, tc.field)
		})
	}

	in := validInput()
	in.Trigger = Trigger{Type: TriggerSchedule, Cron: "  */5   * * * * "}
	task, err := s.definition(in)
	if err != nil || task.Trigger.Cron != "*/5 * * * *" {
		t.Errorf("every five minutes is allowed and normalised: %q %v", task.Trigger.Cron, err)
	}

	in.Trigger = Trigger{Type: TriggerEvent, On: &EventTrigger{SourceKind: SourceCatalogue, Events: []string{EventAssetCreated, EventAssetCreated}}}
	task, err = s.definition(in)
	if err != nil {
		t.Fatal(err)
	}
	if tr := task.Trigger; tr.Repeat != RepeatEveryTime || tr.CooldownSeconds != 0 || len(tr.On.Events) != 1 ||
		tr.Concurrency != ConcurrencyCoalesce || tr.QueueLimit != defaultQueueLimit {
		t.Errorf("catalogue events start the task every time, coalesced: %+v", tr)
	}
	in.Trigger = Trigger{Type: TriggerEvent, On: &EventTrigger{SourceKind: SourceAlert, Plugin: ProviderGrafana, Events: []string{EventAlertFiring}}}
	if task, err = s.definition(in); err != nil {
		t.Fatal(err)
	}
	if tr := task.Trigger; tr.Repeat != RepeatAfterCooldown || tr.CooldownSeconds != defaultEventCooldownSeconds {
		t.Errorf("alerts start the task again only after half an hour: %+v", tr)
	}

	at := time.Date(2027, 1, 2, 3, 4, 5, 123456789, time.FixedZone("x", 3600))
	in.Trigger = Trigger{Type: TriggerOnce, RunAt: &at}
	task, err = s.definition(in)
	if err != nil {
		t.Fatal(err)
	}
	if !task.Trigger.RunAt.Equal(at.Truncate(time.Microsecond)) || task.Trigger.RunAt.Location() != time.UTC {
		t.Errorf("run_at keeps the instant in UTC: %v", task.Trigger.RunAt)
	}
}

func TestMatches(t *testing.T) {
	ev := func(typ string) *incoming {
		return &incoming{kind: SourceCatalogue, event: typ, catalog: &CatalogEvent{Type: typ, MRN: "mrn://x"}, assets: []assetKind{{typ: "table", providers: []string{"postgresql"}}}}
	}
	on := &EventTrigger{SourceKind: SourceCatalogue, Events: []string{EventAssetSchemaChanged}}
	if !on.matches(ev(EventAssetSchemaChanged)) || on.matches(ev(EventAssetCreated)) {
		t.Error("event type match")
	}
	on.Filter = Filters{AssetTypes: []string{"view"}}
	if on.matches(ev(EventAssetSchemaChanged)) {
		t.Error("asset type filter")
	}
	on.Filter = Filters{Providers: []string{"postgresql", "bigquery"}}
	if !on.matches(ev(EventAssetSchemaChanged)) {
		t.Error("provider filter")
	}
	pipe := func(name, result string) *incoming {
		return &incoming{kind: SourcePipelines, event: EventIngestionFinished, result: result, catalog: &CatalogEvent{Type: EventIngestionFinished, Pipeline: name, Result: result}}
	}
	on = &EventTrigger{SourceKind: SourcePipelines, Events: []string{EventIngestionFinished}, Filter: Filters{Pipelines: []string{"nightly"}, Result: ResultFailed}}
	if !on.matches(pipe("nightly", ResultFailed)) || on.matches(pipe("nightly", ResultSucceeded)) || on.matches(pipe("hourly", ResultFailed)) {
		t.Error("pipeline and result filters")
	}
	if on.matches(ev(EventAssetSchemaChanged)) {
		t.Error("a catalogue event never starts a pipelines trigger")
	}
}

// The catalogue event list from before triggers named their source still saves, as the event trigger it means.
func TestLegacyEventListMapsOntoAnEventTrigger(t *testing.T) {
	s := testService()
	cases := []struct {
		events []string
		filter *EventFilter
		want   EventTrigger
	}{
		{[]string{EventAssetSchemaChanged}, &EventFilter{AssetTypes: []string{"table"}},
			EventTrigger{SourceKind: SourceCatalogue, Events: []string{EventAssetSchemaChanged}, Sources: []string{}, Filter: Filters{AssetTypes: []string{"table"}, Providers: []string{}}}},
		{[]string{legacyIngestionCompleted}, &EventFilter{Pipelines: []string{"nightly"}},
			EventTrigger{SourceKind: SourcePipelines, Events: []string{EventIngestionFinished}, Sources: []string{}, Filter: Filters{Pipelines: []string{"nightly"}, Result: ResultSucceeded}}},
		{[]string{legacyIngestionFailed}, nil,
			EventTrigger{SourceKind: SourcePipelines, Events: []string{EventIngestionFinished}, Sources: []string{}, Filter: Filters{Pipelines: []string{}, Result: ResultFailed}}},
		{[]string{legacyIngestionCompleted, legacyIngestionFailed}, nil,
			EventTrigger{SourceKind: SourcePipelines, Events: []string{EventIngestionFinished}, Sources: []string{}, Filter: Filters{Pipelines: []string{}}}},
	}
	for _, tc := range cases {
		in := validInput()
		in.Trigger = Trigger{Type: TriggerEvent, Events: tc.events, Filter: tc.filter, CooldownSeconds: 300}
		task, err := s.definition(in)
		if err != nil {
			t.Fatalf("%v: %v", tc.events, err)
		}
		if !reflect.DeepEqual(*task.Trigger.On, tc.want) {
			t.Errorf("%v: got %+v, want %+v", tc.events, *task.Trigger.On, tc.want)
		}
		if task.Trigger.Repeat != RepeatEveryTime || task.Trigger.Events != nil {
			t.Errorf("%v: the old cooldown and list are not kept: %+v", tc.events, task.Trigger)
		}
	}
}

// A manual task runs only when asked, so whatever else the trigger carries is dropped rather than kept to mislead a reader.
func TestManualTriggerKeepsNothingElse(t *testing.T) {
	s := testService()
	in := validInput()
	at := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	in.Trigger = Trigger{Type: TriggerManual, RunAt: &at, Cron: "0 9 * * *", Events: []string{EventAssetCreated}}
	task, err := s.definition(in)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(task.Trigger, Trigger{Type: TriggerManual}) {
		t.Errorf("trigger = %+v, want manual alone", task.Trigger)
	}
}
