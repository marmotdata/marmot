package tasks

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/robfig/cron/v3"

	"github.com/marmotdata/marmot/internal/core/llm"
)

const (
	maxNameRunes        = 255
	maxDescriptionRunes = 2000
	maxPromptRunes      = 8000
	maxSources          = 50
	maxFilterValues     = 50

	// minScheduleInterval is the least time between two runs of a schedule. A run costs money, so a schedule cannot fire every minute.
	minScheduleInterval = 5 * time.Minute
)

var cronParser = cron.NewParser(cron.Minute | cron.Hour | cron.Dom | cron.Month | cron.Dow)

// parseCron parses a five field cron expression. Its time zone is kept beside it and never in it.
func parseCron(expr string) (cron.Schedule, error) {
	if strings.Contains(expr, "TZ=") {
		return nil, fmt.Errorf("a time zone goes in time_zone and not in the expression")
	}
	return cronParser.Parse(expr)
}

// maxBudgetUSD is the most a monthly budget can be, which the refusal of a higher one names.
const maxBudgetUSD = 1_000_000

// definition validates in and returns the task it describes, with defaults filled in. The result has no owner and no schedule position; the service sets those.
func (s *Service) definition(in Input) (*Task, error) {
	t := &Task{
		Name:        strings.TrimSpace(in.Name),
		Description: strings.TrimSpace(in.Description),
		Prompt:      strings.TrimSpace(in.Prompt),
		Enabled:     in.Enabled == nil || *in.Enabled,

		ModelConnectionID:         strings.TrimSpace(in.ModelConnectionID),
		PlanningModelConnectionID: strings.TrimSpace(in.PlanningModelConnectionID),
		FallbackModelConnectionID: strings.TrimSpace(in.FallbackModelConnectionID),
	}
	if err := checkText("name", t.Name, 1, maxNameRunes, false); err != nil {
		return nil, err
	}
	if err := checkText("description", t.Description, 0, maxDescriptionRunes, true); err != nil {
		return nil, err
	}
	if err := checkText("prompt", t.Prompt, 1, maxPromptRunes, true); err != nil {
		return nil, err
	}
	if err := checkNoSecrets(t.Name, t.Description, t.Prompt); err != nil {
		return nil, err
	}
	for field, id := range map[string]string{"model_connection_id": t.ModelConnectionID, "planning_model_connection_id": t.PlanningModelConnectionID, "fallback_model_connection_id": t.FallbackModelConnectionID} {
		if err := checkText(field, id, 0, maxNameRunes, false); err != nil {
			return nil, err
		}
	}
	if b := in.MonthlyBudgetUSD; b != nil {
		// The column keeps cents, so what would be rounded to nothing is refused like nothing
		cents := math.Round(*b * 100)
		if !(cents >= 1 && cents <= maxBudgetUSD*100) {
			return nil, invalid("monthly_budget_usd", "must be between $0.01 and $1,000,000: leave it out for no limit")
		}
		cents /= 100
		t.MonthlyBudgetUSD = &cents
	}

	trigger, err := validateTrigger(in.Trigger)
	if err != nil {
		return nil, err
	}
	t.Trigger = trigger

	t.Sources, err = cleanList("sources", in.Sources, maxSources)
	if err != nil {
		return nil, err
	}

	t.Limits, err = s.limits(in.Limits)
	if err != nil {
		return nil, err
	}
	return t, nil
}

// autoNameRunes is about where a name taken from a prompt is cut: long enough to tell tasks apart in a list, short enough to read as a title.
const autoNameRunes = 60

// nameFromPrompt names a task after the first line of its prompt, cut at a word near autoNameRunes. The web app shows the same name before saving.
func nameFromPrompt(prompt string) string {
	line := ""
	for _, l := range strings.Split(prompt, "\n") {
		if strings.TrimSpace(l) != "" {
			line = l
			break
		}
	}
	line = strings.Join(strings.Fields(line), " ")
	if utf8.RuneCountInString(line) <= autoNameRunes {
		return strings.TrimRight(line, ".,;:")
	}
	cut := []rune(line)[:autoNameRunes]
	if i := strings.LastIndex(string(cut), " "); i > len(string(cut))/2 {
		return strings.TrimRight(string(cut)[:i], ".,;:") + "…"
	}
	return strings.TrimRight(string(cut), ".,;:") + "…"
}

// checkNoSecrets refuses a task whose own words hold a credential: they are shown to everyone who may see tasks and sent to its model.
func checkNoSecrets(name, description, prompt string) error {
	for _, f := range [][2]string{{"name", name}, {"description", description}, {"prompt", prompt}} {
		if err := checkNoSecret(f[0], f[1]); err != nil {
			return err
		}
	}
	return nil
}

func checkNoSecret(field, text string) error {
	err := llm.CheckNoSureSecrets(text)
	if err == nil {
		return nil
	}
	return &ValidationError{Field: field, Message: err.Error(), Err: ErrSecretRefused}
}

func checkText(field, value string, minRunes, maxRunes int, multiline bool) error {
	n := utf8.RuneCountInString(value)
	if n < minRunes {
		return invalid(field, "is required")
	}
	if n > maxRunes {
		return invalid(field, fmt.Sprintf("must be at most %d characters", maxRunes))
	}
	for _, c := range value {
		if multiline && (c == '\n' || c == '\r' || c == '\t') {
			continue
		}
		if unicode.IsControl(c) {
			return invalid(field, "must not contain control characters")
		}
		// Format characters (zero-width spaces, direction overrides) make text read differently from what it says.
		if unicode.Is(unicode.Cf, c) {
			return invalid(field, "must not contain invisible formatting characters")
		}
	}
	return nil
}

// cleanList trims, drops empties and duplicates, and never returns nil.
func cleanList(field string, values []string, limit int) ([]string, error) {
	out := make([]string, 0, len(values))
	for _, v := range values {
		v = strings.TrimSpace(v)
		if v == "" || slices.Contains(out, v) {
			continue
		}
		if err := checkText(field, v, 1, 255, false); err != nil {
			return nil, err
		}
		out = append(out, v)
	}
	if len(out) > limit {
		return nil, invalid(field, fmt.Sprintf("must have at most %d entries", limit))
	}
	return out, nil
}

func validateTrigger(in Trigger) (Trigger, error) {
	switch in.Type {
	case TriggerOnce:
		out := Trigger{Type: TriggerOnce}
		if in.RunAt != nil && !in.RunAt.IsZero() {
			// Postgres keeps microseconds; anything finer would not read back as the instant that was written.
			at := in.RunAt.UTC().Truncate(time.Microsecond)
			out.RunAt = &at
			zone, _, err := readZone(in.TimeZone)
			if err != nil {
				return Trigger{}, invalid("trigger.time_zone", err.Error())
			}
			out.TimeZone = zone
		}
		return out, nil

	case TriggerSchedule:
		expr := strings.Join(strings.Fields(in.Cron), " ")
		if expr == "" {
			return Trigger{}, invalid("trigger.cron", "is required for a schedule")
		}
		sched, err := parseCron(expr)
		if err != nil {
			return Trigger{}, invalid("trigger.cron", "is not a five field cron expression: "+err.Error())
		}
		// Look at a year of firings from a fixed point so the answer does not depend on when the task is saved.
		at := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC)
		prev := sched.Next(at)
		if prev.IsZero() {
			return Trigger{}, invalid("trigger.cron", "never fires")
		}
		for i := 0; i < 500; i++ {
			next := sched.Next(prev)
			if next.IsZero() {
				break
			}
			if next.Sub(prev) < minScheduleInterval {
				return Trigger{}, invalid("trigger.cron", fmt.Sprintf("fires more often than every %d minutes", int(minScheduleInterval.Minutes())))
			}
			prev = next
		}
		zone, _, err := readZone(in.TimeZone)
		if err != nil {
			return Trigger{}, invalid("trigger.time_zone", err.Error())
		}
		return Trigger{Type: TriggerSchedule, Cron: expr, TimeZone: zone}, nil

	case TriggerEvent:
		on := in.On
		if on == nil && len(in.Events) > 0 {
			var err error
			if on, err = legacyEventTrigger(in); err != nil {
				return Trigger{}, err
			}
		}
		on, err := validateEventTrigger(on)
		if err != nil {
			return Trigger{}, err
		}
		rc := Trigger{Repeat: in.Repeat, CooldownSeconds: in.CooldownSeconds, Concurrency: in.Concurrency, QueueLimit: in.QueueLimit}
		if in.On == nil && in.Repeat == "" {
			// The deprecated list's cooldown paused between any two runs, which folding events into one run now does.
			rc.CooldownSeconds = 0
		}
		rc, err = rateControls(rc, on.repeats())
		if err != nil {
			return Trigger{}, err
		}
		rc.Type, rc.On = TriggerEvent, on
		return rc, nil

	case TriggerManual:
		return Trigger{Type: TriggerManual}, nil

	case "":
		return Trigger{}, invalid("trigger.type", "is required: once, schedule, event or manual")
	default:
		return Trigger{}, invalid("trigger.type", "must be once, schedule, event or manual")
	}
}

// limits fills absent limits with the instance defaults and refuses any above the instance ceilings.
func (s *Service) limits(in Limits) (Limits, error) {
	d, c := s.cfg.Defaults, s.cfg.Ceilings
	out := in
	check := func(field string, value *int64, def, ceiling int64) error {
		if *value < 0 {
			return invalid("limits."+field, "must not be negative")
		}
		if *value == 0 {
			*value = min(def, ceiling)
		}
		if *value > ceiling {
			return invalid("limits."+field, fmt.Sprintf("must be at most %d on this instance", ceiling))
		}
		return nil
	}
	steps, queries, rows, timeout := int64(in.MaxSteps), int64(in.MaxQueries), int64(in.MaxRows), int64(in.TimeoutSeconds)
	for _, f := range []struct {
		name         string
		value        *int64
		def, ceiling int64
	}{
		{"max_steps", &steps, int64(d.MaxSteps), int64(c.MaxSteps)},
		{"max_queries", &queries, int64(d.MaxQueries), int64(c.MaxQueries)},
		{"max_rows", &rows, int64(d.MaxRows), int64(c.MaxRows)},
		{"max_tokens", &out.MaxTokens, d.MaxTokens, c.MaxTokens},
		{"timeout_seconds", &timeout, int64(d.TimeoutSeconds), int64(c.TimeoutSeconds)},
	} {
		if err := check(f.name, f.value, f.def, f.ceiling); err != nil {
			return Limits{}, err
		}
	}
	out.MaxSteps, out.MaxQueries, out.MaxRows, out.TimeoutSeconds = int(steps), int(queries), int(rows), int(timeout)
	return out, nil
}

// legacyEventTrigger reads the deprecated catalogue event list as the event trigger it means: its asset events, or a pipeline's run finishing.
func legacyEventTrigger(in Trigger) (*EventTrigger, error) {
	f := EventFilter{}
	if in.Filter != nil {
		f = *in.Filter
	}
	var assets []string
	completed, failed := false, false
	for _, e := range in.Events {
		switch e {
		case legacyIngestionCompleted:
			completed = true
		case legacyIngestionFailed:
			failed = true
		default:
			assets = append(assets, e)
		}
	}
	if len(assets) > 0 {
		if completed || failed {
			return nil, invalid("trigger.events", "catalogue and pipeline events start an agent separately: choose one")
		}
		return &EventTrigger{SourceKind: SourceCatalogue, Events: assets, Filter: Filters{AssetTypes: f.AssetTypes, Providers: f.Providers}}, nil
	}
	out := &EventTrigger{SourceKind: SourcePipelines, Events: []string{EventIngestionFinished}, Filter: Filters{Pipelines: f.Pipelines}}
	if completed != failed {
		out.Filter.Result = ResultSucceeded
		if failed {
			out.Filter.Result = ResultFailed
		}
	}
	return out, nil
}
