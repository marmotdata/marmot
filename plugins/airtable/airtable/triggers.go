package airtable

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Triggers watch Airtable and report what needs someone as typed events. They only ever read schemas, never records. Which triggers run, and every parameter they take, comes from the runner's own local policy, which passes them to Watch: Marmot never sends a trigger or a parameter to the plugin, it only receives the events.

const (
	triggerSchemaChanged = "table_schema_changed"
	defaultPollSeconds   = 300
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name:    triggerSchemaChanged,
		Version: 1,
		Title:   "Table schema changed",
		Description: "Fires when the schema of a watched base changes: a table is added, removed, renamed or redescribed, or a field is added, removed or changes its name, type, description or options, compared with the schema when the watch starts. " +
			"One change fires once, however many polls see it, with counts of the tables and fields added, removed and changed. Records are never read. The base name travels only as untrusted detail.",
		Targets: []pluginsdk.TargetKind{kindBase},
		Params: []pluginsdk.ToolParam{
			{Name: "bases", Description: "IDs of the bases to watch, each starting with app", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 17, Pattern: `app[A-Za-z0-9]{14}`},
			{Name: "poll_seconds", Description: "How often to ask Airtable. Defaults to 300", Type: pluginsdk.ParamInt, Min: 60, Max: 3600},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch runs one trigger until ctx ends. Anything wrong with its parameters or access fails on the first poll, before any event, so a runner whose policy asks for something Airtable will not allow learns so when it starts rather than by silence.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerSchemaChanged {
		return status.Errorf(codes.InvalidArgument, "unknown trigger %q", trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	w, err := newSchemaWatch(config, params, emit, s.clock)
	if err != nil {
		return err
	}
	if w.c, err = s.newAPIClient(ctx, config, "marmot-plugin-airtable/triggers"); err != nil {
		return err
	}
	return w.run(ctx)
}

// schema is what a watch remembers about one base between polls: each table's name and description and each field's fingerprint.
type schema struct {
	known  bool
	digest string
	tables map[string]string
	fields map[string]string
}

type schemaWatch struct {
	c     *client
	emit  func(pluginsdk.TriggerEvent) error
	now   func() time.Time
	bases []string
	poll  time.Duration
	state map[string]*schema
}

func newSchemaWatch(config *Config, params map[string]any, emit func(pluginsdk.TriggerEvent) error, now func() time.Time) (*schemaWatch, error) {
	bases, _ := params["bases"].([]string)
	if len(bases) == 0 {
		return nil, status.Error(codes.InvalidArgument, "bases: name at least one base to watch")
	}
	for _, b := range bases {
		if len(config.Bases) > 0 && !slices.Contains(config.Bases, b) {
			return nil, status.Errorf(codes.InvalidArgument, "bases: %s is not one this pipeline catalogs", b)
		}
	}
	pollSeconds, ok := pluginsdk.ToolRequest{Params: params}.IntParam("poll_seconds")
	if !ok {
		pollSeconds = defaultPollSeconds
	}
	w := &schemaWatch{emit: emit, now: now, bases: bases, poll: time.Duration(pollSeconds) * time.Second, state: map[string]*schema{}}
	for _, b := range bases {
		w.state[b] = &schema{}
	}
	return w, nil
}

func (w *schemaWatch) run(ctx context.Context) error {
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
			// A token that stops working ends the watch; anything else is retried on the next poll.
			if s := statusOf(err); s == http.StatusUnauthorized || s == http.StatusForbidden {
				return status.Error(codes.PermissionDenied, err.Error())
			}
			log.Warn().Err(err).Msg("Airtable poll failed; trying again at the next poll")
		}
	}
}

func (w *schemaWatch) pollOnce(ctx context.Context) error {
	for _, b := range w.bases {
		if err := w.pollBase(ctx, b, w.state[b]); err != nil {
			return err
		}
	}
	return nil
}

// fingerprintSchema keys every table by ID with its name and description and every field by table and field ID with a digest of its name, type, description and options, and digests the lot.
func fingerprintSchema(tables []table) (map[string]string, map[string]string, string) {
	ts, fs := map[string]string{}, map[string]string{}
	for _, t := range tables {
		ts[t.ID] = t.Name + "\x00" + t.Description
		for _, f := range t.Fields {
			raw, _ := json.Marshal(f)
			sum := sha256.Sum256(raw)
			fs[t.ID+"/"+f.ID] = hex.EncodeToString(sum[:])
		}
	}
	h := sha256.New()
	for _, m := range []map[string]string{ts, fs} {
		keys := make([]string, 0, len(m))
		for k := range m {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			fmt.Fprintf(h, "%s=%s\n", k, m[k])
		}
		h.Write([]byte{0})
	}
	return ts, fs, hex.EncodeToString(h.Sum(nil))[:32]
}

// diffCounts counts the keys of now that were not in before, those of before that are gone and those whose value changed.
func diffCounts(before, now map[string]string) (added, removed, changed int) {
	for k, v := range now {
		old, ok := before[k]
		switch {
		case !ok:
			added++
		case old != v:
			changed++
		}
	}
	for k := range before {
		if _, ok := now[k]; !ok {
			removed++
		}
	}
	return added, removed, changed
}

// pollBase reads one base's schema and fires when it differs from the last poll. The first read only sets the baseline.
func (w *schemaWatch) pollBase(ctx context.Context, baseID string, st *schema) error {
	tables, err := readTables(ctx, w.c, baseID)
	if err != nil {
		return err
	}
	ts, fs, d := fingerprintSchema(tables)
	if st.known && d == st.digest {
		return nil
	}
	prevTables, prevFields, wasKnown := st.tables, st.fields, st.known
	st.known, st.digest, st.tables, st.fields = true, d, ts, fs
	if !wasKnown {
		return nil
	}
	tAdded, tRemoved, tChanged := diffCounts(prevTables, ts)
	fAdded, fRemoved, fChanged := diffCounts(prevFields, fs)
	name := ""
	if bases, err := listBases(ctx, w.c); err == nil {
		if i := slices.IndexFunc(bases, func(b baseInfo) bool { return b.ID == baseID }); i >= 0 {
			name = oneLine(bases[i].Name)
		}
	} else {
		log.Warn().Err(err).Str("base", baseID).Msg("Could not read the Airtable base's name for the event")
	}
	return w.emit(pluginsdk.TriggerEvent{
		Trigger: triggerSchemaChanged,
		Target:  pluginsdk.TriggerTarget{Kind: kindBase, Name: baseID},
		Facts: map[string]any{
			"base_id": baseID, "tables_added": tAdded, "tables_removed": tRemoved, "tables_changed": tChanged,
			"fields_added": fAdded, "fields_removed": fRemoved, "fields_changed": fChanged,
		},
		ObservedAt:  w.now(),
		Fingerprint: pluginsdk.TriggerFingerprint(triggerSchemaChanged, baseID, d),
		Detail:      name,
	})
}
