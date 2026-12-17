package sandbox

import (
	"context"
	"fmt"
	"net/url"
	"strconv"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// IdentityConfig is what the host knows about one call of a confined plugin that may sign in with Marmot's identity.
type IdentityConfig struct {
	// Permissions are the permissions an administrator approved for the plugin.
	Permissions pluginsdk.Permissions
	// SignIn are the sign-in methods of the plugin as it was approved, which say how an audience follows from a config.
	SignIn []pluginsdk.SignInMethod
	// Config is the pipeline's configuration, as the host stored it. The audience is derived from it, never from anything the plugin says during the call.
	Config pluginsdk.RawConfig
	// Run receives the record of every token asked for.
	Run *Run
	// Mint mints the pipeline's token: its subject names the pipeline and it lives a few minutes.
	Mint pluginsdk.IdentityMinter
}

// NewIdentityHandler returns the handler that answers a confined plugin's requests for Marmot's identity token. A token is minted only when the plugin was approved for workload identity, only for the audience the host derives from the pipeline's own configuration, and only when the approved network rules let the plugin reach the server that audience names: a token is of no use to a plugin for a server it cannot connect to, and no plugin gets one for a server it was not approved for.
func NewIdentityHandler(cfg IdentityConfig) pluginsdk.IdentityHandler {
	run := cfg.Run
	if run == nil {
		run = NewRun("")
	}
	refuse := func(audience, format string, args ...any) (string, error) {
		reason := fmt.Sprintf(format, args...)
		run.record(Event{Kind: EventIdentityToken, Target: audience, Reason: reason})
		return "", status.Error(codes.PermissionDenied, reason)
	}
	return func(ctx context.Context, asked string) (string, error) {
		shown := quoteName(asked)
		if err := run.takeToken(); err != nil {
			return refuse(shown, "refused to mint an identity token: %v", err)
		}
		if !cfg.Permissions.HasCapability(pluginsdk.CapabilityWorkloadIdentity) {
			return refuse(shown, `refused to mint an identity token: the plugin was not approved to sign in with Marmot's identity. Its author adds %q to permissions.capabilities in marmot-plugin.yaml, and an administrator approves the new version`, pluginsdk.CapabilityWorkloadIdentity)
		}
		if cfg.Mint == nil {
			return refuse(shown, "refused to mint an identity token: this Marmot has no workload identity issuer for this call, so the pipeline signs in with credentials from its own settings")
		}
		audience, federated, err := pluginsdk.DeriveAudience(cfg.SignIn, cfg.Config)
		if err != nil {
			return refuse(shown, "refused to mint an identity token: %v", err)
		}
		if !federated {
			return refuse(shown, "refused to mint an identity token: the configuration of %s does not sign in with Marmot's identity", run.pipelineLabel())
		}
		if asked != audience {
			return refuse(shown, "refused to mint an identity token for %s: %s signs in to %s, and a token is minted for nothing else", shown, run.pipelineLabel(), audience)
		}
		host, port, line := audienceEndpoint(audience, cfg.Config)
		if host == "" {
			return refuse(shown, "refused to mint an identity token for %s: it does not name a server, so Marmot cannot tell where the token would be sent", shown)
		}
		if !cfg.Permissions.Allows(cfg.Config, host, port) {
			return refuse(shown, "refused to mint an identity token for %s: the token is sent to %s:%d, which the plugin's permissions do not allow it to connect to. Its author adds %s in marmot-plugin.yaml, and an administrator approves the new version", shown, host, port, line)
		}
		token, err := cfg.Mint(ctx, audience)
		if err != nil {
			run.record(Event{Kind: EventIdentityToken, Target: audience, Reason: err.Error()})
			return "", status.Error(codes.Unavailable, "minting the identity token: "+err.Error())
		}
		run.record(Event{Kind: EventIdentityToken, Target: audience, Allowed: true})
		return token, nil
	}
}

// Audiences of the clouds' token services, which name no server themselves.
const (
	awsAudience       = "sts.amazonaws.com"
	gcpAudiencePrefix = "//iam.googleapis.com/"
	gcpAudienceURL    = "https:" + gcpAudiencePrefix
)

// azureTokenHosts maps the audience each Entra ID cloud expects to the host its tokens are asked of.
var azureTokenHosts = map[string]string{
	"api://AzureADTokenExchange":      "login.microsoftonline.com",
	"api://AzureADTokenExchangeChina": "login.chinacloudapi.cn",
	"api://AzureADTokenExchangeUSGov": "login.microsoftonline.us",
}

// audienceEndpoint returns the server a token for audience is sent to, and the manifest line that would let a plugin reach it. An audience that is a server's address names it; a cloud's audience stands for that cloud's token service.
func audienceEndpoint(audience string, config pluginsdk.RawConfig) (host string, port int, line string) {
	rule := func(host string) (string, int, string) {
		return host, 443, fmt.Sprintf(`"- {host: %s, port: 443}" to permissions.network`, host)
	}
	switch {
	case audience == awsAudience:
		host := awsAudience
		if region := awsRegion(config); region != "" {
			host = "sts." + region + ".amazonaws.com"
		}
		return host, 443, `"- {type: aws}" to permissions.sign_in`
	case strings.HasPrefix(audience, gcpAudiencePrefix), strings.HasPrefix(audience, gcpAudienceURL):
		return rule("sts.googleapis.com")
	}
	if host, ok := azureTokenHosts[audience]; ok {
		return rule(host)
	}
	u, err := url.Parse(audience)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return "", 0, ""
	}
	port = 443
	if text := u.Port(); text != "" {
		if port, err = strconv.Atoi(text); err != nil {
			return "", 0, ""
		}
	}
	host = strings.ToLower(u.Hostname())
	return host, port, fmt.Sprintf(`"- {host: %s, port: %d}" to permissions.network`, host, port)
}

// awsRegion returns the region an AWS configuration names, where the SDK's settings keep it.
func awsRegion(config pluginsdk.RawConfig) string {
	for _, path := range []string{"credentials.region", "region"} {
		if region, ok := pluginsdk.SettingAt(config, path).(string); ok && region != "" && len(region) <= 32 && !strings.ContainsAny(region, "./: ") {
			return region
		}
	}
	return ""
}
