package salesforce

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Triggers watch Salesforce and report new high-priority Cases as typed events. They only ever read. Which triggers run, and every parameter they take, comes from the runner's own local policy, which passes them to Watch: Marmot never sends a trigger or a parameter to the plugin, it only receives the events.

const (
	triggerCaseOpened = "case_opened"

	defaultPollSeconds = 60
	// maxSeen bounds the Cases remembered between polls; the oldest are forgotten first.
	maxSeen = 5000
	// soqlDateTime is how a SOQL date and time literal is written, in UTC.
	soqlDateTime = "2006-01-02T15:04:05Z"
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name:    triggerCaseOpened,
		Version: 1,
		Title:   "New high-priority Case on a watched queue",
		Description: "Fires once per Case when an open Case owned by a watched queue has one of the priorities named, whether it arrived that way or was raised to it. " +
			"It reads Cases changed since the previous poll, so Cases already at that priority when the watch starts do not fire. The subject travels only as untrusted detail; the customer's contact details are never read.",
		Targets:    []pluginsdk.TargetKind{kindCase},
		Conditions: []string{"priority"},
		Params: []pluginsdk.ToolParam{
			{Name: "queues", Description: "IDs of the queues to watch", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 18, Pattern: `00G[A-Za-z0-9]{12}([A-Za-z0-9]{3})?`},
			{Name: "priorities", Description: "Case priority values to report, as the org's Priority picklist names them. Defaults to High", Type: pluginsdk.ParamStringList, MaxItems: 16, MaxLength: 40, Pattern: `[A-Za-z0-9 _-]{1,40}`},
			{Name: "poll_seconds", Description: "How often to ask Salesforce. Defaults to 60", Type: pluginsdk.ParamInt, Min: 30, Max: 600},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch runs one trigger until ctx ends. Anything wrong with its parameters or access fails on the first poll, before any event, so a runner whose policy asks for something Salesforce will not allow learns so when it starts rather than by silence.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerCaseOpened {
		return status.Errorf(codes.InvalidArgument, "unknown trigger %q", trigger)
	}
	st, err := s.loadConfig(rawConfig)
	if err != nil {
		return err
	}
	w, err := newCaseWatch(params, emit, s.clock)
	if err != nil {
		return err
	}
	if w.c, err = s.newAPIClient(ctx, st, "marmot-plugin-salesforce/triggers"); err != nil {
		return err
	}
	return w.run(ctx)
}

// caseWatch polls Salesforce for one case_opened trigger.
type caseWatch struct {
	c          *client
	emit       func(pluginsdk.TriggerEvent) error
	now        func() time.Time
	queues     []string
	priorities []string
	poll       time.Duration
	// fired holds the Cases already reported or seen at the start; order lists them oldest first, for forgetting.
	fired map[string]bool
	order []string
	// primed is set after the first poll, which only records what is already open.
	primed bool
}

func newCaseWatch(params map[string]any, emit func(pluginsdk.TriggerEvent) error, now func() time.Time) (*caseWatch, error) {
	queues, _ := params["queues"].([]string)
	if len(queues) == 0 {
		return nil, status.Error(codes.InvalidArgument, "queues: name at least one queue to watch")
	}
	for _, q := range queues {
		if !queuePattern.MatchString(q) {
			return nil, status.Errorf(codes.InvalidArgument, "queues: %q is not a queue ID", q)
		}
	}
	prios, _ := params["priorities"].([]string)
	if len(prios) == 0 {
		prios = []string{"High"}
	}
	pollSeconds, ok := pluginsdk.ToolRequest{Params: params}.IntParam("poll_seconds")
	if !ok {
		pollSeconds = defaultPollSeconds
	}
	return &caseWatch{
		emit: emit, now: now, queues: queues, priorities: prios,
		poll:  time.Duration(pollSeconds) * time.Second,
		fired: map[string]bool{},
	}, nil
}

func (w *caseWatch) run(ctx context.Context) error {
	if err := w.pollOnce(ctx); err != nil {
		return err
	}
	ticker := time.NewTicker(w.poll)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-ticker.C:
		}
		if err := w.pollOnce(ctx); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			// A credential that stops working ends the watch; anything else is retried on the next poll.
			if s := statusOf(err); s == http.StatusUnauthorized || s == http.StatusForbidden {
				return status.Error(codes.PermissionDenied, err.Error())
			}
			log.Warn().Err(err).Msg("Salesforce poll failed; trying again at the next poll")
		}
	}
}

// caseRow is what the watch reads of a Case: no contact, account or description, only the subject as detail.
type caseRow struct {
	ID         string  `json:"Id"`
	CaseNumber string  `json:"CaseNumber"`
	Subject    *string `json:"Subject"`
	Priority   string  `json:"Priority"`
	Status     string  `json:"Status"`
	OwnerID    string  `json:"OwnerId"`
	Owner      *struct {
		Name string `json:"Name"`
	} `json:"Owner"`
}

// query asks for the open Cases on the watched queues at a watched priority changed within the last few polls. SOQL date and time literals are UTC, so the window does not depend on the user's time zone; Cases seen twice are told apart by ID.
func (w *caseWatch) query() string {
	since := w.now().UTC().Add(-2*w.poll - 2*time.Minute).Format(soqlDateTime)
	quote := func(values []string) string {
		out := make([]string, len(values))
		for i, v := range values {
			out[i] = soqlString(v)
		}
		return strings.Join(out, ", ")
	}
	return "SELECT Id, CaseNumber, Subject, Priority, Status, OwnerId, Owner.Name FROM Case" +
		" WHERE IsClosed = false AND OwnerId IN (" + quote(w.queues) + ") AND Priority IN (" + quote(w.priorities) + ")" +
		" AND SystemModstamp >= " + since + " ORDER BY SystemModstamp, Id"
}

func (w *caseWatch) pollOnce(ctx context.Context) error {
	rows, err := queryAll[caseRow](ctx, w.c, w.query())
	if err != nil {
		return fmt.Errorf("listing Cases: %w", err)
	}
	now := w.now()
	for _, r := range rows {
		if !idPattern.MatchString(r.ID) || !slices.Contains(w.priorities, r.Priority) || w.fired[r.ID] {
			continue
		}
		w.remember(r.ID)
		if !w.primed {
			continue
		}
		if err := w.emit(caseEvent(r, now)); err != nil {
			return err
		}
	}
	w.primed = true
	return nil
}

func (w *caseWatch) remember(id string) {
	w.fired[id] = true
	w.order = append(w.order, id)
	for len(w.order) > maxSeen {
		delete(w.fired, w.order[0])
		w.order = w.order[1:]
	}
}

func caseEvent(r caseRow, at time.Time) pluginsdk.TriggerEvent {
	facts := map[string]any{
		"condition":   "priority",
		"case_number": r.CaseNumber,
		"case_id":     r.ID,
		"priority":    capText(oneLine(r.Priority), pluginsdk.MaxTriggerFactLength),
		"status":      capText(oneLine(r.Status), pluginsdk.MaxTriggerFactLength),
		"queue_id":    r.OwnerID,
	}
	if r.Owner != nil && r.Owner.Name != "" {
		facts["queue"] = capText(oneLine(r.Owner.Name), pluginsdk.MaxTriggerFactLength)
	}
	return pluginsdk.TriggerEvent{
		Trigger:     triggerCaseOpened,
		Target:      pluginsdk.TriggerTarget{Kind: kindCase, Namespace: r.OwnerID, Name: r.CaseNumber},
		Facts:       facts,
		ObservedAt:  at,
		Detail:      oneLine(str(r.Subject)),
		Fingerprint: pluginsdk.TriggerFingerprint(triggerCaseOpened, "priority", r.ID, r.Priority),
	}
}
