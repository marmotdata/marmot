package productboard

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The trigger watches Productboard products by polling for features updated since the last poll and reports status changes as typed events. It reads only each feature's ID, name, status, parent and times, never its description, owner, notes or custom field values. Which triggers run, and every parameter they take, comes from the runner's own local policy, which passes them to Watch: Marmot never sends a trigger or a parameter to the plugin, it only receives the events.

const (
	triggerStatusChanged = "feature_status_changed"
	defaultPollSeconds   = 120
	// overlap is how far back each poll reaches before the last one, so a feature Productboard indexes late is still seen; changes already reported are skipped.
	overlap = 5 * time.Minute
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name:    triggerStatusChanged,
		Version: 1,
		Title:   "Feature status changed",
		Description: "Fires once for each change to the status of a feature or subfeature in a watched product after the watch starts, found by polling for recently updated features and comparing each one's status with the last one seen. " +
			"The event carries the product and feature by ID with the statuses before and after; the feature name travels only as untrusted detail.",
		Targets: []pluginsdk.TargetKind{kindFeature},
		Params: []pluginsdk.ToolParam{
			{Name: "products", Description: "IDs of the products whose features to watch", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 36, Pattern: uuidChars},
			{Name: "poll_seconds", Description: "How often to ask Productboard for features updated since the last poll. Defaults to 120", Type: pluginsdk.ParamInt, Min: 30, Max: 3600},
			{Name: "to_statuses", Description: "Fire only when the status changes to one of these. Leave empty for every change", Type: pluginsdk.ParamStringList, MaxItems: 64, MaxLength: maxStatusLength},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch runs the trigger until ctx ends. Anything wrong with its parameters or access fails on the first poll, before any event, so a runner whose policy asks for something Productboard will not allow learns so when it starts rather than by silence.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerStatusChanged {
		return status.Errorf(codes.InvalidArgument, "unknown trigger %q", trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	w, err := newStatusWatch(params, emit, s.clock)
	if err != nil {
		return err
	}
	c, err := s.newAPIClient(ctx, config, "marmot-plugin-productboard/triggers")
	if err != nil {
		return err
	}
	w.c, w.h = c, newHierarchy(c)
	return w.run(ctx)
}

type statusWatch struct {
	c          *client
	h          *hierarchy
	emit       func(pluginsdk.TriggerEvent) error
	now        func() time.Time
	products   []string
	toStatuses []string
	poll       time.Duration
	// types are the feature types the workspace has, read when the watch starts.
	types []string
	// last is when the previous poll ran.
	last time.Time
	// statuses holds the last status seen for each feature in a watched product.
	statuses map[string]string
	started  bool
}

func newStatusWatch(params map[string]any, emit func(pluginsdk.TriggerEvent) error, now func() time.Time) (*statusWatch, error) {
	products, _ := params["products"].([]string)
	if len(products) == 0 {
		return nil, status.Error(codes.InvalidArgument, "products: name at least one product to watch")
	}
	products, err := checkIDs("products", products)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	toStatuses, _ := params["to_statuses"].([]string)
	pollSeconds, ok := pluginsdk.ToolRequest{Params: params}.IntParam("poll_seconds")
	if !ok {
		pollSeconds = defaultPollSeconds
	}
	start := now()
	return &statusWatch{
		emit: emit, now: now, products: products, toStatuses: toStatuses,
		poll: time.Duration(pollSeconds) * time.Second, last: start, statuses: map[string]string{},
	}, nil
}

func (w *statusWatch) run(ctx context.Context) error {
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
			log.Warn().Err(err).Msg("Productboard poll failed; trying again at the next poll")
		}
	}
}

// watchedProduct returns the watched product a feature is under, or "".
func (w *statusWatch) watchedProduct(ctx context.Context, f *entity) (string, error) {
	chain, err := w.h.chain(ctx, f)
	if err != nil {
		return "", err
	}
	if p := productOf(chain); slices.Contains(w.products, p) {
		return p, nil
	}
	return "", nil
}

// start learns which feature types the workspace has, checks the watched products exist and learns every watched feature's current status, so the first change seen has a before.
func (w *statusWatch) start(ctx context.Context) error {
	configs, err := listConfigurations(ctx, w.c)
	if err != nil {
		return err
	}
	for _, t := range []string{apiFeature, apiSubfeature} {
		if _, ok := configs[t]; ok {
			w.types = append(w.types, t)
		}
	}
	for _, id := range w.products {
		p, err := w.h.get(ctx, id)
		if err != nil {
			if errors.Is(err, ErrNotFound) {
				return status.Errorf(codes.NotFound, "Productboard has no product %s the token can see", id)
			}
			return err
		}
		if p.Type != apiProduct {
			return status.Errorf(codes.InvalidArgument, "products: %s is a %s, not a product", id, p.Type)
		}
	}
	for _, t := range append([]string{apiComponent}, w.types...) {
		if _, ok := configs[t]; !ok {
			continue
		}
		fields := []string{"name"}
		if t != apiComponent {
			fields = append(fields, "status")
		}
		es, err := listEntities(ctx, w.c, t, fields)
		if err != nil {
			return err
		}
		for i := range es {
			w.h.remember(&es[i])
		}
		if t == apiComponent {
			continue
		}
		for i := range es {
			p, err := w.watchedProduct(ctx, &es[i])
			if err != nil {
				return err
			}
			if p != "" {
				w.statuses[es[i].ID] = es[i].status()
			}
		}
	}
	return nil
}

// updatedSince searches one feature type for entities updated at or after from.
func (w *statusWatch) updatedSince(ctx context.Context, entityType string, from time.Time) ([]entity, error) {
	body := map[string]any{
		"filter": map[string]any{"type": []string{entityType}, "updatedAt": map[string]string{"from": from.UTC().Format(time.RFC3339)}},
		"return": map[string]any{"fields": []string{"name", "status"}},
	}
	var out []entity
	err := w.c.list(ctx, "/entities/search", nil, body, func(raw json.RawMessage) error {
		var e entity
		if err := json.Unmarshal(raw, &e); err != nil {
			return fmt.Errorf("decoding a Productboard %s: %w", entityType, err)
		}
		if uuidPattern.MatchString(e.ID) {
			out = append(out, e)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("searching Productboard for updated %s entities: %w", entityType, err)
	}
	for i := range out {
		if err := completeRelationships(ctx, w.c, &out[i]); err != nil {
			return nil, err
		}
		out[i].normalise()
	}
	return out, nil
}

func (w *statusWatch) pollOnce(ctx context.Context) error {
	pollAt := w.now()
	if !w.started {
		if err := w.start(ctx); err != nil {
			return err
		}
		w.started = true
	}
	from := w.last.Add(-overlap)
	var updated []entity
	for _, t := range w.types {
		got, err := w.updatedSince(ctx, t, from)
		if err != nil {
			return err
		}
		updated = append(updated, got...)
	}
	// Events go out oldest change first.
	sort.SliceStable(updated, func(i, j int) bool { return rfc3339(updated[i].UpdatedAt) < rfc3339(updated[j].UpdatedAt) })
	for i := range updated {
		if err := w.handle(ctx, &updated[i]); err != nil {
			return err
		}
	}
	w.last = pollAt
	return nil
}

func (w *statusWatch) handle(ctx context.Context, f *entity) error {
	// A feature may have moved, so its own answer replaces what was known of its parent.
	w.h.remember(f)
	product, err := w.watchedProduct(ctx, f)
	if err != nil {
		return err
	}
	if product == "" {
		delete(w.statuses, f.ID)
		return nil
	}
	cur := capText(f.status(), pluginsdk.MaxTriggerFactLength)
	prev, known := w.statuses[f.ID]
	w.statuses[f.ID] = cur
	updatedAt, err := time.Parse(time.RFC3339Nano, f.UpdatedAt)
	// A feature seen for the first time, created or moved in since the watch started, has no before and is learnt silently.
	if !known || prev == cur || err != nil {
		return nil
	}
	if len(w.toStatuses) > 0 && !slices.ContainsFunc(w.toStatuses, func(s string) bool { return strings.EqualFold(oneLine(s), cur) }) {
		return nil
	}
	return w.emit(pluginsdk.TriggerEvent{
		Trigger:     triggerStatusChanged,
		Target:      pluginsdk.TriggerTarget{Kind: kindFeature, Namespace: product, Name: f.ID},
		Facts:       map[string]any{"product_id": product, "feature_id": f.ID, "feature_type": f.Type, "from_status": prev, "to_status": cur},
		ObservedAt:  updatedAt.UTC(),
		Fingerprint: pluginsdk.TriggerFingerprint(triggerStatusChanged, f.ID, f.UpdatedAt, cur),
		Detail:      f.name(),
	})
}
