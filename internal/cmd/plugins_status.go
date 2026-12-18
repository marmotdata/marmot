package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/marmotdata/marmot/pkg/config"
)

var pluginsStatusCmd = &cobra.Command{
	Use:   "status <owner/name | owner/repo>",
	Short: "Show why the plugin registry lists a community plugin or not",
	Long: `Show what the plugin registry found when it last checked a community plugin:
whether it is listed, each release's state, and every problem with its code,
what failed and how to fix it. Warnings are shown the same way.

Name the plugin as <owner>/<name>, or name its GitHub repository as
<owner>/<repo> or by its URL. No Marmot server or sign-in is needed.

The exit code is 6 when the newest release has a problem and 5 when the
registry has no record of the plugin yet.`,
	Example: `  marmot plugins status kelp-data/warehouse
  marmot plugins status kelp-data/marmot-plugin-warehouse
  marmot plugins status https://github.com/kelp-data/marmot-plugin-warehouse -o json`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		registry, _ := cmd.Flags().GetString("registry")
		status, err := fetchPluginStatus(cmd.Context(), http.DefaultClient, registryURL(registry), args[0])
		if err != nil {
			return err
		}
		p := getPrinter()
		if p.IsRaw() {
			if err := p.PrintRaw(status.raw); err != nil {
				return err
			}
		} else {
			printPluginStatus(os.Stdout, status)
		}
		if latest := status.latest(); latest != nil && len(latest.Problems) > 0 {
			return withExitCode(ExitInvalid, fmt.Errorf("%s %s has %d problem%s", status.ID, latest.Version, len(latest.Problems), plural(len(latest.Problems), "", "s")))
		}
		return nil
	},
}

// registryURL is the plugin registry to read: the one named, MARMOT_PLUGINS_COMMUNITY_REGISTRY_URL or the public registry.
func registryURL(named string) string {
	for _, u := range []string{named, os.Getenv("MARMOT_PLUGINS_COMMUNITY_REGISTRY_URL"), config.DefaultCommunityRegistryURL} {
		if u != "" {
			return strings.TrimRight(u, "/")
		}
	}
	return config.DefaultCommunityRegistryURL
}

// pluginStatus is a community plugin's status as the registry publishes it.
type pluginStatus struct {
	ID           string          `json:"id"`
	State        string          `json:"state"`
	Checked      string          `json:"checked"`
	Repository   string          `json:"repository"`
	NewPublisher bool            `json:"new_publisher"`
	Reason       string          `json:"reason"`
	Problems     []string        `json:"problems"`
	Releases     []releaseStatus `json:"releases"`
	raw          []byte
}

type releaseStatus struct {
	Version  string            `json:"version"`
	Digest   string            `json:"digest"`
	State    string            `json:"state"`
	Checks   map[string]string `json:"checks"`
	Problems []statusProblem   `json:"problems"`
	Warnings []statusProblem   `json:"warnings"`
	Reason   string            `json:"reason"`
}

type statusProblem struct {
	Code    string `json:"code"`
	Message string `json:"message"`
	Fix     string `json:"fix"`
}

// latest is the newest release the registry checked, which it lists first.
func (s *pluginStatus) latest() *releaseStatus {
	if len(s.Releases) == 0 {
		return nil
	}
	return &s.Releases[0]
}

var (
	statusNamePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,38}/[a-z0-9][a-z0-9-]{1,38}$`)
	githubRepoPattern = regexp.MustCompile(`^(?:https?://)?(?:www\.)?github\.com/([A-Za-z0-9-]+/[A-Za-z0-9._-]+?)(?:\.git)?/?$`)
)

// maxStatusBytes caps one status document.
const maxStatusBytes = 4 << 20

// fetchPluginStatus reads the status of the plugin or repository ref names: first as a plugin, then through the registry's index of repositories.
func fetchPluginStatus(ctx context.Context, client *http.Client, registry, ref string) (*pluginStatus, error) {
	ref = strings.TrimSpace(ref)
	if m := githubRepoPattern.FindStringSubmatch(ref); m != nil {
		ref = m[1]
	}
	ref = strings.ToLower(ref)
	owner, name, ok := strings.Cut(ref, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return nil, usageError("name the plugin as <owner>/<name>, or its repository as <owner>/<repo> or https://github.com/<owner>/<repo>")
	}
	if statusNamePattern.MatchString(ref) {
		data, err := getStatusDocument(ctx, client, registry+"/status/"+url.PathEscape(owner)+"/"+url.PathEscape(name)+".json")
		if err == nil {
			return decodeStatus(data)
		}
		if !errors.Is(err, errStatusNotFound) {
			return nil, err
		}
	}
	data, err := getStatusDocument(ctx, client, registry+"/status/repositories.json")
	if err != nil && !errors.Is(err, errStatusNotFound) {
		return nil, err
	}
	var repositories map[string]string
	if err == nil {
		if err := json.Unmarshal(data, &repositories); err != nil {
			return nil, fmt.Errorf("reading the registry's index of repositories: %w", err)
		}
	}
	id, found := repositories[ref]
	if !found {
		return nil, withExitCode(ExitNotFound, fmt.Errorf("the plugin registry at %s has no record of %s yet. It checks repositories with the marmot-plugin topic every 30 minutes, once a release tagged v<version> has been published; check the topic is set and the release workflow passed", registry, ref))
	}
	idOwner, idName, _ := strings.Cut(id, "/")
	data, err = getStatusDocument(ctx, client, registry+"/status/"+url.PathEscape(idOwner)+"/"+url.PathEscape(idName)+".json")
	if err != nil {
		return nil, err
	}
	return decodeStatus(data)
}

var errStatusNotFound = errors.New("not found")

func getStatusDocument(ctx context.Context, client *http.Client, target string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", target, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusNotFound {
		return nil, errStatusNotFound
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("reading %s: the registry answered %s", target, resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxStatusBytes+1))
	if err != nil {
		return nil, fmt.Errorf("reading %s: %w", target, err)
	}
	if len(data) > maxStatusBytes {
		return nil, fmt.Errorf("reading %s: the answer is larger than %d bytes", target, maxStatusBytes)
	}
	return data, nil
}

func decodeStatus(data []byte) (*pluginStatus, error) {
	var s pluginStatus
	if err := json.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("reading the plugin's status: %w", err)
	}
	s.raw = data
	return &s, nil
}

// printPluginStatus writes a status for people: the plugin's state, then each release with its problems and warnings on one line each.
func printPluginStatus(w io.Writer, s *pluginStatus) {
	fmt.Fprintf(w, "%s  %s\n", s.ID, s.State)
	if s.Repository != "" {
		fmt.Fprintf(w, "  repository   %s\n", s.Repository)
	}
	if s.Checked != "" {
		fmt.Fprintf(w, "  checked      %s\n", s.Checked)
	}
	if s.NewPublisher {
		fmt.Fprintln(w, "  publisher    new: its first plugin was listed less than 30 days ago")
	}
	if s.Reason != "" {
		fmt.Fprintf(w, "  reason       %s\n", s.Reason)
	}
	if len(s.Releases) == 0 {
		fmt.Fprintln(w, "No release has been checked yet.")
		return
	}
	for _, r := range s.Releases {
		fmt.Fprintf(w, "\n%s  %s\n", r.Version, r.State)
		for _, name := range []string{"manifest", "signature", "permissions"} {
			if result, ok := r.Checks[name]; ok {
				fmt.Fprintf(w, "  %-12s %s\n", name, result)
			}
		}
		if r.Reason != "" {
			fmt.Fprintf(w, "  reason       %s\n", r.Reason)
		}
		for _, p := range r.Problems {
			fmt.Fprintf(w, "FAIL %s: %s %s\n", p.Code, p.Message, p.Fix)
		}
		for _, p := range r.Warnings {
			fmt.Fprintf(w, "WARN %s: %s %s\n", p.Code, p.Message, p.Fix)
		}
	}
}

func init() {
	pluginsStatusCmd.Flags().String("registry", "", "the plugin registry to read, by default MARMOT_PLUGINS_COMMUNITY_REGISTRY_URL or "+config.DefaultCommunityRegistryURL)
	pluginsCmd.AddCommand(pluginsStatusCmd)
}
