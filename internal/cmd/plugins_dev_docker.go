package cmd

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	pluginsdk "github.com/marmotdata/plugin-sdk"

	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/plugin/sandbox"
)

// devRequest is what marmot plugins dev --docker hands the CLI in the container on its standard input: the run to make, with the config kept off the command line.
type devRequest struct {
	Pipeline string                 `json:"pipeline"`
	Config   plugin.RawPluginConfig `json:"config"`
	Hosts    []string               `json:"hosts,omitempty"`
	Paths    []string               `json:"paths,omitempty"`
}

// devResponse is what the CLI in the container writes back on its standard output.
type devResponse struct {
	Result *plugin.DiscoveryResult `json:"result,omitempty"`
	Error  string                  `json:"error,omitempty"`
}

// devImage is the Marmot image --docker runs: the one named, or the one of this CLI's version.
func devImage(named string) string {
	if named != "" {
		return named
	}
	if Version == "" || Version == "dev" {
		return "ghcr.io/marmotdata/marmot:latest"
	}
	return "ghcr.io/marmotdata/marmot:" + strings.TrimPrefix(Version, "v")
}

// dockerArgs builds the docker run command line: the built binary and manifest mounted read-only, each allowed path mounted where the config names it, and this machine reachable as host.docker.internal.
func dockerArgs(image, binDir, binaryName string, paths []string, writable bool) []string {
	args := []string{"run", "--rm", "-i", "--add-host", "host.docker.internal:host-gateway",
		"-v", binDir + ":/plugin:ro"}
	mode := ":ro"
	if writable {
		mode = ""
	}
	mounted := map[string]bool{}
	for _, p := range paths {
		dir := p
		if info, err := os.Stat(p); err != nil || !info.IsDir() {
			// A file's directory is mounted, so files an engine keeps beside it, such as a journal, are there too; a path that does not exist yet is created there.
			dir = filepath.Dir(p)
		}
		if mounted[dir] {
			continue
		}
		mounted[dir] = true
		args = append(args, "-v", dir+":"+filepath.ToSlash(dir)+mode)
	}
	return append(args, image, "plugins", "dev", "--emit-result", "--binary", "/plugin/"+binaryName, "--manifest", "/plugin/"+manifestFile)
}

// runDevInDocker runs the Linux build of the plugin in the Marmot image and returns what it discovered. What the CLI in the container prints, including what the sandbox refused, goes to this terminal as it happens.
func runDevInDocker(ctx context.Context, o devOptions, binary string, manifestData []byte, req devRequest, permissions pluginsdk.Permissions) (*plugin.DiscoveryResult, error) {
	binDir := filepath.Dir(binary)
	// The image runs as its own unprivileged user, which has to read the build: the plugin binary and its manifest, which are public anyway once released.
	if err := os.Chmod(binDir, 0o755); err != nil { //nolint:gosec // G302: see above
		return nil, err
	}
	if err := os.WriteFile(filepath.Join(binDir, manifestFile), manifestData, 0o644); err != nil { //nolint:gosec // G306: see above
		return nil, err
	}
	writable := false
	for _, rule := range permissions.Files {
		writable = writable || rule.Writable()
	}
	image := devImage(o.image)
	printStep(fmt.Sprintf("Running it in %s...", image))
	body, err := json.Marshal(req)
	if err != nil {
		return nil, err
	}
	docker := exec.CommandContext(ctx, "docker", dockerArgs(image, binDir, filepath.Base(binary), req.Paths, writable)...) //nolint:gosec // G204: docker with arguments this command built
	docker.Stdin = bytes.NewReader(body)
	var out bytes.Buffer
	docker.Stdout, docker.Stderr = &out, os.Stderr
	runErr := docker.Run()
	var resp devResponse
	if err := json.Unmarshal(out.Bytes(), &resp); err != nil {
		if runErr != nil {
			return nil, fmt.Errorf("running the plugin in %s: %w", image, runErr)
		}
		return nil, fmt.Errorf("the Marmot CLI in %s gave no result: %w", image, err)
	}
	if resp.Error != "" {
		return nil, errors.New(resp.Error)
	}
	if resp.Result == nil {
		return nil, fmt.Errorf("the Marmot CLI in %s gave no result", image)
	}
	return resp.Result, nil
}

// runDevInContainer is the CLI in the container: it runs the built plugin in the sandbox for the run on standard input and writes the result as JSON on standard output. Everything meant for people goes to standard error.
func runDevInContainer(ctx context.Context, o devOptions) error {
	stdout := os.Stdout
	os.Stdout = os.Stderr
	defer func() { os.Stdout = stdout }()
	resp := devInContainer(ctx, os.Stdin, o)
	return json.NewEncoder(stdout).Encode(resp)
}

func devInContainer(ctx context.Context, in io.Reader, o devOptions) devResponse {
	var req devRequest
	if err := json.NewDecoder(io.LimitReader(in, 16<<20)).Decode(&req); err != nil {
		return devResponse{Error: fmt.Sprintf("reading the run: %v", err)}
	}
	if req.Config == nil {
		req.Config = plugin.RawPluginConfig{}
	}
	manifestData, err := os.ReadFile(o.manifest)
	if err != nil {
		return devResponse{Error: err.Error()}
	}
	manifest, err := pluginsdk.ParseManifest(manifestData)
	if err != nil {
		return devResponse{Error: fmt.Sprintf("%s: %v", manifestFile, err)}
	}
	if err := sandboxReadyForDev(); err != nil {
		return devResponse{Error: err.Error()}
	}
	source, _, err := devSource(ctx, o.binary, manifest)
	if err != nil {
		return devResponse{Error: err.Error()}
	}
	run := sandbox.NewRun(req.Pipeline)
	run.AllowedPrivateHosts, run.AllowedPaths = req.Hosts, req.Paths
	result, err := discoverDev(sandbox.WithRun(ctx, run), source, req.Config)
	explainBlocked(os.Stderr, run, err, manifest.Permissions, req.Config)
	if err != nil {
		return devResponse{Error: err.Error()}
	}
	return devResponse{Result: result}
}
