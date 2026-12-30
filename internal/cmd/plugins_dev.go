package cmd

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strings"
	"syscall"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/spf13/cobra"
	"sigs.k8s.io/yaml"

	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/plugin/community/approvals"
	"github.com/marmotdata/marmot/internal/plugin/sandbox"
	"github.com/marmotdata/marmot/pkg/config"
)

const manifestFile = "marmot-plugin.yaml"

var pluginsDevCmd = &cobra.Command{
	Use:   "dev",
	Short: "Build the community plugin in this folder and run it in the sandbox, again after every change",
	Long: `Build the community plugin in this folder and run it the way Marmot runs an
installed community plugin: in the sandbox, with only the network, files and
capabilities its marmot-plugin.yaml declares.

The folder holds marmot-plugin.yaml and the plugin's main package. The plugin is
built with go build (CGO_ENABLED=0 unless it is set), checked against
marmot-plugin.yaml, then asked to validate its config and discover. Its config
comes from the run for this plugin in the pipeline file -c names, in the format
marmot ingest reads; without -c it gets an empty config.

With --dry-run it prints what it discovered and sends nothing. Without it the
result goes to the Marmot this CLI is signed in to, as the pipeline <name>-dev
(or the pipeline file's name), which needs ingestion:manage. The plugin does not
need to be installed or approved on that Marmot: the assets are your pipeline's.

A connection or file the sandbox refused is printed with the exact line to add
to marmot-plugin.yaml. A private endpoint or local path the config names is
allowed as on marmot ingest: asked once on a terminal, or --allow-host,
--allow-path, --yes or the pipeline file's allow:. Nothing is saved.

It then watches the folder and the pipeline file, and builds and runs again on
every change until interrupted. --once runs once and exits.

--docker builds for Linux here and runs the plugin in the official Marmot image,
for machines with no sandbox of their own, such as Windows, where it is the
default. In the container localhost is the container itself: reach this machine
as host.docker.internal.`,
	Example: `  marmot plugins dev --dry-run
  marmot plugins dev -c pipeline.yaml
  marmot plugins dev -c pipeline.yaml --allow-path /data/kelp.duckdb --once
  marmot plugins dev -c pipeline.yaml --docker --dry-run`,
	Args: cobra.NoArgs,
	RunE: runPluginsDev,
}

// devOptions are the flags of marmot plugins dev.
type devOptions struct {
	dir        string
	configFile string
	dryRun     bool
	once       bool
	docker     bool
	image      string
	binary     string
	manifest   string
	emit       bool
	allow      communityAllow
}

func devOptionsFrom(cmd *cobra.Command) devOptions {
	f := cmd.Flags()
	var o devOptions
	o.dir, _ = f.GetString("dir")
	o.configFile, _ = f.GetString("config")
	o.dryRun, _ = f.GetBool("dry-run")
	o.once, _ = f.GetBool("once")
	o.docker, _ = f.GetBool("docker")
	o.image, _ = f.GetString("image")
	o.binary, _ = f.GetString("binary")
	o.manifest, _ = f.GetString("manifest")
	o.emit, _ = f.GetBool("emit-result")
	o.allow.hosts, _ = f.GetStringArray("allow-host")
	o.allow.paths, _ = f.GetStringArray("allow-path")
	o.allow.all, _ = f.GetBool("yes")
	if runtime.GOOS == "windows" && !f.Changed("docker") {
		o.docker = true
	}
	return o
}

func runPluginsDev(cmd *cobra.Command, _ []string) error {
	o := devOptionsFrom(cmd)
	if o.emit {
		return runDevInContainer(cmd.Context(), o)
	}
	dir, err := filepath.Abs(o.dir)
	if err != nil {
		return err
	}
	o.dir = dir
	if _, err := os.Stat(filepath.Join(dir, manifestFile)); err != nil {
		return usageError("%s has no %s: run marmot plugins dev in the folder of a community plugin, such as one made from the plugin template", dir, manifestFile)
	}
	if o.docker {
		if _, err := exec.LookPath("docker"); err != nil {
			return fmt.Errorf("--docker needs Docker, and docker is not on the PATH: %w", err)
		}
	} else {
		if err := sandboxReadyForDev(); err != nil {
			return err
		}
		printLimitsNote(os.Stdout, sandboxStatus())
	}
	var client *apiClient
	if !o.dryRun {
		token, isSAToken := getAuthToken()
		if client, err = newAPIClient(getHost(), token, isSAToken); err != nil {
			return err
		}
	}

	ctx, stop := signal.NotifyContext(cmd.Context(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	scratch, err := os.MkdirTemp("", "marmot-plugin-dev-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(scratch)

	for {
		err := devIteration(ctx, o, client, scratch)
		if o.once {
			return err
		}
		if err != nil && ctx.Err() == nil {
			printError(err.Error())
		}
		fmt.Println("\nWatching for changes. Press Ctrl+C to stop.")
		if err := waitForChange(ctx, o.dir, o.configFile, 500*time.Millisecond); err != nil {
			return nil //nolint:nilerr // interrupted: stopping is the normal way out of the loop
		}
		fmt.Println("\nChange found, building again.")
	}
}

// devIteration builds the plugin once, runs it and reports what it did.
func devIteration(ctx context.Context, o devOptions, client *apiClient, scratch string) error {
	manifestData, err := os.ReadFile(filepath.Join(o.dir, manifestFile))
	if err != nil {
		return err
	}
	manifest, err := pluginsdk.ParseManifest(manifestData)
	if err != nil {
		return fmt.Errorf("%s: %w", manifestFile, err)
	}
	pipeline, rawConfig, fileAllow, err := devPipeline(o.configFile, manifest.Name)
	if err != nil {
		return err
	}
	allow := o.allow
	allow.hosts = append(allow.hosts, fileAllow.Hosts...)
	allow.paths = append(allow.paths, fileAllow.Paths...)
	for _, line := range unreadPathSettings(manifest.Permissions, rawConfig) {
		printWarning(line)
	}

	goos, goarch := runtime.GOOS, runtime.GOARCH
	if o.docker {
		goos = "linux"
	}
	printStep(fmt.Sprintf("Building %s for %s/%s...", manifest.Name, goos, goarch))
	binary := filepath.Join(scratch, "marmot-plugin-"+manifest.Name)
	if err := buildPlugin(ctx, o.dir, binary, goos, goarch); err != nil {
		return err
	}

	run, err := devRun(ctx, pipeline, manifest.Permissions, rawConfig, allow)
	if err != nil {
		return err
	}

	var result *plugin.DiscoveryResult
	if o.docker {
		result, err = runDevInDocker(ctx, o, binary, manifestData, devRequest{Pipeline: pipeline, Config: rawConfig, Hosts: run.AllowedPrivateHosts, Paths: run.AllowedPaths}, manifest.Permissions)
		if err != nil {
			return err
		}
		if o.dryRun {
			return printDevResult(result)
		}
		meta := pluginsdk.Meta{ID: manifest.Name, Name: manifest.DisplayName}
		return ingestSource(ctx, client, &Summary{}, pipeline, manifest.Name, meta, resultSource{result}, rawConfig)
	}

	source, meta, err := devSource(ctx, binary, manifest)
	if err != nil {
		return err
	}
	ctx = sandbox.WithRun(ctx, run)
	if o.dryRun {
		result, err = discoverDev(ctx, source, rawConfig)
		explainBlocked(os.Stdout, run, err, manifest.Permissions, rawConfig)
		if err != nil {
			return err
		}
		return printDevResult(result)
	}
	summary := &Summary{}
	err = ingestSource(ctx, client, summary, pipeline, manifest.Name, meta, source, rawConfig)
	explainBlocked(os.Stdout, run, err, manifest.Permissions, rawConfig)
	if err == nil {
		printSummary(summary)
	}
	return err
}

// sandboxReadyForDev refuses to run the plugin on a machine whose sandbox is not ready, naming the way that works.
func sandboxReadyForDev() error {
	if err := approvals.SandboxReady(sandboxStatus(), sandbox.LevelRestricted); err != nil {
		return withExitCode(ExitSandboxUnavailable, fmt.Errorf("%w. Run it in the Marmot container instead: marmot plugins dev --docker", err))
	}
	return nil
}

// printLimitsNote says once, before the first run, that the plugin's limits are best-effort on this machine and why, when they are.
func printLimitsNote(w io.Writer, status sandbox.Status) {
	if note := status.LimitsNote(); note != "" {
		fmt.Fprintf(w, "  %s\n", note)
	}
}

// devPipeline reads the run for the plugin called name from a pipeline file: its pipeline name, its config and what the file allows. With no file the pipeline is <name>-dev and the config is empty.
func devPipeline(path, name string) (string, plugin.RawPluginConfig, plugin.Allow, error) {
	if path == "" {
		return name + "-dev", plugin.RawPluginConfig{}, plugin.Allow{}, nil
	}
	data, err := os.ReadFile(path) //nolint:gosec // G304: the pipeline file the person running the command names
	if err != nil {
		return "", nil, plugin.Allow{}, fmt.Errorf("reading the pipeline file: %w", err)
	}
	var cfg plugin.Config
	if err := yaml.Unmarshal(data, &cfg); err != nil {
		return "", nil, plugin.Allow{}, fmt.Errorf("parsing the pipeline file: %w", err)
	}
	if err := expandRunsEnv(cfg.Runs); err != nil {
		return "", nil, plugin.Allow{}, fmt.Errorf("expanding the pipeline file: %w", err)
	}
	pipeline := cfg.Name
	if pipeline == "" {
		pipeline = name + "-dev"
	}
	var allow plugin.Allow
	if cfg.Allow != nil {
		allow = *cfg.Allow
	}
	var sources []string
	for _, run := range cfg.Runs {
		for source, config := range run {
			if source == name || strings.HasSuffix(source, "/"+name) {
				if config == nil {
					config = plugin.RawPluginConfig{}
				}
				return pipeline, config, allow, nil
			}
			sources = append(sources, source)
		}
	}
	return "", nil, plugin.Allow{}, fmt.Errorf("the pipeline file %s has no run for %s (it has %s); add one under runs, keyed %s", path, name, orNone(sources), name)
}

func orNone(list []string) string {
	if len(list) == 0 {
		return "none"
	}
	return strings.Join(list, ", ")
}

// buildPlugin builds the main package in dir into binary for goos/goarch, without cgo unless CGO_ENABLED says otherwise.
func buildPlugin(ctx context.Context, dir, binary, goos, goarch string) error {
	build := exec.CommandContext(ctx, "go", "build", "-trimpath", "-o", binary, ".") //nolint:gosec // G204: the go toolchain on the author's machine, with a path this command chose
	build.Dir = dir
	build.Env = append(os.Environ(), "GOOS="+goos, "GOARCH="+goarch)
	if os.Getenv("CGO_ENABLED") == "" {
		build.Env = append(build.Env, "CGO_ENABLED=0")
	}
	var out bytes.Buffer
	build.Stdout, build.Stderr = &out, &out
	if err := build.Run(); err != nil {
		if errors.Is(err, exec.ErrNotFound) {
			return errors.New("building the plugin needs Go, and go is not on the PATH")
		}
		return fmt.Errorf("go build failed:\n%s", strings.TrimSpace(out.String()))
	}
	return nil
}

// devRun returns the run the plugin is held to: the private endpoints and local paths its config names that the author allowed, on the command line, in the pipeline file or when asked. Nothing is saved.
func devRun(ctx context.Context, pipeline string, permissions pluginsdk.Permissions, config plugin.RawPluginConfig, allow communityAllow) (*sandbox.Run, error) {
	run := sandbox.NewRun(pipeline)
	needs := sandbox.Needs(ctx, permissions, pluginsdk.RawConfig(config), nil)
	var asked []sandbox.Need
	for _, n := range needs {
		if allow.covers(n) {
			allowNeed(run, n)
		} else {
			asked = append(asked, n)
		}
	}
	if len(asked) == 0 {
		return run, nil
	}
	yes, interactive := communityPrompt(fmt.Sprintf("The plugin's config needs approval to %s. Allow it for this session?", describeNeeds(asked)))
	if !interactive {
		return nil, devApprovalError(asked[0])
	}
	if !yes {
		return nil, withExitCode(ExitCancelled, errors.New("cancelled: nothing was allowed"))
	}
	for _, n := range asked {
		allowNeed(run, n)
	}
	return run, nil
}

func allowNeed(run *sandbox.Run, n sandbox.Need) {
	if n.Kind == sandbox.NeedPath {
		run.AllowedPaths = append(run.AllowedPaths, n.Value)
	} else {
		run.AllowedPrivateHosts = append(run.AllowedPrivateHosts, n.Value)
	}
}

// devApprovalError says how to allow need without a terminal to ask on.
func devApprovalError(n sandbox.Need) error {
	if n.Kind == sandbox.NeedPath {
		return withExitCode(ExitConfirmationRequired, fmt.Errorf(`the plugin's config needs approval to open %s: run again with "--allow-path %s", or add "allow: {paths: [%q]}" to the pipeline file`, n.Value, n.Value, n.Value))
	}
	return withExitCode(ExitConfirmationRequired, fmt.Errorf(`the plugin's config needs approval to connect to %s, which is on a private or local network: run again with "--allow-host %s", or add "allow: {hosts: [%q]}" to the pipeline file`, n.Value, n.Value, n.Value))
}

// devOptionsForSandbox are the options an author's plugin runs with: the built-in limits, private endpoints allowed once confirmed, and the manifest's permissions.
func devOptionsForSandbox(permissions pluginsdk.Permissions) (plugin.CommunityOptions, error) {
	opts, err := approvals.CommunityOptions(config.CommunityPluginsConfig{AllowPrivateHosts: true})
	if err != nil {
		return opts, err
	}
	opts.Permissions = permissions
	return opts, nil
}

// devSource starts the built binary in the sandbox with no network to read its metadata, checks it against marmot-plugin.yaml and returns it as a community source held to the manifest's permissions.
func devSource(ctx context.Context, path string, manifest *pluginsdk.Manifest) (*plugin.CommunitySource, pluginsdk.Meta, error) {
	data, err := os.ReadFile(path) //nolint:gosec // G304: the binary this command just built
	if err != nil {
		return nil, pluginsdk.Meta{}, err
	}
	sum := sha256.Sum256(data)
	binary := plugin.Binary{Path: path, SHA256: sum[:]}
	opts, err := devOptionsForSandbox(manifest.Permissions)
	if err != nil {
		return nil, pluginsdk.Meta{}, err
	}
	meta, err := plugin.ReadCommunityMeta(ctx, binary, opts)
	if err != nil {
		return nil, pluginsdk.Meta{}, fmt.Errorf("starting the plugin in the sandbox: %w", err)
	}
	if err := checkDevMeta(meta, manifest); err != nil {
		return nil, pluginsdk.Meta{}, err
	}
	meta.ID = devNamespace(filepath.Dir(path)) + "/" + manifest.Name
	return plugin.NewCommunitySource(binary, meta, opts), meta, nil
}

// checkDevMeta refuses a binary that does not serve the marmot-plugin.yaml beside it, as Marmot refuses one whose permissions differ from its image's.
func checkDevMeta(meta pluginsdk.Meta, manifest *pluginsdk.Manifest) error {
	if meta.ID != manifest.Name {
		return fmt.Errorf("the plugin says its ID is %q, but %s names it %q. Embed %s with go:embed and pass it to pluginsdk.Serve as Manifest, which sets the ID from it", meta.ID, manifestFile, manifest.Name, manifestFile)
	}
	if meta.Permissions == nil || !meta.Permissions.Equal(manifest.Permissions) {
		return fmt.Errorf("the plugin declares other permissions than %s in this folder. Embed this %s with go:embed and pass it to pluginsdk.Serve as Manifest", manifestFile, manifestFile)
	}
	return nil
}

// devNamespace is the owner part of the plugin's ID: the GitHub owner of the folder's origin remote, or local.
func devNamespace(dir string) string {
	out, err := exec.Command("git", "-C", dir, "remote", "get-url", "origin").Output() //nolint:gosec // G204: git with fixed arguments
	if err != nil {
		return "local"
	}
	if owner := githubOwner(strings.TrimSpace(string(out))); owner != "" {
		return owner
	}
	return "local"
}

var githubRemotePattern = regexp.MustCompile(`github\.com[:/]([A-Za-z0-9-]+)/`)

// githubOwner reads the owner from a GitHub remote URL, in lower case, or returns "".
func githubOwner(remote string) string {
	m := githubRemotePattern.FindStringSubmatch(remote)
	if m == nil {
		return ""
	}
	return strings.ToLower(m[1])
}

// discoverDev validates the config and discovers, as a run does.
func discoverDev(ctx context.Context, source plugin.Source, config plugin.RawPluginConfig) (*plugin.DiscoveryResult, error) {
	printStep("Validating the config...")
	if _, err := plugin.ValidateConfig(ctx, source, config); err != nil {
		return nil, fmt.Errorf("config validation failed: %w", err)
	}
	printStep("Discovering...")
	result, err := source.Discover(pluginsdk.AcceptNotRead(ctx), config)
	if err != nil {
		return nil, fmt.Errorf("discovery failed: %w", err)
	}
	plugin.FilterDiscoveryResult(result, config)
	return result, nil
}

// printDevResult prints what a dry run discovered: counts and one line per asset, or the whole result as JSON with -o json.
func printDevResult(result *plugin.DiscoveryResult) error {
	p := getPrinter()
	if p.IsRaw() {
		return p.PrintJSON(result)
	}
	writeDevResult(os.Stdout, result)
	return nil
}

func writeDevResult(w io.Writer, result *plugin.DiscoveryResult) {
	assets := plugin.Catalogued(result)
	counts := []string{fmt.Sprintf("%d asset%s", len(assets), plural(len(assets), "", "s"))}
	for _, c := range []struct {
		n    int
		what string
	}{
		{len(result.Lineage), "lineage edges"}, {len(result.Documentation), "documentation pages"}, {len(result.Statistics), "statistics"},
		{len(result.RunHistory), "run histories"}, {len(result.GlossaryTerms), "glossary terms"}, {len(result.ZoneBindings), "zone bindings"},
	} {
		if c.n > 0 {
			counts = append(counts, fmt.Sprintf("%d %s", c.n, c.what))
		}
	}
	fmt.Fprintf(w, "\nDiscovered %s. Nothing was sent (--dry-run).\n", strings.Join(counts, ", "))
	for _, part := range result.NotRead {
		fmt.Fprintf(w, "Not read: %s\n", part.Reason)
	}
	if len(assets) == 0 {
		return
	}
	fmt.Fprintln(w)
	rows := make([][3]string, 0, len(assets))
	for _, a := range assets {
		name := ""
		if a.Name != nil {
			name = *a.Name
		}
		mrn := ""
		if a.MRN != nil {
			mrn = *a.MRN
		}
		rows = append(rows, [3]string{a.Type, name, mrn})
	}
	widths := [2]int{len("TYPE"), len("NAME")}
	for _, r := range rows {
		widths[0] = max(widths[0], len(r[0]))
		widths[1] = max(widths[1], len(r[1]))
	}
	fmt.Fprintf(w, "%-*s  %-*s  %s\n", widths[0], "TYPE", widths[1], "NAME", "MRN")
	for _, r := range rows {
		fmt.Fprintf(w, "%-*s  %-*s  %s\n", widths[0], r[0], widths[1], r[1], r[2])
	}
}

// explainBlocked prints each connection, lookup or file the sandbox refused during the run, with the line of marmot-plugin.yaml that would allow it.
func explainBlocked(w io.Writer, run *sandbox.Run, runErr error, permissions pluginsdk.Permissions, config plugin.RawPluginConfig) {
	seen := map[string]bool{}
	for _, e := range run.Events() {
		if e.Allowed || e.Reason == "" || seen[e.Kind+e.Target] {
			continue
		}
		seen[e.Kind+e.Target] = true
		writeBlocked(w, blockedEvent(e, config))
	}
	if runErr != nil {
		if b, ok := blockedPath(runErr.Error(), permissions, config); ok {
			writeBlocked(w, b)
		}
	}
}

// blocked is one refusal, explained for the plugin's author.
type blocked struct {
	what    string
	section string
	line    string
	detail  string
}

func writeBlocked(w io.Writer, b blocked) {
	fmt.Fprintf(w, "\nBlocked: %s\n", b.what)
	if b.line != "" {
		fmt.Fprintf(w, "  Add under permissions.%s in %s:\n    %s\n", b.section, manifestFile, b.line)
	}
	if b.detail != "" {
		fmt.Fprintf(w, "  %s\n", b.detail)
	}
}

var suggestedLinePattern = regexp.MustCompile(`"(- \{[^"]+\})"`)

// blockedEvent explains one refused event. A connection whose address the config holds is given the from_config line with the real setting.
func blockedEvent(e sandbox.Event, config plugin.RawPluginConfig) blocked {
	switch e.Kind {
	case sandbox.EventDial:
		b := blocked{what: "connection to " + e.Target, section: "network"}
		if !strings.Contains(e.Reason, "under permissions.network") {
			b.detail = e.Reason
			return b
		}
		host, port, ok := splitTarget(e.Target)
		if !ok {
			b.detail = e.Reason
			return b
		}
		if key := settingHolding(config, host); key != "" {
			b.line = fmt.Sprintf("- {from_config: %s, port: %s}", key, port)
		} else {
			b.line = fmt.Sprintf("- {host: %s, port: %s}", host, port)
		}
		return b
	case sandbox.EventDialUnix:
		b := blocked{what: "connection to the Unix socket " + e.Target, section: "network"}
		if key := settingHolding(config, e.Target); key != "" && strings.Contains(e.Reason, "under permissions.network") {
			b.line = fmt.Sprintf("- {from_config: %s}", key)
		} else {
			b.detail = e.Reason
		}
		return b
	case sandbox.EventLookup:
		b := blocked{what: "name lookup " + e.Target, section: "network"}
		if m := suggestedLinePattern.FindStringSubmatch(e.Reason); m != nil {
			b.line = m[1]
		} else {
			b.detail = e.Reason
		}
		return b
	default:
		return blocked{what: e.Kind + " " + e.Target, detail: e.Reason}
	}
}

// splitTarget splits host:port, with an IPv6 address in brackets.
func splitTarget(target string) (string, string, bool) {
	i := strings.LastIndex(target, ":")
	if i <= 0 {
		return "", "", false
	}
	return strings.Trim(target[:i], "[]"), target[i+1:], true
}

// settingHolding returns the dotted name of the config setting whose text holds value, as a URL host, host:port or the value itself, or "".
func settingHolding(config plugin.RawPluginConfig, value string) string {
	value = strings.ToLower(value)
	var found []string
	for key, text := range flattenSettings(config) {
		lower := strings.ToLower(text)
		if lower == value || strings.Contains(lower, "//"+value) || strings.HasPrefix(lower, value+":") || strings.Contains(lower, "@"+value) || lower == "unix:"+value {
			found = append(found, key)
		}
	}
	if len(found) == 0 {
		return ""
	}
	sort.Strings(found)
	return found[0]
}

// flattenSettings returns every text setting of config by its dotted name.
func flattenSettings(config map[string]any) map[string]string {
	out := map[string]string{}
	var walk func(prefix string, m map[string]any)
	walk = func(prefix string, m map[string]any) {
		for k, v := range m {
			switch typed := v.(type) {
			case string:
				out[prefix+k] = typed
			case map[string]any:
				walk(prefix+k+".", typed)
			case plugin.RawPluginConfig:
				walk(prefix+k+".", typed)
			}
		}
	}
	walk("", config)
	return out
}

// deniedPathPatterns find the path in an error about a file the sandbox kept the plugin from opening: refused, or missing from the plugin's view of the filesystem although it is on this machine.
var deniedPathPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?:open|openat|stat|lstat|mkdir|create|remove|rename|unlinkat|mkdirat) (/[^\s:"]+): (permission denied|operation not permitted|no such file or directory)`),
	regexp.MustCompile(`"(/[^"]+)"[^"]{0,40}?([Pp]ermission denied|[Nn]o such file or directory)`),
}

// blockedPath explains a run that failed opening a local file: the setting that names it and the files line that would allow it.
func blockedPath(text string, permissions pluginsdk.Permissions, config plugin.RawPluginConfig) (blocked, bool) {
	var path string
	for _, p := range deniedPathPatterns {
		m := p.FindStringSubmatch(text)
		if m == nil {
			continue
		}
		candidate := filepath.Clean(m[1])
		if strings.Contains(strings.ToLower(m[2]), "no such file") {
			// Missing for the plugin is only the sandbox's doing when the directory is there on this machine.
			if _, err := os.Stat(filepath.Dir(candidate)); err != nil { //nolint:gosec // G703: only whether a directory the plugin named exists is read, never its contents
				continue
			}
		}
		path = candidate
		break
	}
	if path == "" {
		return blocked{}, false
	}
	b := blocked{what: "opening " + path, section: "files"}
	key, named := "", ""
	for k, v := range flattenSettings(config) {
		v = strings.TrimPrefix(v, "file://")
		if !filepath.IsAbs(v) {
			continue
		}
		v = filepath.Clean(v)
		if path == v || strings.HasPrefix(path, v+string(filepath.Separator)) || filepath.Dir(path) == filepath.Dir(v) {
			if key == "" || k < key {
				key, named = k, v
			}
		}
	}
	if key == "" {
		b.detail = fmt.Sprintf("No setting names %s, and a sandboxed plugin opens only the paths its settings name. Add a setting that holds the path, and \"- {from_config: <setting>, access: read}\" under permissions.files in %s.", path, manifestFile)
		return b, true
	}
	// A file opened beside the one the setting names, such as a journal, needs read_write.
	access := pluginsdk.FileAccessRead
	if path != named && !strings.HasPrefix(path, named+string(filepath.Separator)) {
		access = pluginsdk.FileAccessReadWrite
	}
	for _, rule := range permissions.Files {
		if rule.FromConfig == key {
			if rule.Writable() || access == pluginsdk.FileAccessRead {
				// The rule already allows it; the refusal came from somewhere else.
				return blocked{}, false
			}
			b.what = "changing " + path
			b.line = fmt.Sprintf("- {from_config: %s, access: read_write}", key)
			b.detail = fmt.Sprintf("It replaces the rule for %s, which allows reading only: the plugin writes beside %s.", key, named)
			return b, true
		}
	}
	b.line = fmt.Sprintf("- {from_config: %s, access: %s}", key, access)
	return b, true
}

// unreadPathSettings warns about settings that name an existing local path no files rule reads, before the plugin runs into the sandbox.
func unreadPathSettings(permissions pluginsdk.Permissions, config plugin.RawPluginConfig) []string {
	read := map[string]bool{}
	for _, rule := range permissions.Files {
		read[rule.FromConfig] = true
	}
	var lines []string
	for key, value := range flattenSettings(config) {
		value = strings.TrimPrefix(value, "file://")
		if read[key] || !filepath.IsAbs(value) {
			continue
		}
		if _, err := os.Stat(value); err != nil {
			continue
		}
		lines = append(lines, fmt.Sprintf("The setting %s names %s, which the sandbox will not let the plugin open: add \"- {from_config: %s, access: read}\" under permissions.files in %s if it reads it", key, value, key, manifestFile))
	}
	sort.Strings(lines)
	return lines
}

// waitForChange returns when a Go file, go.mod, go.sum or marmot-plugin.yaml in dir, or the pipeline file, changes, or with an error when ctx ends.
func waitForChange(ctx context.Context, dir, pipelineFile string, every time.Duration) error {
	before := fingerprint(dir, pipelineFile)
	ticker := time.NewTicker(every)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-ticker.C:
			if now := fingerprint(dir, pipelineFile); now != before {
				// Editors write in several steps; the build waits for the last of them.
				time.Sleep(every / 2)
				return nil
			}
		}
	}
}

// fingerprint summarises the files a change to which means building again.
func fingerprint(dir, pipelineFile string) string {
	h := sha256.New()
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil //nolint:nilerr // a file that vanished while walking is a change the next walk sees
		}
		name := d.Name()
		if d.IsDir() {
			if path != dir && (strings.HasPrefix(name, ".") || name == "vendor" || name == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if strings.HasSuffix(name, ".go") || name == "go.mod" || name == "go.sum" || name == manifestFile {
			writeStat(h, path)
		}
		return nil
	})
	if pipelineFile != "" {
		writeStat(h, pipelineFile)
	}
	return fmt.Sprintf("%x", h.Sum(nil))
}

func writeStat(w io.Writer, path string) {
	info, err := os.Stat(path)
	if err != nil {
		fmt.Fprintf(w, "%s missing\n", path)
		return
	}
	fmt.Fprintf(w, "%s %d %d\n", path, info.Size(), info.ModTime().UnixNano())
}

// resultSource hands over a result discovered elsewhere, in the container, so it is sent to Marmot like any run's.
type resultSource struct {
	result *plugin.DiscoveryResult
}

func (s resultSource) Validate(config plugin.RawPluginConfig) (plugin.RawPluginConfig, error) {
	return config, nil
}

func (s resultSource) Discover(context.Context, plugin.RawPluginConfig) (*plugin.DiscoveryResult, error) {
	return s.result, nil
}

func init() {
	f := pluginsDevCmd.Flags()
	f.StringP("config", "c", "", "pipeline file, as marmot ingest reads it; the run for this plugin supplies its config")
	f.Bool("dry-run", false, "print what the plugin discovers and send nothing to Marmot")
	f.Bool("once", false, "run once and exit instead of watching for changes")
	f.Bool("docker", false, "build for Linux and run the plugin in the official Marmot image (the default on Windows)")
	f.String("image", "", "the Marmot image --docker runs, by default the one of this CLI's version")
	f.StringArray("allow-host", nil, "allow the plugin to connect to this private endpoint its config names, as host:port or unix:/path; repeat for more")
	f.StringArray("allow-path", nil, "allow the plugin to open this local path its config names; repeat for more")
	f.BoolP("yes", "y", false, "allow every private endpoint and local path the plugin's config names, without being asked")
	f.String("dir", ".", "the plugin's folder")
	f.String("binary", "", "run this built plugin instead of building one")
	f.String("manifest", "", "the marmot-plugin.yaml of --binary")
	f.Bool("emit-result", false, "read the run from stdin and write the result as JSON, for --docker")
	for _, hidden := range []string{"binary", "manifest", "emit-result"} {
		_ = f.MarkHidden(hidden)
	}
	pluginsCmd.AddCommand(pluginsDevCmd)
}
