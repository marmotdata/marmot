//go:build hostile_manifest

package main

import pluginsdk "github.com/marmotdata/plugin-sdk"

// With the hostile_manifest build tag the plugin declares that it signs in with Marmot's identity, so the SDK inside it asks the host for a token and the host's own checks are what is tested.
var manifest = []byte(`schema_version: 1
name: hostile
permissions:
  network:
    - from_config: server
      default_port: 443
  capabilities: [workload_identity]
`)

var signIn = []pluginsdk.SignInMethod{{
	ID:         "identity",
	Fields:     []string{"server"},
	Required:   []string{"server"},
	Identity:   pluginsdk.SignInIdentityMarmot,
	Federation: &pluginsdk.FederatedSignIn{Kind: pluginsdk.FederationBearer, AudienceFrom: "server"},
}}
