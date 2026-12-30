package grafana

import (
	"context"
	"net/http"
	"net/http/httptrace"
	"sync"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// reachedAddresses keeps the addresses the connections to Grafana really went to, which show where Grafana runs when its data sources use names that only mean something there.
type reachedAddresses struct {
	mu    sync.Mutex
	peers []string
}

// watch returns a context whose requests are noted.
func (r *reachedAddresses) watch(ctx context.Context) context.Context {
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GotConn: func(info httptrace.GotConnInfo) {
		r.mu.Lock()
		defer r.mu.Unlock()
		if !info.Reused {
			r.peers = append(r.peers, info.Conn.RemoteAddr().String())
		}
	}})
}

// at returns the address in the settings and those of the connections. Behind a proxy the connections went to the proxy, so they say nothing.
func (r *reachedAddresses) at(host string) []pluginsdk.Identifier {
	r.mu.Lock()
	defer r.mu.Unlock()
	req, err := http.NewRequest(http.MethodGet, host, nil) //nolint:noctx // only read for its proxy, never sent
	if err != nil {
		return nil
	}
	if proxy, err := http.ProxyFromEnvironment(req); err != nil || proxy != nil {
		return nil
	}
	var at []pluginsdk.Identifier
	for _, address := range append([]string{host}, r.peers...) {
		if id, ok := pluginsdk.HostIdentifier(address); ok {
			at = append(at, id)
		}
	}
	return pluginsdk.CleanIdentifiers(at)
}
