package dagster

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"sync"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// fakeTools is a Dagster webserver for the tools and the trigger. It answers the GraphQL documents in client_tools.go with the shapes a Dagster 1.13.35 webserver returns, as read from the e2e fixture's live schema, and keeps runs, schedule and sensor states and materializations in memory. Repositories come from repositoriesFixture: code location defs.py with etl_job (schedule etl_schedule, sensor etl_sensor) and orders_job.
type fakeTools struct {
	t  *testing.T
	mu sync.Mutex

	runs             []map[string]any
	schedules        map[string]string
	sensors          map[string]string
	sensorTargets    map[string][]string
	materializations map[string][]map[string]any
	events           map[string][]map[string]any
	// fail answers an operation with this HTTP status.
	fail  map[string]int
	calls []fakeCall
	srv   *httptest.Server
}

type fakeCall struct {
	Op   string
	Vars map[string]any
}

var opName = regexp.MustCompile(`^(?:query|mutation) (\w+)`)

func newFakeTools(t *testing.T) *fakeTools {
	f := &fakeTools{
		t:                t,
		schedules:        map[string]string{"etl_schedule": "RUNNING"},
		sensors:          map[string]string{"etl_sensor": "STOPPED", "orphan_sensor": "STOPPED"},
		sensorTargets:    map[string][]string{"etl_sensor": {"etl_job"}},
		materializations: map[string][]map[string]any{},
		events:           map[string][]map[string]any{},
		fail:             map[string]int{},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeTools) config(extra map[string]any) pluginsdk.RawConfig {
	cfg := pluginsdk.RawConfig{"host": f.srv.URL, "zone": "prod"}
	for k, v := range extra {
		cfg[k] = v
	}
	return cfg
}

// run adds a run, newest last; times are epoch seconds and end is 0 for a run still going.
func (f *fakeTools) run(job, id, status string, end float64, extra map[string]any) map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	r := map[string]any{
		"runId": id, "jobName": job, "status": status,
		"creationTime": 1797790000.5, "startTime": 1797790001.25, "endTime": nil, "updateTime": 1797790002.0,
		"parentRunId": nil, "rootRunId": nil, "canTerminate": status == "STARTED" || status == "QUEUED",
		"runConfig":        map[string]any{"ops": map[string]any{"load": map[string]any{"config": map[string]any{"password": "s3cr3t", "limit": 5}}}},
		"repositoryOrigin": map[string]any{"repositoryLocationName": "defs.py", "repositoryName": "__repository__"},
		"tags":             []any{map[string]any{"key": "team", "value": "data"}},
		"stepStats":        []any{},
	}
	if end > 0 {
		r["endTime"] = end
		r["updateTime"] = end
	}
	for k, v := range extra {
		r[k] = v
	}
	f.runs = append(f.runs, r)
	return r
}

func (f *fakeTools) callsTo(op string) []fakeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []fakeCall
	for _, c := range f.calls {
		if c.Op == op {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeTools) serve(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	m := opName.FindStringSubmatch(req.Query)
	if m == nil {
		http.Error(w, "no operation name", http.StatusBadRequest)
		return
	}
	op := m[1]
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, fakeCall{Op: op, Vars: req.Variables})
	if code := f.fail[op]; code != 0 {
		http.Error(w, "unavailable", code)
		return
	}
	data, err := f.answer(op, req.Variables)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	if s, ok := data.(string); ok {
		_, _ = w.Write([]byte(s))
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
}

func str2(v any) string { s, _ := v.(string); return s }

func (f *fakeTools) findRun(id string) map[string]any {
	for _, r := range f.runs {
		if r["runId"] == id {
			return r
		}
	}
	return nil
}

func (f *fakeTools) answer(op string, vars map[string]any) (any, error) {
	switch op {
	case "MarmotRepositories":
		return repositoriesFixture, nil
	case "MarmotToolRuns":
		filter, _ := vars["filter"].(map[string]any)
		limit := int(vars["limit"].(float64))
		var statuses []string
		if l, ok := filter["statuses"].([]any); ok {
			for _, s := range l {
				statuses = append(statuses, s.(string))
			}
		}
		results := []any{}
		for i := len(f.runs) - 1; i >= 0 && len(results) < limit; i-- {
			r := f.runs[i]
			if job := str2(filter["pipelineName"]); job != "" && r["jobName"] != job {
				continue
			}
			if len(statuses) > 0 && !contains(statuses, r["status"].(string)) {
				continue
			}
			if after, ok := filter["updatedAfter"].(float64); ok {
				if u, _ := r["updateTime"].(float64); u <= after {
					continue
				}
			}
			results = append(results, r)
		}
		return map[string]any{"runsOrError": map[string]any{"__typename": "Runs", "results": results}}, nil
	case "MarmotToolRun":
		r := f.findRun(str2(vars["runId"]))
		if r == nil {
			return map[string]any{"runOrError": map[string]any{"__typename": "RunNotFoundError", "message": "Run " + str2(vars["runId"]) + " could not be found."}}, nil
		}
		out := map[string]any{"__typename": "Run"}
		for k, v := range r {
			out[k] = v
		}
		return map[string]any{"runOrError": out}, nil
	case "MarmotRunLogs":
		evs := f.events[str2(vars["runId"])]
		start := 0
		if c := str2(vars["afterCursor"]); c != "" {
			_, _ = fmt.Sscanf(c, "c%d", &start)
		}
		limit := int(vars["limit"].(float64))
		end := min(start+limit, len(evs))
		page := evs[start:end]
		if page == nil {
			page = []map[string]any{}
		}
		return map[string]any{"logsForRun": map[string]any{"__typename": "EventConnection", "cursor": fmt.Sprintf("c%d", end), "hasMore": end < len(evs), "events": page}}, nil
	case "MarmotMaterializations":
		key, _ := json.Marshal(vars["assetKey"].(map[string]any)["path"])
		mats, ok := f.materializations[string(key)]
		if mats == nil {
			mats = []map[string]any{}
		}
		return map[string]any{"assetOrError": map[string]any{"__typename": "Asset", "hasDefinitionOrRecord": ok, "assetMaterializations": mats}}, nil
	case "MarmotConfigValid":
		cfg, _ := vars["runConfigData"].(map[string]any)
		if _, bad := cfg["bad"]; bad {
			return map[string]any{"isPipelineConfigValid": map[string]any{"__typename": "RunConfigValidationInvalid", "errors": []any{map[string]any{"message": `Received unexpected config entry "bad" at the root.`}}}}, nil
		}
		return map[string]any{"isPipelineConfigValid": map[string]any{"__typename": "PipelineConfigValidationValid"}}, nil
	case "MarmotLaunchRun":
		params := vars["executionParams"].(map[string]any)
		sel := params["selector"].(map[string]any)
		id := fmt.Sprintf("00000000-0000-4000-8000-%012d", len(f.runs)+1)
		r := map[string]any{"runId": id, "jobName": sel["jobName"], "status": "STARTING", "creationTime": 1797800000.0, "canTerminate": true,
			"runConfig": params["runConfigData"], "tags": params["executionMetadata"].(map[string]any)["tags"], "stepStats": []any{},
			"repositoryOrigin": map[string]any{"repositoryLocationName": sel["repositoryLocationName"], "repositoryName": sel["repositoryName"]}}
		f.runs = append(f.runs, r)
		return map[string]any{"launchRun": map[string]any{"__typename": "LaunchRunSuccess", "run": map[string]any{"runId": id, "status": "STARTING"}}}, nil
	case "MarmotReexecute":
		params := vars["reexecutionParams"].(map[string]any)
		parent := f.findRun(str2(params["parentRunId"]))
		id := fmt.Sprintf("00000000-0000-4000-8000-%012d", len(f.runs)+1)
		f.runs = append(f.runs, map[string]any{"runId": id, "jobName": parent["jobName"], "status": "STARTING", "creationTime": 1797800000.0, "parentRunId": parent["runId"], "tags": params["extraTags"], "stepStats": []any{}})
		return map[string]any{"launchRunReexecution": map[string]any{"__typename": "LaunchRunSuccess", "run": map[string]any{"runId": id, "status": "STARTING"}}}, nil
	case "MarmotTerminate":
		r := f.findRun(str2(vars["runId"]))
		r["status"], r["canTerminate"] = "CANCELING", false
		return map[string]any{"terminateRun": map[string]any{"__typename": "TerminateRunSuccess", "run": map[string]any{"status": "STARTED"}}}, nil
	case "MarmotSchedule", "MarmotSensor":
		sel := vars["selector"].(map[string]any)
		if sel["repositoryLocationName"] != "defs.py" {
			return nil, fmt.Errorf("unknown location")
		}
		if op == "MarmotSchedule" {
			name := str2(sel["scheduleName"])
			st, ok := f.schedules[name]
			if !ok {
				return map[string]any{"scheduleOrError": map[string]any{"__typename": "ScheduleNotFoundError", "message": "Schedule " + name + " could not be found."}}, nil
			}
			return map[string]any{"scheduleOrError": map[string]any{"__typename": "Schedule", "name": name, "pipelineName": "etl_job", "scheduleState": map[string]any{"id": "sched-" + name, "status": st}}}, nil
		}
		name := str2(sel["sensorName"])
		st, ok := f.sensors[name]
		if !ok {
			return map[string]any{"sensorOrError": map[string]any{"__typename": "SensorNotFoundError", "message": "Could not find sensor " + name}}, nil
		}
		targets := []any{}
		for _, j := range f.sensorTargets[name] {
			targets = append(targets, map[string]any{"pipelineName": j})
		}
		return map[string]any{"sensorOrError": map[string]any{"__typename": "Sensor", "name": name, "targets": targets, "sensorState": map[string]any{"id": "sensor-" + name, "status": st}}}, nil
	case "MarmotStartSchedule":
		name := str2(vars["selector"].(map[string]any)["scheduleName"])
		f.schedules[name] = "RUNNING"
		return map[string]any{"startSchedule": map[string]any{"__typename": "ScheduleStateResult", "scheduleState": map[string]any{"status": "RUNNING"}}}, nil
	case "MarmotStopSchedule":
		f.schedules[str2(vars["id"])[len("sched-"):]] = "STOPPED"
		return map[string]any{"stopRunningSchedule": map[string]any{"__typename": "ScheduleStateResult", "scheduleState": map[string]any{"status": "STOPPED"}}}, nil
	case "MarmotStartSensor":
		name := str2(vars["selector"].(map[string]any)["sensorName"])
		f.sensors[name] = "RUNNING"
		return map[string]any{"startSensor": map[string]any{"__typename": "Sensor", "sensorState": map[string]any{"status": "RUNNING"}}}, nil
	case "MarmotStopSensor":
		f.sensors[str2(vars["id"])[len("sensor-"):]] = "STOPPED"
		return map[string]any{"stopSensor": map[string]any{"__typename": "StopSensorMutationResult", "instigationState": map[string]any{"status": "STOPPED"}}}, nil
	}
	return nil, fmt.Errorf("unexpected operation %s", op)
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}
