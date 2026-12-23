package tasks

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/llm"
)

// namedCatalogue is a company with pipelines of its own and an Airflow with DAGs, some under the same names.
func namedCatalogue(said string) *draftCatalogue {
	return &draftCatalogue{
		said: strings.ToLower(said), jobsKnown: true, tools: map[string]draftTool{},
		Events: []draftEventSource{
			{Kind: SourceCatalogue, Events: []draftEventInfo{{Name: EventAssetCreated}, {Name: EventAssetSchemaChanged}}},
			{Kind: SourcePipelines, Events: []draftEventInfo{{Name: EventIngestionFinished}}, Pipelines: []string{"brightwater", "brightwater-airflow", "Harbour Sync", "fleet_gps_loader", "stock", "till"}},
			{Kind: SourcePlugin, Plugin: "airflow", Sources: []string{"brightwater-airflow"}, Events: []draftEventInfo{{Name: "dag_run_failed", Title: "DAG run failed", Conditions: []string{"failed"}}}},
			{Kind: SourcePlugin, Plugin: "kubernetes", Sources: []string{"till"}, Events: []draftEventInfo{{Name: "workload_unhealthy", Title: "Unhealthy workload"}}},
		},
		jobs: []namedJob{{name: "nightly_billing", typ: "Pipeline", provider: "Airflow"}, {name: "Till", typ: "DAG", provider: "Airflow"}},
	}
}

var (
	onDAG       = Trigger{Type: TriggerEvent, On: &EventTrigger{SourceKind: SourcePlugin, Plugin: "airflow", Events: []string{"dag_run_failed"}}}
	onUnhealthy = Trigger{Type: TriggerEvent, On: &EventTrigger{SourceKind: SourcePlugin, Plugin: "kubernetes", Events: []string{"workload_unhealthy"}}}
	onCreated   = Trigger{Type: TriggerEvent, On: &EventTrigger{SourceKind: SourceCatalogue, Events: []string{EventAssetCreated}}}
	onDaily     = Trigger{Type: TriggerSchedule, Cron: "0 0 * * *"}
	onAsk       = Trigger{Type: TriggerManual}
)

func onRuns(result string, pipelines ...string) Trigger {
	return Trigger{Type: TriggerEvent, On: &EventTrigger{SourceKind: SourcePipelines, Events: []string{EventIngestionFinished}, Filter: Filters{Pipelines: pipelines, Result: result}}}
}

// An agent once listened to Airflow's DAGs for the failure of a pipeline of Marmot's own, which it would never have heard.
func TestADraftHearsWhatThePersonNamed(t *testing.T) {
	for _, c := range []struct {
		said string
		tr   Trigger
		// want is the trigger's words once it is put right, empty where it is right already and "manual" where nothing can start it.
		want string
	}{
		{"If the brightwater pipeline ever falls over, send me a note saying what went wrong", onDAG, "when an ingestion run of brightwater fails"},
		{"If the brightwater pipeline ever falls over, send me a note saying what went wrong", onDaily, "when an ingestion run of brightwater fails"},
		{"Ping me with the cause whenever Harbour Sync breaks", onDAG, "when an ingestion run of Harbour Sync fails"},
		{"Write up what happened each time fleet gps loader errors out", onAsk, "when an ingestion run of fleet_gps_loader fails"},
		{"As soon as the import called stock is done, count the rows in stock_levels", onDaily, "when an ingestion run of stock finishes"},
		{"I want to know why, any time brightwater-airflow crashes", onDAG, "when an ingestion run of brightwater-airflow fails"},
		{"Should the harbour-sync job go down, list its last five runs", onDAG, "when an ingestion run of Harbour Sync fails"},
		{"Tell the team the moment fleet_gps_loader finishes successfully", onRuns(ResultSucceeded, "stock"), "when an ingestion run of fleet_gps_loader succeeds"},
		{"When the brightwater or stock pipeline fails, explain it", onRuns(ResultFailed, "stock"), "when an ingestion run of brightwater or stock fails"},
		{"When the stock ingestion fails, tell me", onRuns(ResultSucceeded, "stock"), "when an ingestion run of stock fails"},
		{"When the nightly_billing pipeline fails, tell me which step it was", onRuns("", ""), "when an event arrives: DAG run failed"},
		{"Whenever our nightly billing DAG falls over, say why", onRuns(ResultFailed), "when an event arrives: DAG run failed"},
		{"When the brightwater DAG fails, say why", onRuns(ResultFailed, "brightwater"), "when an event arrives: DAG run failed"},
		{"Each time nightly_billing finishes, count the invoices", onRuns(""), "manual"},
		// Written after the check was, none of them used to shape it
		{"Upon failure of brightwater, summarise the error in two lines", onDaily, "when an ingestion run of brightwater fails"},
		{"Drop me a line if anything goes wrong with harbour_sync", onDAG, "when an ingestion run of Harbour Sync fails"},
		{"The overnight people need to hear about it when the stock load stops half way", onAsk, "when an ingestion run of stock finishes"},
		{"Once Brightwater has finished, work out how many bags came in", onDaily, "when an ingestion run of brightwater finishes"},
		{"In the event that our Fleet GPS Loader pipeline is unsuccessful, tell me the reason", onDAG, "when an ingestion run of fleet_gps_loader fails"},
		{"My boss shouts whenever there's an error in the brightwater ingestion, so explain it to me first", onDAG, "when an ingestion run of brightwater fails"},
		{"Whenever a column is dropped from the stock table, tell me", onCreated, ""},
		{"When the orders table in brightwater has a row with an error, list it", onCreated, ""},
		{"On weekdays at 9 tell me if the stock import failed", onDaily, ""},

		{"If the brightwater pipeline ever falls over, send me a note", onRuns(ResultFailed, "brightwater"), ""},
		{"When any pipeline fails, explain it", onRuns(ResultFailed), ""},
		{"When a DAG in brightwater-airflow fails, tell me which task it was", onDAG, ""},
		{"When something in till is unhealthy, look at it", onUnhealthy, ""},
		{"When the nightly_billing pipeline fails, tell me", onDAG, ""},
		{"When a new table turns up in brightwater, describe it", onCreated, ""},
		{"Every morning, if the brightwater pipeline failed overnight, tell me why", onDaily, ""},
		{"When I ask, say how the brightwater pipeline did", onAsk, ""},
		{"Count the rows in the stock table", onAsk, ""},
		{"Every Monday compare stock with last week", onDaily, ""},
		{"When an Airflow DAG run fails, tell me why", onDAG, ""},
	} {
		cat := namedCatalogue(c.said)
		issues := cat.startIssues(c.tr)
		if c.want == "" {
			if len(issues) != 0 {
				t.Errorf("%q on %s is right as it is: %+v", c.said, c.tr.Words(), issues)
			}
			continue
		}
		if len(issues) != 1 || issues[0].Code != codeCannotHear || issues[0].Note == "" || issues[0].Fix == "" {
			t.Errorf("%q on %s never hears it: %+v", c.said, c.tr.Words(), issues)
			continue
		}
		p, note, ok := cat.settleStart(proposedTask{When: proposedWhen{Type: c.tr.Type, Event: c.tr.On}}, c.said)
		if n := cat.namedAsStart(); n.mayBeAWord {
			// One bare word: the model and the person are told what would hear it, and Marmot changes nothing itself
			if ok || cat.rightStart(n).words() != c.want {
				t.Errorf("%q: put right %t, told %s", c.said, ok, cat.rightStart(n).words())
			}
			continue
		}
		if !ok || note == "" {
			t.Errorf("%q is certain enough to put right", c.said)
			continue
		}
		if c.want == "manual" {
			if p.When.Type != TriggerManual || !strings.Contains(note, "only when someone runs it") {
				t.Errorf("%q: %+v %q", c.said, p.When, note)
			}
			continue
		}
		if p.When.Event == nil || p.When.Event.words() != c.want {
			t.Errorf("%q starts %+v, want %q", c.said, p.When.Event, c.want)
			continue
		}
		if left := cat.startIssues(Trigger{Type: TriggerEvent, On: p.When.Event}); len(left) != 0 {
			t.Errorf("%q put right is right: %+v", c.said, left)
		}
	}
}

func TestADraftSaysWhichOfTwoOfOneNameItHears(t *testing.T) {
	for _, c := range []struct {
		tr   Trigger
		want string
	}{{onDAG, "listens to the Airflow DAG"}, {onRuns(ResultFailed, "till"), "listens to Marmot's pipeline"}} {
		issues := namedCatalogue("When the till pipeline fails, tell me").startIssues(c.tr)
		if len(issues) != 1 || issues[0].Code != codeTwoNames || issues[0].Fix != "" || !strings.Contains(issues[0].Note, c.want) {
			t.Errorf("%+v", issues)
		}
	}
	if issues := namedCatalogue("When the falcon-loader pipeline fails, tell me").startIssues(onRuns(ResultFailed)); len(issues) != 1 || issues[0].Code != codeNoName || !strings.Contains(issues[0].Note, "falcon-loader") {
		t.Errorf("a name nothing has is said: %+v", issues)
	}
}

// An "if" further on is a step of the job, so what the draft runs on is left alone and only noted.
func TestAStepOfTheJobDoesNotStartIt(t *testing.T) {
	for _, said := range []string{
		"Count the vans in the yard. If the brightwater pipeline failed, say the count may be old",
		"List the open jobs and if the stock import failed say so",
	} {
		if _, _, ok := namedCatalogue(said).settleStart(proposedTask{}, said); ok {
			t.Errorf("%q was changed to start on the pipeline", said)
		}
	}
}

// jobCatalog finds assets by name, as the catalog's search does.
type jobCatalog struct {
	*fakeCatalog
	jobs [][3]string
}

func (c jobCatalog) Search(_ context.Context, f asset.SearchFilter, _ bool) ([]*asset.Asset, int, asset.AvailableFilters, error) {
	var out []*asset.Asset
	for _, j := range c.jobs {
		if strings.Contains(oneName(j[0]), oneName(f.Query)) {
			out = append(out, &asset.Asset{Name: &j[0], Type: j[1], Providers: []string{j[2]}})
		}
	}
	return out, len(out), asset.AvailableFilters{}, nil
}

func TestADraftForAPipelineOfMarmotsOwnIsPutRight(t *testing.T) {
	a := newActionHarness(t)
	a.localPipeline(t, "laundry", localPlugin)
	a.access.perms = append(a.access.perms, "ingestion:view")
	a.svc.catalog = jobCatalog{a.catalog, [][3]string{{"laundry_daily", "DAG", "Airflow"}}}
	wrong := reply(toolCall("c1", draftToolName, map[string]any{
		"name": "Laundry watch", "summary": "Runs daily and restarts it.", "steps": []string{"Restart it"},
		"instructions": "Use workload_status on laundry, then rollout_restart.", "assumptions": []string{"laundry is a deployment"},
		"when":  map[string]any{"type": "event", "event": map[string]any{"source_kind": "plugin", "plugin": "kubernetes", "events": []string{"workload_unhealthy"}}},
		"tools": []map[string]any{{"source": servedSource, "action": "workload_status", "reason": "x"}, {"source": servedSource, "action": "rollout_restart", "reason": "x"}},
	}))
	a.model.replies = []func(llm.Turn) *llm.Reply{wrong, wrong, wrong}
	said := "If the laundry pipeline ever falls over, send me a note saying what went wrong"
	d, err := a.svc.Draft(t.Context(), a.alice, DraftInput{Description: said})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(a.model.turns[1].Results[0].Content, `"pipelines":["laundry"]`) {
		t.Errorf("the model is shown the right start: %s", a.model.turns[1].Results[0].Content)
	}
	if d.Trigger.On == nil || d.Trigger.On.SourceKind != SourcePipelines || !slices.Equal(d.Trigger.On.Filter.Pipelines, []string{"laundry"}) || d.Trigger.On.Filter.Result != ResultFailed {
		t.Fatalf("it listens to the pipeline: %+v", d.Trigger.On)
	}
	if d.Prompt != said || len(d.Reads)+len(d.Writes)+len(d.Assumptions) != 0 || len(d.Dropped) != 1 || !strings.Contains(d.Dropped[0], "the pipeline laundry") {
		t.Errorf("nothing of what was built around the wrong thing is left: %+v", d)
	}
	if _, err := a.svc.Create(t.Context(), a.alice, Input{Name: d.Name, Prompt: d.Prompt, Trigger: d.Trigger, DraftID: d.ID}); err != nil {
		t.Errorf("it saves: %v", err)
	}
}

// A pipeline may be called by a word people use for something else, and then only the note says what the draft would not hear.
func TestAStartIsNotReplacedOverAWordThatMayBeNoName(t *testing.T) {
	for said, settled := range map[string]bool{
		"When stock runs low, tell me what to order":                false,
		"When the till is down to 10 pounds, tell me":               false,
		"When stock in the shop fails to match the orders, list it": false,
		"When the stock pipeline fails, say why":                    true,
		"When the pipeline called stock fails, say why":             true,
		"Whenever fleet gps loader errors out, say why":             true,
	} {
		p := proposedTask{Instructions: "Work it out.", When: proposedWhen{Type: TriggerEvent, Event: onDAG.On}}
		if _, _, ok := namedCatalogue(said).settleStart(p, said); ok != settled {
			t.Errorf("%q: %t", said, ok)
		}
	}
}

// An alert can be about a pipeline, so where the model chose one its draft is left as it is and only the note says what it hears.
func TestAStartOnAnAlertAboutAPipelineIsNotReplaced(t *testing.T) {
	const said = "When an alert says the brightwater pipeline failed, find out why"
	c := namedCatalogue(said)
	p := proposedTask{Instructions: "Read the alert and look at the pipeline.", When: proposedWhen{Type: TriggerEvent, Event: &EventTrigger{SourceKind: SourceAlert}}}
	if got, _, ok := c.settleStart(p, said); ok || got.Instructions != p.Instructions {
		t.Errorf("replaced: %+v", got)
	}
	p.When.Event = onDAG.On
	if got, _, ok := c.settleStart(p, said); !ok || got.When.Event.SourceKind != SourcePipelines {
		t.Errorf("not put right: %+v", got)
	}
}
