package community

import (
	"maps"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
)

// TrustedConfig is the config Marmot runs a community plugin with: the stored config, after any connection was injected into it, never what the plugin's Validate returned. Validate only answers whether the config is acceptable. A setting the plugin added as a default is kept only when the stored config does not have it, it is not "audience" and no network, file or sign-in rule reads it, so nothing that decides what the plugin may reach or which identity it signs in with comes from the plugin.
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
	return trusted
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
