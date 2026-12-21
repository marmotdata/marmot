package kafkaconnect

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
)

// The fake worker's write endpoints, which change a connector's status the way Connect does: pause and resume flip the connector and its tasks, a restart puts what it restarts back to RUNNING. Pause and resume apply at once here, where a real worker applies them a moment after answering.

func (f *fakeConnect) status(name string) connectorStatus {
	var s connectorStatus
	if err := json.Unmarshal(f.connectors[name]["status"], &s); err != nil {
		panic(err)
	}
	return s
}

func (f *fakeConnect) setStatus(name string, s connectorStatus) {
	encoded, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	f.connectors[name]["status"] = encoded
}

// setStates sets a connector's state and, when given, its tasks' states in id order.
func (f *fakeConnect) setStates(name, connectorState string, tasks ...string) *fakeConnect {
	s := f.status(name)
	s.Connector.State = connectorState
	for i, state := range tasks {
		s.Tasks[i].State = state
		if state == stateFailed {
			s.Tasks[i].Trace = "org.apache.kafka.connect.errors.ConnectException: task " + strconv.Itoa(i) + " died"
		} else {
			s.Tasks[i].Trace = ""
		}
	}
	f.setStatus(name, s)
	return f
}

func (f *fakeConnect) serveAction(w http.ResponseWriter, r *http.Request, rest string) {
	f.actions = append(f.actions, r.Method+" "+r.URL.RequestURI())
	parts := strings.Split(rest, "/")
	name := parts[0]
	if _, ok := f.connectors[name]; !ok {
		http.Error(w, `{"error_code":404,"message":"Connector `+name+` not found"}`, http.StatusNotFound)
		return
	}
	if f.actionStatus != 0 {
		http.Error(w, `{"error_code":409,"message":"Cannot complete request because of a conflicting operation (e.g. worker rebalance)"}`, f.actionStatus)
		return
	}
	s := f.status(name)
	switch {
	case r.Method == http.MethodPut && len(parts) == 2 && (parts[1] == "pause" || parts[1] == "resume"):
		state := statePaused
		if parts[1] == "resume" {
			state = stateRunning
		}
		s.Connector.State = state
		for i := range s.Tasks {
			s.Tasks[i].State = state
		}
		f.setStatus(name, s)
		w.WriteHeader(http.StatusAccepted)
	case r.Method == http.MethodPost && len(parts) == 2 && parts[1] == "restart":
		q := r.URL.Query()
		includeTasks, onlyFailed := q.Get("includeTasks") == "true", q.Get("onlyFailed") == "true"
		if f.oldWorker || (!includeTasks && !onlyFailed) {
			if !onlyFailed || s.Connector.State == stateFailed {
				s.Connector.State, s.Connector.Trace = stateRunning, ""
			}
			f.setStatus(name, s)
			w.WriteHeader(http.StatusNoContent)
			return
		}
		answer := s
		answer.Tasks = nil
		if !onlyFailed || s.Connector.State == stateFailed {
			s.Connector.State, s.Connector.Trace = stateRunning, ""
			answer.Connector.State = "RESTARTING"
		}
		if includeTasks {
			for i := range s.Tasks {
				if !onlyFailed || s.Tasks[i].State == stateFailed {
					s.Tasks[i].State, s.Tasks[i].Trace = stateRunning, ""
					answer.Tasks = append(answer.Tasks, taskStatus{ID: s.Tasks[i].ID, State: "RESTARTING", WorkerID: s.Tasks[i].WorkerID})
				}
			}
		}
		f.setStatus(name, s)
		w.WriteHeader(http.StatusAccepted)
		_ = json.NewEncoder(w).Encode(answer)
	case r.Method == http.MethodPost && len(parts) == 4 && parts[1] == "tasks" && parts[3] == "restart":
		id, _ := strconv.Atoi(parts[2])
		for i := range s.Tasks {
			if s.Tasks[i].ID == id {
				s.Tasks[i].State, s.Tasks[i].Trace = stateRunning, ""
				f.setStatus(name, s)
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
		http.Error(w, `{"error_code":404,"message":"Unknown task"}`, http.StatusNotFound)
	default:
		http.Error(w, `{"error_code":405,"message":"HTTP 405 Method Not Allowed"}`, http.StatusMethodNotAllowed)
	}
}
