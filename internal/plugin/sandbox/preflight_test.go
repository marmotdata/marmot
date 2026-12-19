package sandbox

import (
	"net"
	"strconv"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
)

// TestNamedTakesTheSameFromConfigPortAsTheBroker holds the endpoint a pipeline's owner is asked to allow to the port the broker lets the plugin dial: port, then port_from_config, then the port in the value, then the URL scheme's usual port, then default_port.
func TestNamedTakesTheSameFromConfigPortAsTheBroker(t *testing.T) {
	cases := []struct {
		name   string
		rule   pluginsdk.NetworkRule
		config pluginsdk.RawConfig
		port   int
	}{
		{"an http URL uses 80", pluginsdk.NetworkRule{FromConfig: "url", DefaultPort: 443}, pluginsdk.RawConfig{"url": "http://wiki.example.com"}, 80},
		{"an https URL uses 443", pluginsdk.NetworkRule{FromConfig: "url", DefaultPort: 8443}, pluginsdk.RawConfig{"url": "https://wiki.example.com/page"}, 443},
		{"a ws URL uses 80", pluginsdk.NetworkRule{FromConfig: "url", DefaultPort: 443}, pluginsdk.RawConfig{"url": "ws://wiki.example.com"}, 80},
		{"a URL's own port wins over its scheme's", pluginsdk.NetworkRule{FromConfig: "url", DefaultPort: 443}, pluginsdk.RawConfig{"url": "http://wiki.example.com:3000"}, 3000},
		{"a bare host falls back to default_port", pluginsdk.NetworkRule{FromConfig: "url", DefaultPort: 443}, pluginsdk.RawConfig{"url": "wiki.example.com"}, 443},
		{"another scheme falls back to default_port", pluginsdk.NetworkRule{FromConfig: "url", DefaultPort: 6432}, pluginsdk.RawConfig{"url": "postgres://wiki.example.com/db"}, 6432},
		{"port_from_config wins over the scheme", pluginsdk.NetworkRule{FromConfig: "url", PortFromConfig: "port", DefaultPort: 443}, pluginsdk.RawConfig{"url": "http://wiki.example.com", "port": 9000}, 9000},
		{"an explicit port still wins", pluginsdk.NetworkRule{FromConfig: "url", Port: 5432}, pluginsdk.RawConfig{"url": "http://wiki.example.com:3000"}, 5432},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			permissions := pluginsdk.Permissions{Network: []pluginsdk.NetworkRule{tc.rule}}
			want := net.JoinHostPort("wiki.example.com", strconv.Itoa(tc.port))
			assert.Equal(t, []Need{{Kind: NeedHost, Value: want}}, Named(permissions, tc.config))
			assert.True(t, permissions.Allows(tc.config, "wiki.example.com", tc.port), "the broker allows the port the owner is asked about")
			for _, other := range []int{80, 443, 3000, 5432, 6432, 9000} {
				if other != tc.port {
					assert.False(t, permissions.Allows(tc.config, "wiki.example.com", other), "port %d", other)
				}
			}
		})
	}
}
