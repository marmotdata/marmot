package community

import (
	"maps"
	"slices"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// TrustedConfig is the config Marmot runs a community plugin with: the stored config, after any connection was injected into it, never what the plugin's Validate returned. Validate only answers whether the config is acceptable. A setting the plugin added as a default is kept only when the stored config does not have it, it is not "audience" and no network, file or sign-in rule reads it, so nothing that decides what the plugin may reach or which identity it signs in with comes from the plugin. Whether the plugin signs in with Marmot's identity is decided by Marmot from the stored config and the approved sign-in methods, as FederatedAudience does.
func TrustedConfig(stored, validated map[string]any, permissions pluginsdk.Permissions, signIn []pluginsdk.SignInMethod) map[string]any {
	trusted := maps.Clone(stored)
	if trusted == nil {
		trusted = map[string]any{}
	}
	read := RuleSettings(permissions, signIn)
	for key, value := range validated {
		if _, ok := stored[key]; ok || read[key] {
			continue
		}
		trusted[key] = value
	}
	if audience, ok := FederatedAudience(stored, signIn); ok {
		pluginsdk.SetAudience(trusted, audience)
	}
	return trusted
}

// FederatedAudience is the audience Marmot gives a stored config that signs in to a cloud with Marmot's identity without saying so in "audience": one whose settings hold every required setting of an approved method that exchanges Marmot's identity with a cloud's token service, such as an AWS role ARN and region. The audience is derived with pluginsdk.DeriveAudience from the stored config alone, so neither the plugin's Validate nor the config's own wording decides it. Other methods signing in with Marmot's identity share their settings with a token or key, so for them the stored "audience", which the pipeline form sets, stays the only way to choose it. A config that also holds every required setting of a method with a credential of its own, such as a client secret beside the same tenant and client, signs in with that instead.
func FederatedAudience(stored map[string]any, signIn []pluginsdk.SignInMethod) (string, bool) {
	if pluginsdk.Federated(stored) {
		return "", false
	}
	for _, method := range signIn {
		if method.Identity != pluginsdk.SignInIdentityMarmot || method.Federation == nil || method.Federation.Kind != pluginsdk.FederationCloudSTS || len(method.Required) == 0 {
			continue
		}
		if !holdsAll(stored, method.Required) || signsInOtherwise(stored, method, signIn) {
			continue
		}
		// DeriveAudience answers only for a config that federates, so it is asked about a copy marked as one; the marker is never what it returns, since a cloud's audience comes from its method.
		marked := pluginsdk.RawConfig(maps.Clone(stored))
		pluginsdk.SetAudience(marked, federationMarker)
		audience, federated, err := pluginsdk.DeriveAudience([]pluginsdk.SignInMethod{method}, marked)
		if err != nil || !federated || audience == federationMarker {
			return "", false
		}
		return audience, true
	}
	return "", false
}

func holdsAll(stored map[string]any, settings []string) bool {
	return !slices.ContainsFunc(settings, func(path string) bool { return !settingSet(pluginsdk.SettingAt(stored, path)) })
}

// signsInOtherwise reports whether stored holds all that a method without Marmot's identity requires, some of which identity does not.
func signsInOtherwise(stored map[string]any, identity pluginsdk.SignInMethod, signIn []pluginsdk.SignInMethod) bool {
	return slices.ContainsFunc(signIn, func(other pluginsdk.SignInMethod) bool {
		more := slices.ContainsFunc(other.Required, func(path string) bool { return !slices.Contains(identity.Required, path) })
		return other.Identity != pluginsdk.SignInIdentityMarmot && more && holdsAll(stored, other.Required)
	})
}

// federationMarker is the placeholder audience FederatedAudience marks a copy of the config with.
const federationMarker = "marmot"

// settingSet reports whether a setting holds a value, as the plugin SDK decides which sign-in method a config uses.
func settingSet(value any) bool {
	switch v := value.(type) {
	case nil:
		return false
	case string:
		return strings.TrimSpace(v) != ""
	case bool:
		return v
	}
	return true
}

// RuleSettings are the top-level settings the approved rules read: those named by network and file rules, the settings the host writes sign-in tokens into, every setting of a sign-in method and "audience", which decides whether the plugin signs in with Marmot's identity.
func RuleSettings(permissions pluginsdk.Permissions, signIn []pluginsdk.SignInMethod) map[string]bool {
	read := map[string]bool{"audience": true}
	add := func(path string) {
		if path == "" {
			return
		}
		top, _, _ := strings.Cut(path, ".")
		read[top] = true
	}
	for _, rule := range permissions.Network {
		add(rule.FromConfig)
		add(rule.PortFromConfig)
	}
	for _, rule := range permissions.Files {
		add(rule.FromConfig)
	}
	for _, field := range SignInSettings(permissions) {
		add(field)
	}
	for _, method := range signIn {
		for _, field := range method.Fields {
			add(field)
		}
		for _, field := range method.Required {
			add(field)
		}
		if method.Federation != nil {
			add(method.Federation.AudienceFrom)
		}
	}
	return read
}

// SignInSettings are the settings Marmot's sign-ins write a grant or a token into: an oauth2 sign-in's token field, and the connection and token settings of the github sign-in.
func SignInSettings(permissions pluginsdk.Permissions) []string {
	var fields []string
	for _, s := range permissions.SignIn {
		switch s.Type {
		case pluginsdk.HostSignInOAuth2:
			if s.TokenField != "" {
				fields = append(fields, s.TokenField)
			}
		case pluginsdk.HostSignInGitHub:
			fields = append(fields, "connection", "token")
		}
	}
	return fields
}
