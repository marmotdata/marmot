package pluginserve

import (
	"encoding/json"
	"sync"

	"github.com/marmotdata/marmot/internal/fault"
	pb "github.com/marmotdata/marmot/internal/pluginserve/proto"
)

// maxIdentityAsks is how many tokens may be asked for during one tool call: under a standing approval the plugin is called twice, and a call that lasts has its token replaced once.
const maxIdentityAsks = 4

// ToolInFlight is a tool sent to a process that serves here, which has not answered yet.
type ToolInFlight struct {
	Source, Tool, Actor string
	// Repo is the repo parameter of the call, empty for one that has none.
	Repo string
	// Binding is nil for a runner outside Marmot.
	Binding *Binding

	// WhenDone runs f once the call has been answered or given up. It returns false, and f never runs, when that was already so.
	WhenDone func(f func()) bool
}

type inFlight struct {
	mu    sync.Mutex
	calls map[string]*toolAsks
}

type toolAsks struct {
	call ToolInFlight
	asks int
	// connected is set once the call was given the token of a connection.
	connected bool
	after     []func()
}

// add notes that fq is being sent, until the function it returns is called.
func (f *inFlight) add(fq *pb.ForwardedQuery) (done func()) {
	nonce := string(fq.Nonce)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.calls == nil {
		f.calls = map[string]*toolAsks{}
	}
	f.calls[nonce] = &toolAsks{call: ToolInFlight{Source: fq.Source, Tool: fq.Tool, Actor: fq.Actor, Repo: repoOf(fq.ParamsJson), Binding: bindingOf(fq), WhenDone: func(then func()) bool {
		f.mu.Lock()
		defer f.mu.Unlock()
		c := f.calls[nonce]
		if c != nil {
			c.after = append(c.after, then)
		}
		return c != nil
	}}}
	return func() {
		f.mu.Lock()
		c := f.calls[nonce]
		delete(f.calls, nonce)
		f.mu.Unlock()
		if c == nil {
			return
		}
		for _, then := range c.after {
			func() {
				defer fault.Caught(nil, "Clearing up after a tool call failed")
				then()
			}()
		}
	}
}

func repoOf(params []byte) string {
	var p struct {
		Repo any `json:"repo"`
	}
	if json.Unmarshal(params, &p) != nil {
		return ""
	}
	repo, _ := p.Repo.(string)
	return repo
}

// TakeToolInFlight returns the tool that was sent from this replica with nonce and is not answered yet, for a token to be minted for it. It counts how often it is asked, and answers no more than maxIdentityAsks times for one call.
func (h *Hub) TakeToolInFlight(nonce []byte) (ToolInFlight, bool) {
	h.inFlight.mu.Lock()
	defer h.inFlight.mu.Unlock()
	c := h.inFlight.calls[string(nonce)]
	if c == nil || c.asks >= maxIdentityAsks {
		return ToolInFlight{}, false
	}
	c.asks++
	return c.call, true
}

// TakeConnectionInFlight is TakeToolInFlight for the token of a connection, of which one call is given one.
func (h *Hub) TakeConnectionInFlight(nonce []byte) (ToolInFlight, bool) {
	h.inFlight.mu.Lock()
	defer h.inFlight.mu.Unlock()
	c := h.inFlight.calls[string(nonce)]
	if c == nil || c.connected {
		return ToolInFlight{}, false
	}
	c.connected = true
	return c.call, true
}
