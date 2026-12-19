package cmd

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/marmotdata/marmot/internal/plugin/community/check"
	"github.com/marmotdata/marmot/internal/plugin/sigstore"
	"github.com/marmotdata/marmot/internal/safetext"
)

var pluginsCheckReleaseCmd = &cobra.Command{
	Use:   "check-release <image> --repo <owner>/<repo>",
	Short: "Check a released community plugin image the way the plugin registry and Marmot will",
	Long: `Check a released community plugin image the way the plugin registry and Marmot
will, without a server and without running anything it contains:

  - manifest: the image carries a valid marmot-plugin.yaml and its version
  - signature: it is signed keyless with cosign v3 by a GitHub Actions workflow
    of --repo, while building the tag v<version>
  - permissions: each platform's binary is within the size limit and embeds
    the same marmot-plugin.yaml, so the permissions shown are the ones it declares

Every problem has a stable code, what failed and how to fix it. Names that look
like a built-in plugin or contain "official", "verified" or "Marmot" are
warnings, never failures. --json prints the whole report as JSON. The exit
code is 6 when a check fails.`,
	Example: `  marmot plugins check-release ghcr.io/kelp-data/marmot-plugin-warehouse:v0.2.0 --repo kelp-data/marmot-plugin-warehouse
  marmot plugins check-release ghcr.io/kelp-data/marmot-plugin-warehouse:v0.2.0 --repo kelp-data/marmot-plugin-warehouse --manifest marmot-plugin.yaml --json`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return runPluginsCheckImage(cmd, args[0])
	},
}

// runPluginsCheckImage checks one released image and prints the report.
func runPluginsCheckImage(cmd *cobra.Command, ref string) error {
	flags := cmd.Flags()
	repo, _ := flags.GetString("repo")
	if repo == "" {
		return usageError("name the GitHub repository whose release workflow signs the image: --repo <owner>/<repo>")
	}
	opts := check.Options{Repository: repo}
	opts.Workflow, _ = flags.GetString("workflow")
	opts.OwnerID, _ = flags.GetString("owner-id")
	opts.RepositoryID, _ = flags.GetString("repository-id")
	opts.PlainHTTP, _ = flags.GetBool("plain-http")
	opts.MaxBinaryBytes, _ = flags.GetInt64("max-binary-bytes")
	if path, _ := flags.GetString("manifest"); path != "" {
		data, err := os.ReadFile(path) //nolint:gosec // G304: a file the person running the command names
		if err != nil {
			return usageError("reading --manifest: %v", err)
		}
		opts.Manifest = data
	}
	if path, _ := flags.GetString("trusted-root"); path != "" {
		trusted, err := sigstore.TrustedRoot(path)
		if err != nil {
			return usageError("%v", err)
		}
		opts.TrustedRoot = trusted
	}

	report, err := check.Run(cmd.Context(), ref, opts)
	if errors.Is(err, check.ErrUsage) {
		return withExitCode(ExitUsage, err)
	}
	if err != nil {
		return err
	}
	asJSON, _ := flags.GetBool("json")
	if asJSON || getPrinter().IsRaw() {
		enc := json.NewEncoder(os.Stdout)
		enc.SetIndent("", "  ")
		if err := enc.Encode(report); err != nil {
			return err
		}
	} else {
		printCheckReport(os.Stdout, report)
	}
	if !report.OK {
		return withExitCode(ExitInvalid, fmt.Errorf("%s has %d problem%s", ref, len(report.Problems), plural(len(report.Problems), "", "s")))
	}
	return nil
}

// printCheckReport writes a report for people: the three checks, then every problem and warning on one line each.
func printCheckReport(w io.Writer, r *check.Report) {
	id := r.OCI
	if r.Digest != "" {
		id += "@" + r.Digest
	}
	fmt.Fprintf(w, "%s\n", id)
	if r.Name != "" {
		owner, _, _ := strings.Cut(r.Repository, "/")
		fmt.Fprintf(w, "  plugin       %s/%s %s\n", strings.ToLower(owner), safetext.Line(r.Name), safetext.Line(r.Version))
	}
	for _, name := range []string{check.CheckManifest, check.CheckSignature, check.CheckPermissions} {
		line := fmt.Sprintf("  %-12s %s", name, r.Checks[name])
		if name == check.CheckSignature && r.Signature != nil {
			line += fmt.Sprintf(" (%s in %s, repository ID %s)", r.Signature.Workflow, r.Repository, r.Signature.RepositoryID)
		}
		fmt.Fprintln(w, line)
	}
	for _, p := range r.Problems {
		fmt.Fprintf(w, "FAIL %s\n", safetext.Line(fmt.Sprint(p)))
	}
	for _, p := range r.Warnings {
		fmt.Fprintf(w, "WARN %s\n", safetext.Line(fmt.Sprint(p)))
	}
	if r.OK {
		fmt.Fprintln(w, "All checks passed.")
	}
}

func init() {
	f := pluginsCheckReleaseCmd.Flags()
	f.String("repo", "", "the GitHub repository whose release workflow signs it, <owner>/<repo>")
	f.String("workflow", "", "the workflow file that must have signed it, such as .github/workflows/release.yml (default any)")
	f.String("owner-id", "", "the numeric GitHub ID the repository's owner must have")
	f.String("repository-id", "", "the numeric GitHub ID the repository must have")
	f.String("manifest", "", "marmot-plugin.yaml as the repository holds it; the image must carry the same")
	f.String("trusted-root", "", "a Sigstore trusted root file to check signatures against instead of the public instance's")
	f.Bool("plain-http", false, "talk to the registry without TLS, for a registry on this machine")
	f.Int64("max-binary-bytes", check.DefaultMaxBinaryBytes, "the largest binary allowed, compressed and as built")
	f.Bool("json", false, "print the report as JSON")
}
