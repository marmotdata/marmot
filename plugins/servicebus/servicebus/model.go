package servicebus

import (
	"context"
	"net/url"
	"sort"
	"strings"
)

// The plugin reads a namespace through one of two backends, Azure Resource Manager or the namespace's own management endpoint, and both fill the shapes below.

// maxDuration is the TimeSpan.MaxValue Service Bus reports for a time to live or idle timeout that is not set.
const maxDuration = "P10675199DT2H48M5.4775807S"

// Entity statuses the tools move between.
const (
	statusActive   = "Active"
	statusDisabled = "Disabled"
)

// nsInfo is a namespace. ID is its Azure Resource Manager ID, empty when it was read through a connection string.
type nsInfo struct {
	ID                  string
	Name                string
	Location            string
	SKU                 string
	Status              string
	ProvisioningState   string
	CreatedAt           string
	Endpoint            string
	ZoneRedundant       bool
	MinimumTLSVersion   string
	PublicNetworkAccess string
	DisableLocalAuth    bool
}

// entityProps are the settings of a queue, topic or subscription, as Service Bus reports them. Counts and sizes are left out: they change with every message.
type entityProps struct {
	Status                      string
	LockDuration                string
	DefaultMessageTimeToLive    string
	AutoDeleteOnIdle            string
	DuplicateDetectionWindow    string
	MaxSizeInMegabytes          int64
	MaxMessageSizeInKilobytes   int64
	MaxDeliveryCount            int
	RequiresSession             bool
	RequiresDuplicateDetection  bool
	DeadLetteringOnExpiration   bool
	DeadLetteringOnFilterErrors bool
	EnablePartitioning          bool
	EnableExpress               bool
	EnableBatchedOperations     bool
	SupportOrdering             bool
	ForwardTo                   string
	ForwardDeadLetteredTo       string
	CreatedAt                   string
	UpdatedAt                   string
}

type queue struct {
	Name  string
	Props entityProps
}

type topic struct {
	Name          string
	Props         entityProps
	Subscriptions []subscription
}

type subscription struct {
	Name  string
	Props entityProps
	Rules []rule
}

// rule is a subscription rule: its filter as SQL or as correlation properties, and its action.
type rule struct {
	Name        string
	SQL         string
	Correlation map[string]string
	Action      string
}

// nsContents is what the plugin catalogues in one namespace.
type nsContents struct {
	Namespace nsInfo
	Queues    []queue
	Topics    []topic
}

// runtimeInfo is an entity's message counts. A count Service Bus did not report is nil.
type runtimeInfo struct {
	Status             string `json:"status"`
	MessageCount       *int64 `json:"message_count"`
	Active             *int64 `json:"active_message_count"`
	DeadLetter         *int64 `json:"dead_letter_message_count"`
	Scheduled          *int64 `json:"scheduled_message_count"`
	Transfer           *int64 `json:"transfer_message_count"`
	TransferDeadLetter *int64 `json:"transfer_dead_letter_message_count"`
	SizeInBytes        *int64 `json:"size_in_bytes,omitempty"`
}

// entityState is what a status change depends on: the status, and when the entity last changed, so a change made between plan and execute is caught.
type entityState struct {
	Status    string
	UpdatedAt string
}

// entityRef names a queue, or a subscription of a topic, in a namespace.
type entityRef struct {
	Queue        string
	Topic        string
	Subscription string
}

func (e entityRef) isSubscription() bool { return e.Subscription != "" }

// path is the entity's path in Service Bus: the queue name, or topic/Subscriptions/subscription.
func (e entityRef) path() string {
	if e.isSubscription() {
		return e.Topic + "/Subscriptions/" + e.Subscription
	}
	return e.Queue
}

// parseEntity reads an entity path, the queue name or topic/Subscriptions/subscription. Queue and topic names may hold slashes, though not at either end or twice in a row; a subscription name may not.
func parseEntity(path string) (entityRef, bool) {
	parts := strings.Split(path, "/")
	for _, p := range parts {
		if p == "" {
			return entityRef{}, false
		}
	}
	if len(parts) >= 3 && strings.EqualFold(parts[len(parts)-2], "Subscriptions") {
		t := strings.Join(parts[:len(parts)-2], "/")
		s := parts[len(parts)-1]
		if t == "" || s == "" {
			return entityRef{}, false
		}
		return entityRef{Topic: t, Subscription: s}, true
	}
	return entityRef{Queue: path}, true
}

// backend reads and changes one kind of Service Bus API.
type backend interface {
	// namespaces lists the namespaces the config reads.
	namespaces(ctx context.Context) ([]nsInfo, error)
	// read reads a namespace's queues, topics, subscriptions and rules.
	read(ctx context.Context, ns nsInfo) (*nsContents, error)
	// runtime reads an entity's message counts.
	runtime(ctx context.Context, ns nsInfo, e entityRef) (*runtimeInfo, error)
	// state reads what a status change depends on.
	state(ctx context.Context, ns nsInfo, e entityRef) (*entityState, error)
	// setStatus changes an entity's status and nothing else.
	setStatus(ctx context.Context, ns nsInfo, e entityRef, status string) error
}

// forwardTarget reads the entity a ForwardTo or ForwardDeadLetteredMessagesTo names: a bare name, or a URL whose path is the entity's.
func forwardTarget(v string) string {
	v = strings.TrimSpace(v)
	if v == "" {
		return ""
	}
	if strings.Contains(v, "://") {
		u, err := url.Parse(v)
		if err != nil {
			return ""
		}
		return strings.Trim(u.Path, "/")
	}
	return strings.Trim(v, "/")
}

// describeRule renders a rule as one line: its name, its filter and any action.
func describeRule(r rule) string {
	var filter string
	if len(r.Correlation) > 0 {
		keys := make([]string, 0, len(r.Correlation))
		for k := range r.Correlation {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			parts = append(parts, k+"="+r.Correlation[k])
		}
		filter = "correlation " + strings.Join(parts, ", ")
	} else {
		filter = "sql " + r.SQL
	}
	out := r.Name + ": " + filter
	if r.Action != "" {
		out += " | action " + r.Action
	}
	return out
}
