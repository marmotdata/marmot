package llm

import "testing"

func TestNewAnthropicModelFederation(t *testing.T) {
	fed := FederationConfig{
		IdentityTokenFile: "/var/run/secrets/anthropic.com/token",
		RuleID:            "fdrl_01abc",
		OrganizationID:    "9b43825e-0000-0000-0000-000000000000",
	}
	if _, err := NewAnthropicModel(AnthropicConfig{Model: "claude-opus-5-5", Federation: fed}); err != nil {
		t.Fatalf("federation: %v", err)
	}
	if _, err := NewAnthropicModel(AnthropicConfig{Model: "claude-opus-5-5", APIKey: "k", Federation: fed}); err == nil {
		t.Fatal("a key and federation together must be refused")
	}
	fed.OrganizationID = ""
	if _, err := NewAnthropicModel(AnthropicConfig{Model: "claude-opus-5-5", Federation: fed}); err == nil {
		t.Fatal("federation without an organization must be refused")
	}
}
