package grafana

import (
	"context"
	"net"
	"net/http/httptrace"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDiscover_ADataSourcePointsAtItsAddress(t *testing.T) {
	f := newFakeGrafana()
	for name, ds := range map[string]struct{ url, access string }{
		"Inside":     {"http://loki.monitoring.svc:3100/loki", "proxy"},
		"Signed in":  {"https://ann:hunter2@prometheus.example.com/x?token=hunter2", "proxy"},
		"In browser": {"http://loki.monitoring.svc:3100", "direct"},
		"Here":       {"http://localhost:9090", "proxy"},
		"No address": {"", "proxy"},
	} {
		f.withDatasource(map[string]any{"id": 1, "uid": name, "name": name, "type": "loki", "url": ds.url, "access": ds.access})
	}
	result := discover(t, f, nil)
	points := map[string][]pluginsdk.Pointer{}
	for _, a := range result.Assets {
		if a.Type == "DataSource" {
			points[*a.Name] = a.PointsAt
		}
	}
	at := func(value string) []pluginsdk.Pointer {
		return []pluginsdk.Pointer{{Identifier: pluginsdk.Identifier{Kind: "host", Value: value}, Relation: "served_by", Evidence: "address"}}
	}
	assert.Equal(t, map[string][]pluginsdk.Pointer{
		"Inside": at("loki.monitoring.svc:3100"), "Signed in": at("prometheus.example.com:443"), "In browser": nil, "Here": nil, "No address": nil,
	}, points)
	assert.Empty(t, result.ReachedAt, "the test server is on this machine, which is no place")
}

type connTo struct {
	net.Conn
	at string
}

func (c connTo) RemoteAddr() net.Addr {
	a, _ := net.ResolveTCPAddr("tcp", c.at)
	return a
}

func TestWhereGrafanaWasReached(t *testing.T) {
	values := func(host string) []string {
		r := &reachedAddresses{}
		trace := httptrace.ContextClientTrace(r.watch(context.Background()))
		require.NotNil(t, trace)
		for range 2 {
			trace.GotConn(httptrace.GotConnInfo{Conn: connTo{at: "10.43.0.20:3000"}})
		}
		trace.GotConn(httptrace.GotConnInfo{Conn: connTo{at: "10.43.0.99:3000"}, Reused: true})
		var got []string
		for _, id := range r.at(host) {
			got = append(got, id.Value)
		}
		return got
	}
	// Go reads the proxy settings once and never uses one for an address of this machine, so the case with a proxy is not covered here.
	assert.Equal(t, []string{"grafana.monitoring.svc:3000", "10.43.0.20:3000"}, values("http://grafana.monitoring.svc:3000"))
	assert.Equal(t, []string{"grafana.example.com:443", "10.43.0.20:3000"}, values("https://grafana.example.com/grafana"))
}
