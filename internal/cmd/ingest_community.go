package cmd

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/spf13/viper"
	"golang.org/x/term"

	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/plugin/community/approvals"
	"github.com/marmotdata/marmot/internal/plugin/sandbox"
	"github.com/marmotdata/marmot/internal/plugin/sigstore"
	"github.com/marmotdata/marmot/pkg/config"
)

const (
	apiCommunityApproved   = "/api/v1/plugins/community/approved"
	apiCommunityAllowances = "/api/v1/plugins/community/allowances"
)

// The flags that allow a pipeline's community plugins what their settings name, without a terminal to ask on.
var (
	ingestAllowHosts []string
	ingestAllowPaths []string
	ingestYes        bool
)

// communityPrompt asks the pipeline's owner one question; tests replace it.
var communityPrompt = func(question string) (bool, bool) {
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return false, false
	}
	fmt.Fprintf(os.Stderr, "%s (y/N): ", question)
	answer, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	answer = strings.ToLower(strings.TrimSpace(answer))
	return answer == confirmY || answer == confirmYes, true
}

func (c *apiClient) approvedCommunity(ctx context.Context) ([]approvals.Record, error) {
	req, err := c.newRequest(ctx, http.MethodGet, apiCommunityApproved, nil)
	if err != nil {
		return nil, err
	}
	var records []approvals.Record
	if err := c.do(req, &records); err != nil {
		return nil, fmt.Errorf("reading the approved community plugins: %w", err)
	}
	return records, nil
}

func (c *apiClient) communityAllowances(ctx context.Context, pipeline, id string) (approvals.Allowances, error) {
	query := url.Values{"pipeline": {pipeline}, "plugin_id": {id}}
	req, err := c.newRequest(ctx, http.MethodGet, apiCommunityAllowances+"?"+query.Encode(), nil)
	if err != nil {
		return approvals.Allowances{}, err
	}
	var a approvals.Allowances
	if err := c.do(req, &a); err != nil {
		return a, fmt.Errorf("reading what pipeline %s allows %s: %w", pipeline, id, err)
	}
	return a, nil
}

func (c *apiClient) confirmCommunityAllowances(ctx context.Context, pipeline, id string, change approvals.AllowanceChange) (approvals.Allowances, error) {
	body := struct {
		Pipeline string `json:"pipeline"`
		PluginID string `json:"plugin_id"`
		approvals.AllowanceChange
	}{pipeline, id, change}
	req, err := c.newRequest(ctx, http.MethodPost, apiCommunityAllowances, body)
	if err != nil {
		return approvals.Allowances{}, err
	}
	var a approvals.Allowances
	if err := c.do(req, &a); err != nil {
		return a, fmt.Errorf("saving what pipeline %s allows %s: %w", pipeline, id, err)
	}
	return a, nil
}

// communityServer is what preparing a community plugin's run needs from the Marmot server.
type communityServer interface {
	approvedCommunity(ctx context.Context) ([]approvals.Record, error)
	communityAllowances(ctx context.Context, pipeline, id string) (approvals.Allowances, error)
	confirmCommunityAllowances(ctx context.Context, pipeline, id string, change approvals.AllowanceChange) (approvals.Allowances, error)
}

// communityAllow is what the pipeline's owner allowed on this command line or in the pipeline file.
type communityAllow struct {
	hosts []string
	paths []string
	// all accepts exactly what the pipeline's settings name, for --yes.
	all bool
}

func ingestAllow(cfg plugin.Config) communityAllow {
	a := communityAllow{hosts: append([]string{}, ingestAllowHosts...), paths: append([]string{}, ingestAllowPaths...), all: ingestYes}
	if cfg.Allow != nil {
		a.hosts = append(a.hosts, cfg.Allow.Hosts...)
		a.paths = append(a.paths, cfg.Allow.Paths...)
	}
	return a
}

// covers reports whether the owner allowed need here.
func (a communityAllow) covers(n sandbox.Need) bool {
	if a.all {
		return true
	}
	if n.Kind == sandbox.NeedPath {
		for _, p := range a.paths {
			if normalised, err := approvals.NormalisePath(p); err == nil && normalised == n.Value {
				return true
			}
		}
		return false
	}
	want, err := approvals.NormaliseHost(n.Value)
	if err != nil {
		return false
	}
	for _, h := range a.hosts {
		if normalised, err := approvals.NormaliseHost(h); err == nil && normalised == want {
			return true
		}
	}
	return false
}

// communitySettings are the plugins.community settings this machine runs community plugins with; tests replace it.
var communitySettings = func() (config.CommunityPluginsConfig, error) {
	return config.LoadCommunity(viper.ConfigFileUsed())
}

// communityEnv is how this machine installs, checks and confines community plugins: the plugins.community settings from the command line's config file and MARMOT_PLUGINS_COMMUNITY_* environment variables, named as the server reads them, each unset one taking the same default as on the server.
func communityEnv() (approvals.MaterialiseEnv, error) {
	settings, err := communitySettings()
	if err != nil {
		return approvals.MaterialiseEnv{}, err
	}
	trusted, err := sigstore.TrustedRoot(settings.Sigstore.TrustedRoot)
	if err != nil {
		return approvals.MaterialiseEnv{}, err
	}
	verifier, err := sigstore.NewVerifier(trusted)
	if err != nil {
		return approvals.MaterialiseEnv{}, err
	}
	options, err := approvals.CommunityOptions(settings)
	if err != nil {
		return approvals.MaterialiseEnv{}, err
	}
	maxBinary, err := approvals.MaxBinaryBytes(settings)
	if err != nil {
		return approvals.MaterialiseEnv{}, err
	}
	return approvals.MaterialiseEnv{
		Verifier:       verifier,
		Options:        options,
		CacheDir:       plugin.CacheDir(),
		PlainHTTP:      os.Getenv("MARMOT_PLUGINS_COMMUNITY_PLAIN_HTTP") == "true",
		MaxBinaryBytes: maxBinary,
	}, nil
}

// sandboxStatus is the plugin sandbox on this machine; tests replace it.
var sandboxStatus = plugin.SandboxStatus

// prepareCommunityRun installs exactly the version of community plugin id the server approved, checks it the way the server does and returns a context carrying what the pipeline's owner allowed it. A private endpoint or local path that nobody allowed is asked about once on a terminal and saved; without a terminal it fails, before the plugin starts, saying which flag or pipeline file line allows it.
func prepareCommunityRun(ctx context.Context, server communityServer, registry *plugin.Registry, env func() (approvals.MaterialiseEnv, error), pipeline, id string, rawConfig plugin.RawPluginConfig, allow communityAllow) (context.Context, error) {
	e, err := env()
	if err != nil {
		return ctx, err
	}
	if err := approvals.SandboxReady(sandboxStatus(), e.Options.MinimumLevel); err != nil {
		if strings.Contains(err.Error(), "docker run") {
			return ctx, withExitCode(ExitSandboxUnavailable, err)
		}
		return ctx, withExitCode(ExitSandboxUnavailable, fmt.Errorf("%w; %s", err, sandbox.DockerAdvice))
	}
	records, err := server.approvedCommunity(ctx)
	if err != nil {
		return ctx, err
	}
	var rec *approvals.Record
	for i := range records {
		if records[i].ID == id {
			rec = &records[i]
		}
	}
	if rec == nil {
		return ctx, fmt.Errorf("%s is not an approved community plugin on this Marmot. An administrator approves it with: marmot plugins install %s", id, id)
	}

	if entry, err := registry.Get(id); err != nil || !communityAt(entry, rec.Digest) {
		printStep(fmt.Sprintf("Installing %s %s and checking its signature...", id, rec.Version))
		source, _, err := approvals.Materialise(ctx, e, *rec)
		if err != nil {
			return ctx, err
		}
		registry.Replace(source.Meta(), source)
		installedDigests[id] = rec.Digest
	}

	config := pluginsdk.RawConfig(rawConfig)
	allowed, err := server.communityAllowances(ctx, pipeline, id)
	if err != nil {
		return ctx, err
	}
	allowed = allowed.Within(sandbox.Named(rec.Permissions, config))
	run := allowed.Run()
	needs := sandbox.Needs(ctx, rec.Permissions, config, nil)
	if e.Options.DenyPrivateHosts {
		for _, n := range needs {
			if n.Kind == sandbox.NeedHost {
				return ctx, fmt.Errorf("pipeline %s points community plugin %s at %s, a private, local or loopback endpoint, and plugins.community.allow_private_hosts is false on this machine, so no community plugin may reach one whatever --allow-host, --yes or allow: in the pipeline file say", pipeline, id, n.Value)
			}
		}
	}
	unconfirmed := sandbox.Unconfirmed(needs, run)
	if len(unconfirmed) == 0 {
		return sandbox.WithRun(ctx, run), nil
	}

	var change approvals.AllowanceChange
	var asked []sandbox.Need
	for _, n := range unconfirmed {
		if allow.covers(n) {
			addNeed(&change, n)
		} else {
			asked = append(asked, n)
		}
	}
	if len(asked) > 0 {
		question := fmt.Sprintf("Pipeline %s uses community plugin %s, which needs approval to %s. Allow it?", pipeline, id, describeNeeds(asked))
		yes, interactive := communityPrompt(question)
		if !interactive {
			return ctx, sandbox.ApprovalFor(pipeline, asked[0])
		}
		if !yes {
			return ctx, withExitCode(ExitCancelled, errors.New("cancelled: nothing was allowed"))
		}
		for _, n := range asked {
			addNeed(&change, n)
		}
	}
	saved, err := server.confirmCommunityAllowances(ctx, pipeline, id, change)
	if err != nil {
		return ctx, err
	}
	printSuccess(fmt.Sprintf("Saved what pipeline %s allows %s", pipeline, id))
	return sandbox.WithRun(ctx, saved.Within(sandbox.Named(rec.Permissions, config)).Run()), nil
}

// installedDigests are the digests of the community plugins this command installed, so a second run of the same plugin does not install it again.
var installedDigests = map[string]string{}

func communityAt(entry *plugin.RegistryEntry, digest string) bool {
	_, ok := entry.Source.(*plugin.CommunitySource)
	return ok && installedDigests[entry.Meta.ID] == digest
}

func addNeed(change *approvals.AllowanceChange, n sandbox.Need) {
	if n.Kind == sandbox.NeedPath {
		change.Paths = append(change.Paths, n.Value)
	} else {
		change.Hosts = append(change.Hosts, n.Value)
	}
}

func describeNeeds(needs []sandbox.Need) string {
	parts := make([]string, 0, len(needs))
	for _, n := range needs {
		switch {
		case n.Kind == sandbox.NeedPath && n.Write:
			parts = append(parts, "change "+n.Value)
		case n.Kind == sandbox.NeedPath:
			parts = append(parts, "read "+n.Value)
		default:
			parts = append(parts, "connect to "+n.Value)
		}
	}
	if len(parts) == 1 {
		return parts[0]
	}
	return strings.Join(parts[:len(parts)-1], ", ") + " and " + parts[len(parts)-1]
}
