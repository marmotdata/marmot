package nats

import (
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// TestValidateTLSDefault checks tls defaults to true when the key is absent, as documented, and an explicit false is kept; Discover takes its config from Validate.
func TestValidateTLSDefault(t *testing.T) {
	s := &Source{}
	if _, err := s.Validate(pluginsdk.RawConfig{"host": "localhost"}); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if !s.config.TLS {
		t.Errorf("tls = false with the key absent, want the documented default true")
	}
	if _, err := s.Validate(pluginsdk.RawConfig{"host": "localhost", "tls": false}); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if s.config.TLS {
		t.Errorf("tls = true with tls false set, want false")
	}
}
