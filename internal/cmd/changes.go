package cmd

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"runtime"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/google/uuid"
	"github.com/spf13/cobra"

	"github.com/marmotdata/marmot/internal/cmd/output"
	"github.com/marmotdata/marmot/internal/core/actions"
	marmot "github.com/marmotdata/marmot/sdk/go"
)

var changesCmd = &cobra.Command{
	Use:   "changes",
	Short: "Look at the changes agents and people ask for, and stop them all",
	Long: `Look at the changes agents and people ask for through plugin tools, decide
them and stop them all.

Only a person signed in to Marmot in their browser approves or declines a
change, or lets everything go on after a stop. A terminal's token cannot, as
any program or agent on the same machine could use it.`,
}

var changesListCmd = &cobra.Command{
	Use:   "list",
	Short: "List changes, newest first",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		waiting, _ := cmd.Flags().GetBool("waiting")
		statuses, _ := cmd.Flags().GetStringSlice("statuses")
		limit, _ := cmd.Flags().GetInt("limit")
		offset, _ := cmd.Flags().GetInt("offset")
		p := getPrinter()
		c, err := newClient()
		if err != nil {
			return err
		}
		list, err := c.Actions.List(cmd.Context(), marmot.ActionListOptions{Waiting: waiting, Statuses: statuses, Limit: int64(limit), Offset: int64(offset)})
		if err != nil {
			return err
		}
		if p.IsRaw() {
			return printPayload(p, list)
		}
		t := output.NewTable("ID", "CHANGE", "PIPELINE", "STATUS", "ASKED")
		for _, one := range list.Actions {
			ch, err := readChange(one)
			if err != nil {
				return err
			}
			t.AddRow(line(ch.ID), line(ch.Summary), line(ch.Source), ch.state(), ch.ProposedAt.Local().Format("2006-01-02 15:04"))
		}
		t.SetFooter("Showing %d of %d changes", len(list.Actions), list.Total)
		p.PrintTable(t)
		return nil
	},
}

var changesShowCmd = &cobra.Command{
	Use:   "show <id>",
	Short: "Show what a change does, how it reaches its target and what became of it",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		p := getPrinter()
		c, err := newClient()
		if err != nil {
			return err
		}
		id, err := changeID(args[0])
		if err != nil {
			return err
		}
		a, err := c.Actions.Get(cmd.Context(), id)
		if err != nil {
			return err
		}
		if p.IsRaw() {
			return printPayload(p, a)
		}
		ch, err := readChange(a)
		if err != nil {
			return err
		}
		ch.write(cmd.OutOrStdout())
		return nil
	},
}

var changesDecideCmd = &cobra.Command{
	Use:   "decide <id>",
	Short: "Show a change, open its page to approve or decline it there, and wait for the outcome",
	Long: `Show a change and open its page in your browser, where you approve or decline
it signed in as yourself. The command waits and says what became of it.

It exits with 0 once the change was made or declined, and with an error when it
did not run, failed or may have run. With no browser on this machine, open the
address it prints on another one.`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		p := getPrinter()
		c, err := newClient()
		if err != nil {
			return err
		}
		id, err := changeID(args[0])
		if err != nil {
			return err
		}
		a, err := c.Actions.Get(cmd.Context(), id)
		if err != nil {
			return err
		}
		ch, err := readChange(a)
		if err != nil {
			return err
		}
		// For people whatever the output format, so nobody decides on a change they were not shown
		say := cmd.OutOrStdout()
		if p.IsRaw() {
			say = cmd.ErrOrStderr()
		}
		ch.write(say)
		if ch.waits() {
			sendToPage(cmd, say, "Approve or decline it", "/actions/"+id)
		}
		given, shown := len(ch.Approvals), ch.Version
		if ch.waits() || ch.Status == actions.StatusExecuting {
			err := waitUntil(cmd.Context(), say, func(ctx context.Context) (bool, error) {
				if a, err = c.Actions.Get(ctx, id); err != nil {
					return false, err
				}
				if ch, err = readChange(a); err != nil {
					return false, err
				}
				if ch.Version != shown {
					given, shown = len(ch.Approvals), ch.Version
					fmt.Fprintln(say, "\nIt was planned again. It is now:")
					fmt.Fprintln(say)
					ch.write(say)
				} else if ch.waits() && len(ch.Approvals) != given {
					given = len(ch.Approvals)
					fmt.Fprintln(say, ch.standing())
				}
				return !ch.waits() && ch.Status != actions.StatusExecuting, nil
			})
			if err != nil {
				return err
			}
			fmt.Fprintln(say, ch.standing())
		}
		if p.IsRaw() {
			if err := printPayload(p, a); err != nil {
				return err
			}
		}
		if !slices.Contains([]string{actions.StatusSucceeded, actions.StatusUndone, actions.StatusRejected}, ch.Status) {
			if title, _ := actions.WhatBecame(&ch.Proposal); title != "" {
				return errors.New(strings.ToLower(title[:1]) + title[1:])
			}
			return errors.New("nobody can say here what became of the change: look at it in Marmot")
		}
		return nil
	},
}

var changesStopCmd = &cobra.Command{
	Use:   "stop",
	Short: "Stop every agent and every change at once",
	Long: `Stop every agent and every change on this Marmot at once. It asks nothing first.

Agents under way are cancelled and none starts. A change that is running is
called off, and it may or may not have happened. Changes that wait keep
waiting. An administrator's API key may stop everything too, so a script can.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		reason, _ := cmd.Flags().GetString("reason")
		p := getPrinter()
		c, err := newClient()
		if err != nil {
			return err
		}
		set, err := c.Actions.Pause(cmd.Context(), reason)
		if err != nil {
			return err
		}
		if !set.Paused {
			return errors.New("the server did not stop anything: look at the Changes page")
		}
		if p.IsRaw() {
			return printPayload(p, set)
		}
		fmt.Fprintln(cmd.OutOrStdout(), "Every agent and every change is stopped.\nLook at any change that was running: it may or may not have happened.\nTo let them go on, run marmot changes resume.")
		return nil
	},
}

var changesResumeCmd = &cobra.Command{
	Use:   "resume",
	Short: "Open the page that lets agents and changes go on after a stop, and wait until they do",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		p := getPrinter()
		c, err := newClient()
		if err != nil {
			return err
		}
		set, err := c.Actions.Settings(cmd.Context())
		if err != nil {
			return err
		}
		say := cmd.OutOrStdout()
		if p.IsRaw() {
			say = cmd.ErrOrStderr()
		}
		if !set.Paused {
			fmt.Fprintln(say, "Nothing is stopped.")
		} else {
			stopped := "Every agent and every change is stopped"
			if _, by, _ := strings.Cut(set.UpdatedBy, ":"); by != "" {
				stopped += ", by " + line(by)
			}
			if set.Reason != "" {
				stopped += ": " + line(set.Reason)
			}
			fmt.Fprintln(say, strings.TrimSuffix(stopped, ".")+".")
			sendToPage(cmd, say, "Let them go on", "/actions")
			err := waitUntil(cmd.Context(), say, func(ctx context.Context) (bool, error) {
				set, err = c.Actions.Settings(ctx)
				return err == nil && !set.Paused, err
			})
			if err != nil {
				return err
			}
			fmt.Fprintln(say, "Agents and changes go on.")
		}
		if p.IsRaw() {
			return printPayload(p, set)
		}
		return nil
	},
}

func init() {
	changesListCmd.Flags().Bool("waiting", false, "Only changes you may approve now")
	changesListCmd.Flags().StringSlice("statuses", nil, "Filter by statuses: pending, approving, executing, succeeded, failed, stale, rejected, expired, refused, undone")
	changesListCmd.Flags().Int("limit", 20, "Maximum number of results")
	changesListCmd.Flags().Int("offset", 0, "Offset for pagination")
	changesStopCmd.Flags().String("reason", "", "Why, for the log and for whoever finds everything stopped")
	for _, c := range []*cobra.Command{changesDecideCmd, changesResumeCmd} {
		c.Flags().Bool("no-launch-browser", false, "Print the page's address instead of opening a browser")
	}
	changesCmd.AddCommand(changesListCmd, changesShowCmd, changesDecideCmd, changesStopCmd, changesResumeCmd)
	rootCmd.AddCommand(changesCmd)
}

func printPayload(p *output.Printer, v any) error {
	data, err := marshalPayload(v)
	if err != nil {
		return err
	}
	return p.PrintRaw(data)
}

// change is a change as the server's own types have it, so it is told here in the same words as everywhere else.
type change struct {
	actions.Proposal
	Card *actions.Card `json:"card"`
}

func readChange(a *marmot.Action) (*change, error) {
	data, err := marshalPayload(a)
	if err != nil {
		return nil, err
	}
	var c change
	if err := json.Unmarshal(data, &c); err != nil {
		return nil, fmt.Errorf("reading the change: %w", err)
	}
	return &c, nil
}

// changeID is id as an address may hold it. Anything else would lead to another page or be read by a shell.
func changeID(id string) (string, error) {
	u, err := uuid.Parse(id)
	if err != nil {
		return "", usageError("%q is not the ID of a change: marmot changes list shows them", id)
	}
	return u.String(), nil
}

// waits reports whether somebody still has to decide it.
func (c *change) waits() bool {
	return c.Status == actions.StatusPending || c.Status == actions.StatusApproving
}

// state is how it stands in a few words.
func (c *change) state() string {
	if c.waits() {
		return "Waits for approval"
	}
	title, _ := actions.WhatBecame(&c.Proposal)
	title = strings.TrimPrefix(strings.TrimPrefix(title, "A change "), "An undo ")
	if title == "" {
		return cmp.Or(line(c.Status), "Unknown")
	}
	return strings.ToUpper(title[:1]) + title[1:]
}

// standing is how it stands in full.
func (c *change) standing() string {
	if c.waits() {
		s := "Waits for approval."
		if c.ApprovalsRequired > 1 {
			s = fmt.Sprintf("Waits for approval: %d of %d given.", len(c.Approvals), c.ApprovalsRequired)
		}
		if len(c.WaitsFor) > 0 {
			s += " It waits for " + line(strings.Join(c.WaitsFor, ", ")) + "."
		}
		return s
	}
	_, text := actions.WhatBecame(&c.Proposal)
	if text == "" {
		text = fmt.Sprintf("Its status is %q, which this version of the CLI does not know. Look at it in Marmot.", c.Status)
	}
	text = line(text)
	if e := line(c.Error); e != "" {
		text += "\nError: " + e
	}
	return text
}

// write shows the change's card as text.
func (c *change) write(w io.Writer) {
	what := c.Summary
	if c.Card != nil && c.Card.What != "" {
		what = c.Card.What
	}
	fmt.Fprintf(w, "%s\n\n", line(what))
	fmt.Fprintf(w, "Target: %s\n", line(c.Target))
	if c.Plan != nil {
		if d := strings.TrimSpace(plain(c.Plan.Diff)); d != "" {
			// Set in, so no line of it passes for one of the card
			fmt.Fprintf(w, "\n  %s\n\n", strings.ReplaceAll(d, "\n", "\n  "))
		}
		for _, warning := range c.Plan.Warnings {
			fmt.Fprintf(w, "Warning: %s\n", line(warning))
		}
	}
	if c.Card != nil {
		for _, fact := range c.Card.Lines(&c.Proposal) {
			fmt.Fprintln(w, line(fact))
		}
	} else {
		fmt.Fprintln(w, "Risk: this server does not say. Look at the change in Marmot.")
	}
	if c.Reason.Text != "" {
		by := "Why"
		if c.Reason.WrittenBy == actions.AuthorModel {
			by = "Why, as the model put it"
		}
		fmt.Fprintf(w, "%s: %s\n", by, line(c.Reason.Text))
	}
	fmt.Fprintf(w, "\n%s\n", c.standing())
}

// line is text from outside Marmot on one line, so it cannot pass for a line of the card.
func line(s string) string { return strings.Join(strings.Fields(plain(s)), " ") }

// plain drops what a terminal would act on or not show, and has one kind of line break.
func plain(s string) string {
	return strings.Map(func(r rune) rune {
		if r == '\u2028' || r == '\u2029' {
			return '\n'
		}
		if r != '\n' && r != '\t' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) {
			return -1
		}
		return r
	}, s)
}

// sendToPage prints a page's address, and opens it where that can work.
func sendToPage(cmd *cobra.Command, say io.Writer, todo, path string) {
	address := strings.TrimSuffix(getHost(), "/") + path
	fmt.Fprintf(say, "\n%s in your browser:\n  %s\nWaiting. Press Ctrl+C to stop waiting; that decides nothing.\n", todo, address)
	if no, _ := cmd.Flags().GetBool("no-launch-browser"); no || !browserHere() {
		return
	}
	// The address is printed, so a browser that does not open costs nothing
	_ = launchPage(address)
}

// launchPage is openBrowser, but for tests.
var launchPage = openBrowser

// browserHere reports whether a browser opened from here would be in front of whoever typed the command.
func browserHere() bool {
	if os.Getenv("SSH_CONNECTION") != "" || os.Getenv("SSH_TTY") != "" {
		return false
	}
	return runtime.GOOS != "linux" || os.Getenv("DISPLAY") != "" || os.Getenv("WAYLAND_DISPLAY") != ""
}

// waitEvery is how often waitUntil looks.
var waitEvery = 2 * time.Second

// waitUntil looks until done says so. A server that is busy or away for a moment does not end the wait, and say is told of it once.
func waitUntil(ctx context.Context, say io.Writer, done func(context.Context) (bool, error)) error {
	tick := time.NewTicker(waitEvery)
	defer tick.Stop()
	told := false
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
		ok, err := done(ctx)
		if err != nil {
			if code := ExitCode(err); code == ExitServer || code == ExitRateLimited {
				if !told {
					fmt.Fprintln(say, "Marmot does not answer, still trying.")
					told = true
				}
				continue
			}
			return err
		}
		if ok {
			return nil
		}
	}
}
