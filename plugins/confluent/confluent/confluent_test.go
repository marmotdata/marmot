package confluent

import (
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// TestValidatePinsConfluentAuthentication checks the settings the form hides are set to Confluent Cloud's own, SASL over TLS with PLAIN, so a config from the form signs in, and that a missing API key is refused rather than connecting without SASL.
func TestValidatePinsConfluentAuthentication(t *testing.T) {
	s := &Source{}
	form := pluginsdk.RawConfig{
		"bootstrap_servers": "pkc-1.example.test:9092",
		"authentication":    map[string]any{"username": "key", "password": "secret"},
	}
	out, err := s.Validate(form)
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	auth, _ := out["authentication"].(map[string]any)
	if auth["type"] != "sasl_ssl" || auth["mechanism"] != "PLAIN" || auth["username"] != "key" || auth["password"] != "secret" {
		t.Errorf("authentication = %v, want type sasl_ssl, mechanism PLAIN and the form's key and secret", auth)
	}
	if _, set := form["authentication"].(map[string]any)["type"]; set {
		t.Errorf("Validate changed the caller's config")
	}

	_, err = s.Validate(pluginsdk.RawConfig{"bootstrap_servers": "pkc-1.example.test:9092"})
	if err == nil || !strings.Contains(err.Error(), "API key") {
		t.Errorf("Validate without an API key: err = %v, want an error asking for the API key", err)
	}
}

// TestValidatePinsTLS checks TLS stays on whatever the config says, since Confluent Cloud only accepts TLS and the API key must never travel unencrypted, while other TLS settings given are kept.
func TestValidatePinsTLS(t *testing.T) {
	s := &Source{}
	out, err := s.Validate(pluginsdk.RawConfig{
		"bootstrap_servers": "pkc-1.example.test:9092",
		"authentication":    map[string]any{"username": "key", "password": "secret"},
		"tls":               map[string]any{"enabled": false, "ca_cert_path": "/etc/ssl/ca.pem"},
	})
	if err != nil {
		t.Fatalf("Validate: %v", err)
	}
	tls, _ := out["tls"].(map[string]any)
	if tls["enabled"] != true || tls["ca_cert_path"] != "/etc/ssl/ca.pem" {
		t.Errorf("tls = %v, want enabled true and the given ca_cert_path kept", tls)
	}
}
