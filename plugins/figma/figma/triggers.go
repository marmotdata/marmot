package figma

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"slices"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// Triggers watch Figma and report what needs someone as typed events. They only ever read. Which triggers run, and every parameter they take, comes from the runner's own local policy, which passes them to Watch: Marmot never sends a trigger or a parameter to the plugin, it only receives the events.

const (
	triggerLibraryPublished = "library_published"
	defaultPollSeconds      = 300
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name:    triggerLibraryPublished,
		Version: 1,
		Title:   "Library published",
		Description: "Fires when a watched library file publishes a change: a component, component set or style is added, republished or removed, read from the file's published components and styles from when the watch starts. " +
			"One publish fires once, however many polls see it. Variables are not watched. The file name travels only as untrusted detail; who published is never read.",
		Targets: []pluginsdk.TargetKind{kindFile},
		Params: []pluginsdk.ToolParam{
			{Name: "files", Description: "Keys of the library files to watch", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 64, Pattern: fileKeyChars},
			{Name: "poll_seconds", Description: "How often to ask Figma. Defaults to 300", Type: pluginsdk.ParamInt, Min: 60, Max: 3600},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec {
	return TriggerSpecs()
}

// Watch runs one trigger until ctx ends. Anything wrong with its parameters or access fails on the first poll, before any event, so a runner whose policy asks for something Figma will not allow learns so when it starts rather than by silence.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerLibraryPublished {
		return status.Errorf(codes.InvalidArgument, "unknown trigger %q", trigger)
	}
	config, err := loadConfig(rawConfig)
	if err != nil {
		return err
	}
	w, err := newLibraryWatch(params, emit, s.clock)
	if err != nil {
		return err
	}
	if w.c, err = s.newAPIClient(ctx, config, "marmot-plugin-figma/triggers"); err != nil {
		return err
	}
	return w.run(ctx)
}

// published is what a watch remembers about one file between polls: the last publish time of every component, component set and style, by kind and key.
type published struct {
	known   bool
	digest  string
	entries map[string]string
}

type libraryWatch struct {
	c     *client
	emit  func(pluginsdk.TriggerEvent) error
	now   func() time.Time
	files []string
	poll  time.Duration
	state map[string]*published
}

func newLibraryWatch(params map[string]any, emit func(pluginsdk.TriggerEvent) error, now func() time.Time) (*libraryWatch, error) {
	files, _ := params["files"].([]string)
	if len(files) == 0 {
		return nil, status.Error(codes.InvalidArgument, "files: name at least one library file to watch")
	}
	pollSeconds, ok := pluginsdk.ToolRequest{Params: params}.IntParam("poll_seconds")
	if !ok {
		pollSeconds = defaultPollSeconds
	}
	w := &libraryWatch{emit: emit, now: now, files: files, poll: time.Duration(pollSeconds) * time.Second, state: map[string]*published{}}
	for _, f := range files {
		w.state[f] = &published{}
	}
	return w, nil
}

func (w *libraryWatch) run(ctx context.Context) error {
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
			log.Warn().Err(err).Msg("Figma poll failed; trying again at the next poll")
		}
	}
}

func (w *libraryWatch) pollOnce(ctx context.Context) error {
	for _, f := range w.files {
		if err := w.pollFile(ctx, f, w.state[f]); err != nil {
			return err
		}
	}
	return nil
}

// snapshot keys every published item by kind and key, with its last publish time, and digests the lot.
func snapshot(lib *library) (map[string]string, string, string) {
	entries := map[string]string{}
	for _, c := range lib.Components {
		entries["component:"+c.Key] = c.UpdatedAt
	}
	for _, c := range lib.Sets {
		entries["component_set:"+c.Key] = c.UpdatedAt
	}
	for _, s := range lib.Styles {
		entries["style:"+s.Key] = s.UpdatedAt
	}
	keys := make([]string, 0, len(entries))
	latest := ""
	for k, v := range entries {
		keys = append(keys, k)
		latest = max(latest, v)
	}
	slices.Sort(keys)
	h := sha256.New()
	for _, k := range keys {
		fmt.Fprintf(h, "%s=%s\n", k, entries[k])
	}
	return entries, hex.EncodeToString(h.Sum(nil))[:32], latest
}

// pollFile reads one file's published library and fires when it differs from the last poll. The first read only sets the baseline.
func (w *libraryWatch) pollFile(ctx context.Context, fileKey string, st *published) error {
	lib, err := readLibrary(ctx, w.c, fileKey)
	if err != nil {
		return err
	}
	entries, digest, latest := snapshot(lib)
	if st.known && digest == st.digest {
		return nil
	}
	previous, wasKnown := st.entries, st.known
	st.known, st.digest, st.entries = true, digest, entries
	if !wasKnown {
		return nil
	}
	added, changed, removed := 0, 0, 0
	for k, v := range entries {
		old, ok := previous[k]
		switch {
		case !ok:
			added++
		case old != v:
			changed++
		}
	}
	for k := range previous {
		if _, ok := entries[k]; !ok {
			removed++
		}
	}
	var meta fileMeta
	if err := w.c.get(ctx, filePath(fileKey)+"/meta", nil, &meta); err != nil {
		return fmt.Errorf("reading the name of Figma file %s: %w", fileKey, err)
	}
	at, err := time.Parse(time.RFC3339, latest)
	if err != nil || removed > 0 && added == 0 && changed == 0 {
		// A removal carries no publish time of its own.
		at = w.now()
	}
	facts := map[string]any{"file_key": fileKey, "added": added, "changed": changed, "removed": removed}
	if latest != "" {
		facts["latest_published_at"] = latest
	}
	return w.emit(pluginsdk.TriggerEvent{
		Trigger:     triggerLibraryPublished,
		Target:      pluginsdk.TriggerTarget{Kind: kindFile, Name: fileKey},
		Facts:       facts,
		ObservedAt:  at,
		Fingerprint: pluginsdk.TriggerFingerprint(triggerLibraryPublished, fileKey, digest),
		Detail:      oneLine(meta.File.Name),
	})
}
