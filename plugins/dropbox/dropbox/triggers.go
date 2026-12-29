package dropbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/rs/zerolog/log"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// The file_changed trigger follows a list_folder cursor for each watched folder: the first poll takes the folder's latest cursor, so nothing from before the watch is reported, and each later poll reads what changed since. It only reads. Marmot never sends a trigger or its parameters: they come from the runner's own policy.

const (
	triggerFileChanged  = "file_changed"
	conditionChanged    = "file_changed"
	defaultWatchMinutes = 5
	maxWatchMinutes     = 1440
	// maxChangePagesPerPoll bounds the pages one folder's poll reads; the rest is read at the next poll.
	maxChangePagesPerPoll = 20
	// maxRemembered bounds the changes kept to drop the ones Dropbox may report twice.
	maxRemembered = 10000
)

// TriggerSpecs is the plugin's trigger manifest.
func TriggerSpecs() []pluginsdk.TriggerSpec {
	return []pluginsdk.TriggerSpec{{
		Name: triggerFileChanged, Version: 1, Title: "File changed",
		Description: "Fires once for each file added, changed or deleted in a watched folder, or any folder under it, after the watch starts. Reads the changes Dropbox lists for each folder every interval_minutes. The file's name and path are given only as untrusted detail.",
		Targets:     []pluginsdk.TargetKind{kindFile},
		Conditions:  []string{conditionChanged},
		Params: []pluginsdk.ToolParam{
			{Name: "folders", Description: "Paths of the folders to watch, with every folder under them, such as /Policies", Type: pluginsdk.ParamStringList, Required: true, MaxItems: 64, MaxLength: 1024, Pattern: folderParamPattern},
			{Name: "interval_minutes", Description: "Minutes between polls, from 1 to 1440. Defaults to 5", Type: pluginsdk.ParamInt, Min: 1, Max: maxWatchMinutes},
		},
	}}
}

// Triggers returns the plugin's trigger manifest.
func (s *Source) Triggers() []pluginsdk.TriggerSpec { return TriggerSpecs() }

// Watch runs a trigger until ctx ends.
func (s *Source) Watch(ctx context.Context, rawConfig pluginsdk.RawConfig, trigger string, params map[string]any, emit func(pluginsdk.TriggerEvent) error) error {
	if trigger != triggerFileChanged {
		return status.Error(codes.InvalidArgument, "unknown trigger "+trigger)
	}
	config, err := parseConfig(rawConfig)
	if err != nil {
		return err
	}
	folders, _ := params["folders"].([]string)
	if len(folders) == 0 {
		return status.Error(codes.InvalidArgument, trigger+" needs at least one folder")
	}
	if err := checkFolderPaths("folders", folders); err != nil {
		return status.Error(codes.InvalidArgument, err.Error())
	}
	c, err := newClient(ctx, config, s, "marmot-plugin-dropbox/triggers")
	if err != nil {
		return err
	}
	if config.TeamSpace {
		if err := c.usePathRoot(ctx); err != nil {
			return err
		}
	}
	every := time.Duration(defaultWatchMinutes) * time.Minute
	if n, ok := params["interval_minutes"].(int64); ok && n > 0 {
		every = time.Duration(n) * time.Minute
	}
	if s.watchInterval > 0 {
		every = s.watchInterval
	}
	w := &watch{config: config, client: c, folders: folders, cursors: map[string]string{}, seen: map[string]bool{}, emit: emit}
	for {
		if err := w.poll(ctx); err != nil {
			if ctx.Err() != nil {
				return nil
			}
			return err
		}
		if err := c.sleep(ctx, every); err != nil {
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return nil
			}
			return err
		}
	}
}

type watch struct {
	config *Config
	client *client
	// limits says what discovery leaves out, as it was at the last poll that found changes, or when the watch began.
	limits  *limits
	folders []string
	// cursors holds each watched folder's list_folder cursor.
	cursors map[string]string
	// seen holds the changes already reported, and order the same keys oldest first so the oldest can be forgotten.
	seen  map[string]bool
	order []string
	emit  func(pluginsdk.TriggerEvent) error
}

func fatal(err error) bool {
	s := statusOf(err)
	return s == http.StatusUnauthorized || s == http.StatusForbidden || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

func (w *watch) remember(key string) {
	if w.seen[key] {
		return
	}
	w.seen[key] = true
	w.order = append(w.order, key)
	if len(w.order) > maxRemembered {
		delete(w.seen, w.order[0])
		w.order = w.order[1:]
	}
}

// latest takes a folder's latest cursor, from which only later changes are listed.
func (w *watch) latest(ctx context.Context, folder string) error {
	var out struct {
		Cursor string `json:"cursor"`
	}
	arg := map[string]any{"path": normalisePath(folder), "recursive": true, "include_deleted": true, "include_mounted_folders": true}
	if err := w.client.rpc(ctx, "files/list_folder/get_latest_cursor", arg, &out); err != nil {
		return err
	}
	if out.Cursor == "" {
		return fmt.Errorf("Dropbox answered without a cursor for %s", folder)
	}
	w.cursors[folder] = out.Cursor
	return nil
}

// poll reads what changed in each watched folder since the last poll. A failed read is logged and tried again at the next poll, except when Dropbox refuses the plugin's identity, which polling again will not fix. A cursor Dropbox has reset is replaced with the folder's latest, so changes in between are not reported.
func (w *watch) poll(ctx context.Context) error {
	if w.limits == nil {
		var err error
		if w.limits, err = newLimits(ctx, w.config, w.client, w.folders); err != nil {
			if fatal(err) {
				return err
			}
			log.Warn().Err(err).Msg("Could not read who may see Dropbox's shared folders; trying again at the next poll")
			return ctx.Err()
		}
	}
	for _, folder := range w.folders {
		if err := w.pollFolder(ctx, folder); err != nil {
			if fatal(err) {
				return err
			}
			log.Warn().Err(err).Msg("Could not read Dropbox's changes; trying again at the next poll")
		}
	}
	return ctx.Err()
}

func (w *watch) pollFolder(ctx context.Context, folder string) error {
	if w.cursors[folder] == "" {
		return w.latest(ctx, folder)
	}
	for page := 0; page < maxChangePagesPerPoll; page++ {
		var out struct {
			Entries []entry `json:"entries"`
			Cursor  string  `json:"cursor"`
			HasMore bool    `json:"has_more"`
		}
		if err := w.client.rpc(ctx, "files/list_folder/continue", map[string]any{"cursor": w.cursors[folder]}, &out); err != nil {
			if statusOf(err) == http.StatusConflict && strings.HasPrefix(summaryOf(err), "reset") {
				log.Warn().Msg("Dropbox reset a watched folder's cursor; changes before now are not reported")
				return w.latest(ctx, folder)
			}
			return err
		}
		if len(out.Entries) > 0 {
			before := w.limits
			now, err := newLimits(ctx, w.config, w.client, w.folders)
			if err != nil {
				return err
			}
			for i := range out.Entries {
				e := &out.Entries[i]
				if e.Tag != "file" && e.Tag != "deleted" || e.PathLower == "" {
					continue
				}
				// A shared folder that was deleted is no longer in the list, but it was at the last poll.
				leftOut := e.Tag == "deleted" && before.known(e.PathLower)
				if !leftOut {
					if leftOut, err = now.leavesOut(ctx, e); err != nil {
						return err
					}
				}
				if leftOut {
					continue
				}
				if err := w.handle(folder, e); err != nil {
					return err
				}
			}
			w.limits = now
		}
		if out.Cursor != "" {
			w.cursors[folder] = out.Cursor
		}
		if !out.HasMore {
			break
		}
	}
	return nil
}

// pathKey names a deleted path without its text, which is untrusted.
func pathKey(pathLower string) string {
	sum := sha256.Sum256([]byte(pathLower))
	return "deleted:" + hex.EncodeToString(sum[:16])
}

func (w *watch) handle(folder string, e *entry) error {
	if e.PathLower == "" {
		return nil
	}
	var key, change, target string
	switch e.Tag {
	case "file":
		if !fileIDPattern.MatchString(e.ID) || e.Rev == "" {
			return nil
		}
		key, change, target = e.ID+"@"+e.Rev, "changed", e.ID
		// The path holds a file again, so a later deletion is new.
		delete(w.seen, pathKey(e.PathLower))
	case "deleted":
		key, change = pathKey(e.PathLower), "deleted"
		target = key
	default:
		return nil
	}
	if w.seen[key] {
		return nil
	}
	w.remember(key)
	facts := map[string]any{
		"condition": conditionChanged,
		"change":    change,
		"folder":    capFact(folder),
	}
	if e.Tag == "file" {
		facts["file_id"] = e.ID
		if ext := e.extension(); extensionPattern.MatchString(ext) {
			facts["extension"] = ext
		}
	}
	observed := time.Now().UTC()
	if t, err := time.Parse(time.RFC3339, e.ServerModified); err == nil {
		observed = t
	}
	te := pluginsdk.TriggerEvent{
		Trigger:     triggerFileChanged,
		Target:      pluginsdk.TriggerTarget{Kind: kindFile, Name: target},
		Facts:       facts,
		ObservedAt:  observed,
		Fingerprint: pluginsdk.TriggerFingerprint(triggerFileChanged, key),
		Detail:      capText(oneLine(e.PathDisplay), pluginsdk.MaxTriggerDetail),
	}
	if err := w.emit(te); err != nil {
		return fmt.Errorf("emitting a %s event: %w", triggerFileChanged, err)
	}
	return nil
}

// capFact cuts a value to the length a fact may have, on a character boundary, without control characters.
func capFact(s string) string {
	return capText(oneLine(s), pluginsdk.MaxTriggerFactLength)
}
