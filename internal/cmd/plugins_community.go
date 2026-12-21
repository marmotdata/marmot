package cmd

import (
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/spf13/cobra"

	"github.com/marmotdata/marmot/internal/cmd/output"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/safetext"
	marmot "github.com/marmotdata/marmot/sdk/go"
)

var pluginsSearchCmd = &cobra.Command{
	Use:   "search [text]",
	Short: "Search the community plugins in the plugin registry",
	Args:  cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		p := getPrinter()
		c, err := newClient()
		if err != nil {
			return err
		}
		entries, err := c.Plugins.CommunityRegistry(cmd.Context())
		if err != nil {
			return err
		}
		var text string
		if len(args) == 1 {
			text = strings.ToLower(args[0])
		}
		var found []*marmot.CommunityRegistryEntry
		for _, e := range entries {
			if text == "" || strings.Contains(strings.ToLower(e.Namespace+"/"+e.Name+" "+e.DisplayName+" "+e.Description), text) {
				found = append(found, e)
			}
		}
		if p.IsRaw() {
			data, err := marshalPayload(found)
			if err != nil {
				return err
			}
			return p.PrintRaw(data)
		}
		if len(found) == 0 {
			fmt.Println("No community plugins match.")
			return nil
		}
		t := output.NewTable("ID", "TIER", "LATEST", "DESCRIPTION")
		for _, e := range found {
			t.AddRow(searchRow(e)...)
		}
		p.PrintTable(t)
		return nil
	},
}

// Caps on each cell of the search table, in bytes. An ID is two GitHub names of up to 39 characters each.
const (
	maxSearchIDBytes          = 80
	maxSearchTierBytes        = 20
	maxSearchVersionBytes     = 64
	maxSearchDescriptionBytes = 120
)

// searchRow is one row of the search table. Every cell is text the registry served, so each is cleaned of characters a terminal acts on or a reader cannot see, kept to one line and cut to length.
func searchRow(e *marmot.CommunityRegistryEntry) []string {
	cell := func(s string, n int) string { return dashIfEmpty(safetext.Truncate(safetext.Line(s), n)) }
	latest := ""
	if len(e.Versions) > 0 {
		latest = e.Versions[len(e.Versions)-1].Version
	}
	return []string{
		cell(e.Namespace+"/"+e.Name, maxSearchIDBytes),
		cell(e.Tier, maxSearchTierBytes),
		cell(latest, maxSearchVersionBytes),
		cell(e.Description, maxSearchDescriptionBytes),
	}
}

var pluginsInfoCmd = &cobra.Command{
	Use:   "info <namespace/name | image>",
	Short: "Show what a community plugin may do, without installing it",
	Long: `Show who publishes a community plugin, its exact digest and what it may do,
after checking its signature. Nothing is downloaded or run.

Name an image directly with --identity github.com/<owner>/<repo>, the
repository whose release workflow signs it.`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return showCommunityReview(cmd, args[0])
	},
}

var pluginsVerifyCmd = &cobra.Command{
	Use:   "verify <namespace/name | image>",
	Short: "Check a community plugin's signature and show what it may do",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		return showCommunityReview(cmd, args[0])
	},
}

var pluginsInstallCmd = &cobra.Command{
	Use:   "install <id | namespace/name | image>",
	Short: "Install a core plugin, or review and approve a community plugin",
	Long: `Install a core plugin, such as postgresql, on the server. Every replica
downloads it by the digest this Marmot release or the signed plugin index gives.
Saving a pipeline installs its plugin too, so this is only needed ahead of time.

Review a community plugin and approve it, so pipelines can run it.

The review says who publishes the plugin, that its signature verified, its
exact digest and what it may connect to, read and do. Approving it approves
exactly that digest and those permissions: if the plugin changes before the
server installs it, the approval is refused.

Name an image directly with --identity github.com/<owner>/<repo>, the
repository whose release workflow signs it. Pass --yes to approve without
being asked.`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		c, err := newClient()
		if err != nil {
			return err
		}
		if plugin.ValidateCoreID(args[0]) == nil {
			return installCorePlugin(cmd, c, args[0])
		}
		if err := communityReady(cmd, c); err != nil {
			return err
		}
		identity, _ := cmd.Flags().GetString("identity")
		review, err := c.Plugins.ResolveCommunity(cmd.Context(), args[0], identity)
		if err != nil {
			return err
		}
		printCommunityReview(os.Stdout, review, fullNotice)
		if err := confirm(cmd, fmt.Sprintf("Approve %s %s?", review.ID, review.Version)); err != nil {
			return err
		}
		rec, err := c.Plugins.ApproveCommunity(cmd.Context(), &marmot.ApproveCommunityPluginRequest{
			Ref: args[0], Identity: identity, Digest: review.Digest, Permissions: review.Permissions,
		})
		if err != nil {
			return err
		}
		fmt.Printf("%s %s approved. Pipelines can now use it as source %s.\n", rec.ID, rec.Version, rec.ID)
		return nil
	},
}

var pluginsRemoveCmd = &cobra.Command{
	Use:   "remove <id | namespace/name>",
	Short: "Remove a core plugin, or a community plugin",
	Long: `Remove a core plugin, such as postgresql, from the server, so no replica
downloads it again. The server refuses while a pipeline uses it.

Remove a community plugin's approval and what every pipeline's owner allowed it.
Pipelines that use it fail until it is approved again.`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		if plugin.ValidateCoreID(args[0]) == nil {
			c, err := newClient()
			if err != nil {
				return err
			}
			return removeCorePlugin(cmd, c, args[0])
		}
		namespace, name, err := communityID(args[0])
		if err != nil {
			return err
		}
		c, err := newClient()
		if err != nil {
			return err
		}
		if err := confirm(cmd, fmt.Sprintf("Remove %s? Pipelines that use it will fail until it is approved again.", args[0])); err != nil {
			return err
		}
		if err := c.Plugins.RemoveCommunity(cmd.Context(), namespace, name); err != nil {
			return err
		}
		fmt.Printf("%s removed.\n", args[0])
		return nil
	},
}

// updateCommunityPlugin reviews and approves an update of a community plugin: the registry's latest version, or the image --image names.
func updateCommunityPlugin(cmd *cobra.Command, c *marmot.Client, id string) error {
	namespace, name, err := communityID(id)
	if err != nil {
		return err
	}
	image, _ := cmd.Flags().GetString("image")
	review, err := c.Plugins.ResolveCommunityUpdate(cmd.Context(), namespace, name, image)
	if err != nil {
		return err
	}
	if review.Installed.Digest == review.Digest {
		fmt.Printf("%s is already at %s.\n", id, review.Version)
		return nil
	}
	allowDowngrade, _ := cmd.Flags().GetBool("allow-downgrade")
	downgrade := false
	for _, n := range review.Notices {
		downgrade = downgrade || (n != nil && n.Kind == "downgrade")
	}
	if downgrade && !allowDowngrade {
		printCommunityReview(os.Stdout, review, shortNotice)
		return withExitCode(ExitInvalid, fmt.Errorf("%s %s is not newer than the approved %s; run again with --allow-downgrade to go back to it", id, safetext.Line(review.Version), safetext.Line(review.Installed.Version)))
	}
	printCommunityReview(os.Stdout, review, fullNotice)
	if err := confirm(cmd, fmt.Sprintf("Update %s to %s?", id, safetext.Line(review.Version))); err != nil {
		return err
	}
	rec, err := c.Plugins.UpdateCommunity(cmd.Context(), namespace, name, &marmot.UpdateCommunityPluginRequest{
		Ref: image, Digest: review.Digest, Permissions: review.Permissions, AllowDowngrade: allowDowngrade,
	})
	if err != nil {
		return err
	}
	fmt.Printf("%s updated to %s.\n", rec.ID, rec.Version)
	return nil
}

func showCommunityReview(cmd *cobra.Command, ref string) error {
	p := getPrinter()
	c, err := newClient()
	if err != nil {
		return err
	}
	identity, _ := cmd.Flags().GetString("identity")
	review, err := c.Plugins.ResolveCommunity(cmd.Context(), ref, identity)
	if err != nil {
		return err
	}
	if p.IsRaw() {
		data, err := marshalPayload(review)
		if err != nil {
			return err
		}
		return p.PrintRaw(data)
	}
	printCommunityReview(os.Stdout, review, shortNotice)
	return nil
}

// communityReady fails with the server's reason when it cannot run community plugins, and with the docker command to use instead on a platform with no sandbox.
func communityReady(cmd *cobra.Command, c *marmot.Client) error {
	status, err := c.Plugins.Community(cmd.Context())
	if err != nil {
		return err
	}
	if status.Status == nil || status.Status.Ready {
		return nil
	}
	if status.Status.DockerCommand != "" {
		return fmt.Errorf("%s. Run Marmot in a container to use community plugins:\n\n  %s", strings.TrimSuffix(status.Status.Reason, "."), status.Status.DockerCommand)
	}
	return fmt.Errorf("%s", status.Status.Reason)
}

// communityNotice says who stands behind a community plugin; the console, the registry and the docs use the same words.
const communityNotice = "Community plugins are published by their authors, not the Marmot project. The Marmot project does not review, maintain or support them and is not responsible for what they do. Marmot checks each release's signature and runs it in a sandbox, but read its permissions and source before you install it."

// reviewNotice is how much of the third-party notice a review prints: the short line where nothing is installed, the whole notice before asking to approve.
type reviewNotice int

const (
	shortNotice reviewNotice = iota
	fullNotice
)

// publishedByLine is the short form of the notice for the plugin id, naming the namespace that publishes it.
func publishedByLine(id string) string {
	owner, _, _ := strings.Cut(id, "/")
	return fmt.Sprintf("Published by %s, not the Marmot project.", owner)
}

// printCommunityReview writes the review in plain words: who publishes the plugin, that its signature verified, what it may do and, only when there are any, the reasons to look twice, then the third-party notice, in full when the next step asks to approve. Everything the plugin, the registry or the server wrote is printed without control characters, which a terminal would act on.
func printCommunityReview(w io.Writer, r *marmot.CommunityPluginReview, notice reviewNotice) {
	line := safetext.Line
	id := line(r.ID)
	title := id
	if r.DisplayName != "" {
		title = line(r.DisplayName) + " (" + id + ")"
	}
	_, _ = fmt.Fprintf(w, "%s %s\n", title, line(r.Version))
	if notice == shortNotice {
		_, _ = fmt.Fprintln(w, publishedByLine(id))
	}
	if description := strings.TrimSpace(safetext.Clean(r.Description)); description != "" {
		_, _ = fmt.Fprintf(w, "%s\n", description)
	}
	_, _ = fmt.Fprintln(w)
	if r.Repository != nil && r.Repository.URL != "" {
		_, _ = fmt.Fprintf(w, "Published by %s\n", line(r.Repository.URL))
	}
	switch r.Tier {
	case "community":
		_, _ = fmt.Fprintln(w, "Listed in the plugin registry")
	default:
		_, _ = fmt.Fprintln(w, "Not listed in the plugin registry")
	}
	if r.SignatureVerified {
		_, _ = fmt.Fprintf(w, "Signature verified: signed by %s from a release tag\n", dashIfEmpty(line(r.Workflow)))
	}
	_, _ = fmt.Fprintf(w, "Digest %s\n", line(r.Digest))
	if r.Installed.Digest != "" {
		_, _ = fmt.Fprintf(w, "Replaces %s, approved by %s\n", line(r.Installed.Version), dashIfEmpty(line(r.Installed.ApprovedBy)))
	}
	_, _ = fmt.Fprintln(w)
	if len(r.Lines) == 0 {
		_, _ = fmt.Fprintln(w, "It asks for no network, file or other access.")
	}
	for _, l := range r.Lines {
		_, _ = fmt.Fprintf(w, "  %s\n", line(l))
	}
	if len(r.Warnings) > 0 {
		_, _ = fmt.Fprintln(w)
		for _, warning := range r.Warnings {
			_, _ = fmt.Fprintf(w, "Warning: %s\n", line(warning))
		}
	}
	_, _ = fmt.Fprintln(w)
	if notice == fullNotice {
		_, _ = fmt.Fprintln(w, communityNotice)
		_, _ = fmt.Fprintln(w)
	}
}

// communityID splits a community plugin ID into its namespace and name.
func communityID(id string) (string, string, error) {
	if !plugin.IsCommunityID(id) || plugin.ValidateID(id) != nil {
		return "", "", fmt.Errorf("%q is not a community plugin; write it as namespace/name", id)
	}
	namespace, name, _ := strings.Cut(id, "/")
	return namespace, name, nil
}

func init() {
	for _, c := range []*cobra.Command{pluginsInfoCmd, pluginsVerifyCmd, pluginsInstallCmd} {
		c.Flags().String("identity", "", "The GitHub repository that signs an image named directly, as github.com/<owner>/<repo>")
	}
	pluginsInstallCmd.Flags().BoolP("yes", "y", false, "Approve without being asked")
	pluginsRemoveCmd.Flags().BoolP("yes", "y", false, "Remove without being asked")
	pluginsUpdateCmd.Flags().BoolP("yes", "y", false, "Approve a community plugin's update without being asked")
	pluginsUpdateCmd.Flags().String("image", "", "For a community plugin approved from its image, the image of the new version")
	pluginsUpdateCmd.Flags().Bool("allow-downgrade", false, "Approve a community plugin version that is not newer than the approved one")

	pluginsCmd.AddCommand(pluginsSearchCmd)
	pluginsCmd.AddCommand(pluginsInfoCmd)
	pluginsCmd.AddCommand(pluginsVerifyCmd)
	pluginsCmd.AddCommand(pluginsInstallCmd)
	pluginsCmd.AddCommand(pluginsRemoveCmd)
}
