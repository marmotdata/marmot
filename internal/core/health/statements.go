// Package health keeps what connected sources say is wrong now, in their words, with since when and when Marmot last read it. It has no thresholds of its own and concludes nothing: what a source said at a pipeline's run is not in here, since that is not known to hold now, and a statement whose source can't be read any more turns into one that is not known, never into one that is over.
package health

import (
	"context"
	"errors"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/marmotdata/marmot/internal/core/auth"
	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/sight"
)

const (
	// freshFor is how old a read may be for what it said to be told as now: three reads of a source that is read every minute.
	freshFor = 3 * time.Minute
	// keepFor is how long a statement is kept once its source no longer makes it or can't be read, and keepPerSource how many of them.
	keepFor       = 8 * 24 * time.Hour
	keepPerSource = 1000
	// maxWords bounds each text of a source's, in characters.
	maxWords = 80
)

// CodeAlertFiring is an alert that fires on its source.
const CodeAlertFiring = "alert_firing"

// What Kubernetes says of a workload or node, in the words of the plugin's list_unhealthy. A word that isn't one of these is left out.
const (
	CodeCrashLooping     = "crash_looping"
	CodeImagePullFailing = "image_pull_failing"
	CodeOOMKilled        = "oom_killed"
	CodeRolloutStuck     = "rollout_stuck"
	CodeJobFailed        = "job_failed"
	CodeNodeUnhealthy    = "node_unhealthy"
	CodeUnschedulable    = "unschedulable"
	CodeConfigError      = "config_error"
	CodeNotStarting      = "not_starting"
)

var conditionCodes = []string{CodeCrashLooping, CodeImagePullFailing, CodeOOMKilled, CodeRolloutStuck, CodeJobFailed, CodeNodeUnhealthy, CodeUnschedulable, CodeConfigError, CodeNotStarting}

// Nodes is what a source names in Read.NotRead when it may not list a cluster's nodes.
const Nodes = "nodes"

// WayWatched is a statement from a source that is read again and again.
const WayWatched = "watched"

// What a statement, or everything known of an asset, comes to.
const (
	// StateWrong is what the source said at a read that is fresh.
	StateWrong = "wrong"
	// StateNotKnown is what can't be told now, as the last read is too old, failed or was cut short.
	StateNotKnown = "not_known"
	// StateEnded is a statement its source no longer makes.
	StateEnded = "ended"
	// StateNothingReported is that every source that is read was, and none says anything. It isn't a promise that all is well.
	StateNothingReported = "nothing_reported"
	// StateNotRead is that no source is read for this.
	StateNotRead = "not_read"
	// StateRead is a source that is read, and was lately.
	StateRead = "read"
)

// ErrNotFound is an asset that isn't in the catalog, or that the viewer may not see, which are told alike.
var ErrNotFound = errors.New("asset not found")

// Statement is one thing a source says is wrong.
type Statement struct {
	ID string `json:"id"`
	// AssetID is the asset it is about. Absent when the source's labels name nothing in the catalog, or more than one thing.
	AssetID string `json:"asset_id,omitempty"`
	State   string `json:"state" enums:"wrong,not_known,ended"`
	Code    string `json:"code" enums:"alert_firing,crash_looping,image_pull_failing,oom_killed,rollout_stuck,job_failed,node_unhealthy,unschedulable,config_error,not_starting"`
	Way     string `json:"way" enums:"watched"`
	// Provider is the system that says so and Source the pipeline it is connected with, which takes the permission to view pipelines.
	Provider string `json:"provider"`
	Source   string `json:"source,omitempty"`
	// Name and Quote are the source's words, such as an alert's name and summary or a workload and its reason, one line of at most 80 characters each. They are only there for those who may use the source's tools, and are to be shown as a quotation.
	Name  string `json:"name,omitempty"`
	Quote string `json:"quote,omitempty"`
	// Since is the source's own time, and never later than when Marmot heard of it.
	Since time.Time `json:"since"`
	// SinceKnown is false when the source gives no time. Since is then when Marmot first read it, and it may have begun long before.
	SinceKnown bool `json:"since_known"`
	// ReadAt is when Marmot last read it.
	ReadAt time.Time `json:"read_at"`
	// EndedAt is the first read in which it was no longer reported, which isn't to say that all is well: the source may have silenced it.
	EndedAt *time.Time `json:"ended_at,omitempty"`
} // @name HealthStatement

// Source is a connected source that could say what is wrong, and whether Marmot reads it.
type Source struct {
	Source   string     `json:"source"`
	Provider string     `json:"provider"`
	State    string     `json:"state" enums:"read,not_known,not_read"`
	ReadAt   *time.Time `json:"read_at,omitempty"`
	// NotRead names what of the source isn't read, as the pipeline's account may not list it. Nothing is known of that.
	NotRead []string `json:"not_read,omitempty" enums:"nodes"`
} // @name HealthSource

// Report is what is known to be wrong now.
type Report struct {
	State string `json:"state" enums:"wrong,not_known,nothing_reported,not_read"`
	// ReadAt is when the source that was read longest ago was last read. Absent when none is read, or one never was.
	ReadAt *time.Time `json:"read_at,omitempty"`
	// Statements are those that hold first, the newest of them on top.
	Statements []Statement `json:"statements"`
	Total      int         `json:"total"`
	Limit      int         `json:"limit"`
	Offset     int         `json:"offset"`
	// Sources takes the permission to view pipelines.
	Sources []Source `json:"sources,omitempty"`
} // @name HealthReport

// Ask is what a Report is asked for.
type Ask struct {
	// AssetID is the asset to tell of, or empty for everything the viewer sees.
	AssetID string
	// Ended has statements told that are over, for as long as they are kept.
	Ended         bool
	Limit, Offset int
}

// Alert is one alert as its source returned it.
type Alert struct {
	// Fingerprint is the same for as long as it is the same alert.
	Fingerprint string
	Labels      map[string]string
	Annotations map[string]string
	Since       string
}

// Condition is one thing Kubernetes says is wrong.
type Condition struct {
	Fingerprint string
	// Kind is as the plugin writes it, such as deployment.
	Kind, Namespace, Name string
	// Code is one of conditionCodes.
	Code, Reason string
	// Message is what Kubernetes adds to Reason, or empty.
	Message string
	// Since is empty where Kubernetes gives no time.
	Since string
}

// Read is one read of a source that worked.
type Read struct {
	Source string
	// ScheduleID is the pipeline the source is.
	ScheduleID string
	// At is when it began and Next when the source is due again.
	At, Next time.Time
	Alerts   []Alert
	// Still are the fingerprints of alerts that Alerts lacks though they still fire, as the source said when asked again. What was said of them holds.
	Still []string
	// Conditions are what a Kubernetes source brings in place of alerts.
	Conditions []Condition
	// NotRead names what the source could not read, such as Nodes.
	NotRead []string
	// Settings tells the settings the source was read with from others, and is empty where Marmot doesn't have them.
	Settings []byte
	// Complete is false for a read that was cut short.
	Complete bool
	// Unsure is that what the read lacks could not be asked for again, so none of it is known to be over.
	Unsure bool
}

// Access is what somebody may be told.
type Access struct {
	Sight sight.Sight
	Roles sight.Roles
	// MayUse says whether somebody may use the tools of a source, as only they are told its words. Nil, it is the permission to use tools, for those who see every asset.
	MayUse func(ctx context.Context, viewer auth.Principal, source string) (bool, error)
	// Watched says what alert rules watch, by their ids. Nil, an alert is only about what its labels name.
	Watched func(ctx context.Context, ids []string) (map[string][]string, error)
}

func (a Access) mayUse(ctx context.Context, viewer auth.Principal, source string) (bool, error) {
	if sight.IsVisitor(viewer) {
		return false, nil
	}
	if a.MayUse != nil {
		return a.MayUse(ctx, viewer, source)
	}
	if ok, err := sight.May(ctx, a.Roles, viewer, "tool", "use"); err != nil || !ok {
		return false, err
	}
	return a.Sight.SeesEverything(ctx, viewer)
}

func (a Access) mayViewPipelines(ctx context.Context, viewer auth.Principal) (bool, error) {
	if sight.IsVisitor(viewer) {
		return false, nil
	}
	return sight.May(ctx, a.Roles, viewer, "ingestion", "view")
}

// words is a source's text as one short line without credentials or characters nobody sees.
func words(s string) string {
	s = strings.Join(strings.Fields(llm.RedactSecrets(llm.Scrub(s))), " ")
	if utf8.RuneCountInString(s) <= maxWords {
		return s
	}
	return strings.TrimSpace(string([]rune(s)[:maxWords-1])) + "…"
}

// sinceOf is when an alert says it started, or when it was read if it says nothing sensible or names a time to come. own is whether it is the alert's.
func sinceOf(text string, read time.Time) (since time.Time, own bool) {
	at, err := time.Parse(time.RFC3339Nano, text)
	if err != nil || at.Year() < 2000 || at.After(read) {
		return read, false
	}
	return at.UTC(), true
}
