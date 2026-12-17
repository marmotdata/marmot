package sandbox

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"
)

// Event kinds recorded on a run.
const (
	EventDial          = "dial"
	EventDialUnix      = "dial_unix"
	EventLookup        = "lookup"
	EventIdentityToken = "identity_token"
)

// Event is one thing a plugin asked the host for during a run, allowed or not.
type Event struct {
	Time time.Time `json:"time"`
	Kind string    `json:"kind"`
	// Target is what the plugin asked for: host:port, a socket path, the name looked up or the audience of an identity token.
	Target string `json:"target"`
	// Address is the address the host connected to, for an allowed dial.
	Address string `json:"address,omitempty"`
	Allowed bool   `json:"allowed"`
	// Reason is the refusal the plugin was given.
	Reason string `json:"reason,omitempty"`
	// Approve is the allowance that would let a refused request through, when one exists: "host:port", "unix:/path" or a file path.
	Approve string `json:"approve,omitempty"`
}

// RunLimits cap what a plugin may ask of the broker over one run. A zero field takes its default.
type RunLimits struct {
	// Connections is the most connections opened over the run, and OpenConnections the most held at once.
	Connections     int
	OpenConnections int
	// Bytes is the most data moved over all connections, both ways.
	Bytes int64
	// Lookups is the most DNS questions answered, and TXTBytes the most text one TXT answer may hold.
	Lookups  int
	TXTBytes int
	// IdentityTokens is the most identity tokens minted.
	IdentityTokens int
}

// Default run limits.
const (
	DefaultConnections     = 2048
	DefaultOpenConnections = 128
	DefaultBytes           = 16 << 30
	DefaultLookups         = 512
	DefaultTXTBytes        = 8 << 10
	DefaultIdentityTokens  = 64
)

func (l RunLimits) withDefaults() RunLimits {
	if l.Connections <= 0 {
		l.Connections = DefaultConnections
	}
	if l.OpenConnections <= 0 {
		l.OpenConnections = DefaultOpenConnections
	}
	if l.Bytes <= 0 {
		l.Bytes = DefaultBytes
	}
	if l.Lookups <= 0 {
		l.Lookups = DefaultLookups
	}
	if l.TXTBytes <= 0 {
		l.TXTBytes = DefaultTXTBytes
	}
	if l.IdentityTokens <= 0 {
		l.IdentityTokens = DefaultIdentityTokens
	}
	return l
}

// maxEvents bounds the record of one run, so a plugin cannot grow it without end. The counters keep counting past it.
const maxEvents = 4096

// Run is the broker's memory of one pipeline run: its allowances, its budget and everything the plugin asked for. One Run is shared by every plugin process of the run, so the caps hold across them.
type Run struct {
	// Pipeline names the pipeline in messages. It may be empty.
	Pipeline string
	// AllowedPrivateHosts are the private, local and loopback endpoints the pipeline's owner confirmed, each as "host:port" with the host as the config writes it, or "unix:" and a socket path.
	AllowedPrivateHosts []string
	// AllowedPaths are the local paths the pipeline's owner confirmed.
	AllowedPaths []string
	// MemoryBytes and Processes are the pipeline's own limits for each plugin process, when it sets them; zero leaves the plugin's.
	MemoryBytes uint64
	Processes   uint64
	// Limits cap the run.
	Limits RunLimits

	mu          sync.Mutex
	connections int
	open        int
	bytes       int64
	lookups     int
	tokens      int
	events      []Event
	dropped     int
	srvTargets  map[string]bool
	reached     map[string]bool
}

// NewRun returns a Run with no allowances and the default limits.
func NewRun(pipeline string) *Run {
	return &Run{Pipeline: pipeline}
}

type runKey struct{}

// WithRun attaches the run a plugin call belongs to, so its allowances apply and its connections are counted and recorded there.
func WithRun(ctx context.Context, run *Run) context.Context {
	return context.WithValue(ctx, runKey{}, run)
}

// RunFrom returns the run WithRun attached, or nil.
func RunFrom(ctx context.Context) *Run {
	run, _ := ctx.Value(runKey{}).(*Run)
	return run
}

// ReachedHosts returns every host:port the plugin connected to through the broker in this run, sorted. Unlike the events it is never cut short, since the connection cap bounds it.
func (r *Run) ReachedHosts() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, 0, len(r.reached))
	for target := range r.reached {
		out = append(out, target)
	}
	sort.Strings(out)
	return out
}

func (r *Run) rememberReached(target string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.reached == nil {
		r.reached = map[string]bool{}
	}
	r.reached[strings.ToLower(target)] = true
}

// Events returns what the plugin asked for so far, in order.
func (r *Run) Events() []Event {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Event(nil), r.events...)
}

// DroppedEvents is how many events were not kept because the record was full.
func (r *Run) DroppedEvents() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.dropped
}

func (r *Run) record(event Event) {
	event.Time = time.Now().UTC()
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.events) >= maxEvents {
		r.dropped++
		return
	}
	r.events = append(r.events, event)
}

// pipelineLabel names the pipeline in a message.
func (r *Run) pipelineLabel() string {
	if r.Pipeline == "" {
		return "this pipeline"
	}
	return "pipeline " + r.Pipeline
}

// allowsPrivate reports whether the pipeline's owner confirmed host:port.
func (r *Run) allowsPrivate(host string, port int) bool {
	want := strings.ToLower(fmt.Sprintf("%s:%d", bracket(host), port))
	for _, allowed := range r.AllowedPrivateHosts {
		if strings.ToLower(strings.TrimSpace(allowed)) == want {
			return true
		}
	}
	return false
}

// allowsPrivateName reports whether the pipeline's owner confirmed host on some port, which is what answering a lookup of its addresses needs.
func (r *Run) allowsPrivateName(host string) bool {
	prefix := strings.ToLower(bracket(host)) + ":"
	for _, allowed := range r.AllowedPrivateHosts {
		if strings.HasPrefix(strings.ToLower(strings.TrimSpace(allowed)), prefix) {
			return true
		}
	}
	return false
}

// bracket writes an IPv6 address the way host:port needs it.
func bracket(host string) string {
	if strings.Contains(host, ":") && !strings.HasPrefix(host, "[") {
		return "[" + host + "]"
	}
	return host
}

func (r *Run) rememberSRV(host string, port int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.srvTargets == nil {
		r.srvTargets = map[string]bool{}
	}
	r.srvTargets[fmt.Sprintf("%s:%d", host, port)] = true
}

func (r *Run) knowsSRV(host string, port int) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.srvTargets[fmt.Sprintf("%s:%d", host, port)]
}

func (r *Run) knowsSRVName(host string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	for target := range r.srvTargets {
		if strings.HasPrefix(target, host+":") {
			return true
		}
	}
	return false
}

// takeConnection counts one more connection against the run, or says which cap it would pass.
func (r *Run) takeConnection() error {
	limits := r.Limits.withDefaults()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.connections >= limits.Connections {
		return fmt.Errorf("this run has opened %d connections, the most one run may open", limits.Connections)
	}
	if r.open >= limits.OpenConnections {
		return fmt.Errorf("this run holds %d connections open, the most one run may hold at once; close connections that are no longer used", limits.OpenConnections)
	}
	if r.bytes >= limits.Bytes {
		return fmt.Errorf("this run has moved %d MiB over the network, the most one run may move", limits.Bytes>>20)
	}
	r.connections++
	r.open++
	return nil
}

func (r *Run) releaseConnection() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.open--
}

// addBytes counts data moved and reports whether the run is still within its cap.
func (r *Run) addBytes(n int) bool {
	limits := r.Limits.withDefaults()
	r.mu.Lock()
	defer r.mu.Unlock()
	r.bytes += int64(n)
	return r.bytes <= limits.Bytes
}

func (r *Run) takeLookup() error {
	limits := r.Limits.withDefaults()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.lookups >= limits.Lookups {
		return fmt.Errorf("this run has asked %d DNS questions, the most one run may ask", limits.Lookups)
	}
	r.lookups++
	return nil
}

func (r *Run) takeToken() error {
	limits := r.Limits.withDefaults()
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.tokens >= limits.IdentityTokens {
		return fmt.Errorf("this run has asked for %d identity tokens, the most one run may ask for", limits.IdentityTokens)
	}
	r.tokens++
	return nil
}
