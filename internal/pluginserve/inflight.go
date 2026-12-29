package pluginserve

import (
	"sync"

	pb "github.com/marmotdata/marmot/internal/pluginserve/proto"
)

// maxIdentityAsks is how many tokens may be asked for during one tool call: under a standing approval the plugin is called twice, and a call that lasts has its token replaced once.
const maxIdentityAsks = 4

// ToolInFlight is a tool sent to a process that serves here, which has not answered yet.
type ToolInFlight struct {
	Source, Tool, Actor string
	// Binding is nil for a runner outside Marmot.
	Binding *Binding
}

type inFlight struct {
	mu    sync.Mutex
	calls map[string]*toolAsks
}

type toolAsks struct {
	call ToolInFlight
	asks int
}

// add notes that fq is being sent, until the function it returns is called.
func (f *inFlight) add(fq *pb.ForwardedQuery) (done func()) {
	nonce := string(fq.Nonce)
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.calls == nil {
		f.calls = map[string]*toolAsks{}
	}
	f.calls[nonce] = &toolAsks{call: ToolInFlight{Source: fq.Source, Tool: fq.Tool, Actor: fq.Actor, Binding: bindingOf(fq)}}
	return func() {
		f.mu.Lock()
		defer f.mu.Unlock()
		delete(f.calls, nonce)
	}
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
