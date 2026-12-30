package cmd

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/marmotdata/marmot/internal/cmd/output"
	marmot "github.com/marmotdata/marmot/sdk/go"
	"github.com/spf13/cobra"
)

var runsCmd = &cobra.Command{
	Use:   "runs",
	Short: "View pipeline runs and settle what they warn of",
}

var runsListCmd = &cobra.Command{
	Use:   "list",
	Short: "List pipeline runs",
	RunE: func(cmd *cobra.Command, args []string) error {
		limit, _ := cmd.Flags().GetInt("limit")
		offset, _ := cmd.Flags().GetInt("offset")
		pipelines, _ := cmd.Flags().GetStringSlice("pipelines")
		statuses, _ := cmd.Flags().GetStringSlice("statuses")

		p := getPrinter()
		c, err := newClient()
		if err != nil {
			return err
		}

		opts := marmot.RunsListOptions{Limit: int64(limit), Offset: int64(offset)}
		if len(pipelines) > 0 {
			opts.Pipelines = strings.Join(pipelines, ",")
		}
		if len(statuses) > 0 {
			opts.Statuses = strings.Join(statuses, ",")
		}

		resp, err := c.Runs.List(cmd.Context(), opts)
		if err != nil {
			return err
		}

		if p.IsRaw() {
			data, err := marshalPayload(resp)
			if err != nil {
				return err
			}
			return p.PrintRaw(data)
		}

		t := output.NewTable("ID", "PIPELINE", "SOURCE", "STATUS", "STARTED", "COMPLETED")
		for _, r := range resp.Runs {
			t.AddRow(
				r.RunID,
				r.PipelineName,
				r.SourceName,
				string(r.Status),
				r.StartedAt,
				r.CompletedAt,
			)
		}
		t.SetFooter("Showing %d of %d runs", len(resp.Runs), resp.Total)
		p.PrintTable(t)
		return nil
	},
}

var runsGetCmd = &cobra.Command{
	Use:   "get <id>",
	Short: "Get run details",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		p := getPrinter()
		c, err := newClient()
		if err != nil {
			return err
		}

		r, err := c.Runs.Get(cmd.Context(), args[0])
		if err != nil {
			return err
		}

		if p.IsRaw() {
			data, err := marshalPayload(r)
			if err != nil {
				return err
			}
			return p.PrintRaw(data)
		}

		t := output.NewTable("FIELD", "VALUE")
		t.AddRow("Run ID", r.RunID)
		t.AddRow("Pipeline", r.PipelineName)
		t.AddRow("Source", r.SourceName)
		t.AddRow("Status", string(r.Status))
		t.AddRow("Started", r.StartedAt)
		if r.CompletedAt != "" {
			t.AddRow("Completed", r.CompletedAt)
		}
		if r.ErrorMessage != "" {
			t.AddRow("Error", r.ErrorMessage)
		}
		for _, row := range runSummaryRows(r) {
			t.AddRow(row[0], row[1])
		}
		t.AddRow("Created By", r.CreatedBy)
		p.PrintTable(t)
		return nil
	},
}

var runsEntitiesCmd = &cobra.Command{
	Use:   "entities <run-id>",
	Short: "List entities processed in a run",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		limit, _ := cmd.Flags().GetInt("limit")
		offset, _ := cmd.Flags().GetInt("offset")
		p := getPrinter()
		c, err := newClient()
		if err != nil {
			return err
		}

		resp, err := c.Runs.Entities(cmd.Context(), args[0], marmot.RunEntitiesOptions{Limit: int64(limit), Offset: int64(offset)})
		if err != nil {
			return err
		}

		if p.IsRaw() {
			data, err := marshalPayload(resp)
			if err != nil {
				return err
			}
			return p.PrintRaw(data)
		}

		t := output.NewTable("TYPE", "MRN", "NAME", "STATUS")
		for _, e := range resp.Entities {
			t.AddRow(e.EntityType, e.EntityMrn, e.EntityName, e.Status)
		}
		t.SetFooter("Showing %d of %d entities", len(resp.Entities), resp.Total)
		p.PrintTable(t)
		return nil
	},
}

var runsRemoveMissingCmd = &cobra.Command{
	Use:   "remove-missing <id>",
	Short: "Remove what a run kept because it found nothing where there was something",
	Long: `Remove what a run kept because it found nothing where there was something, once
you know that it is gone from the source. Only the latest run of a pipeline can be named.`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		p := getPrinter()
		c, err := newClient()
		if err != nil {
			return err
		}
		r, err := c.Runs.Get(cmd.Context(), args[0])
		if err != nil {
			return err
		}
		if r.Summary == nil || r.Summary.Missing == nil {
			return fmt.Errorf("run %s kept nothing that can be removed", args[0])
		}
		if r.Summary.Missing.RemovedAt == "" {
			if err := confirm(cmd, fmt.Sprintf("Remove %s, which this run of %s didn't find?", missingTypes(r.Summary.Missing), r.PipelineName)); err != nil {
				return err
			}
		}
		removed, err := c.Runs.RemoveMissing(cmd.Context(), args[0])
		if err != nil {
			return err
		}
		if removed, err = waitForRemoval(cmd.Context(), c, args[0], removed); err != nil {
			return err
		}
		if p.IsRaw() {
			data, err := marshalPayload(removed)
			if err != nil {
				return err
			}
			return p.PrintRaw(data)
		}
		if r.Summary.Missing.RemovedAt != "" {
			fmt.Printf("%s removed them already.\n", r.Summary.Missing.RemovedBy)
			return nil
		}
		fmt.Println(removedMissing(removed.Missing))
		for _, warning := range removed.Warnings {
			fmt.Printf("Warning: %s\n", warning)
		}
		return nil
	},
}

// removalPoll is how often the CLI asks how far a removal is.
var removalPoll = 2 * time.Second

// waitForRemoval asks until a removal that takes longer than one answer is done.
func waitForRemoval(ctx context.Context, c *marmot.Client, id string, removed *marmot.RemovedMissing) (*marmot.RemovedMissing, error) {
	for removed.Missing != nil && removed.Missing.Removing {
		fmt.Fprintf(os.Stderr, "Removed %d of %d\n", removed.Missing.Removed+removed.Missing.StillDescribed, removed.Missing.Count)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(removalPoll):
		}
		r, err := c.Runs.Get(ctx, id)
		if err != nil {
			return nil, err
		}
		if r.Summary == nil || r.Summary.Missing == nil {
			return nil, fmt.Errorf("run %s no longer says what it kept", id)
		}
		if !r.Summary.Missing.Removing && r.Summary.Missing.RemovedAt == "" {
			return nil, errors.New("not everything could be removed. Try again")
		}
		removed = &marmot.RemovedMissing{AssetsDeleted: r.Summary.Missing.Removed, Missing: r.Summary.Missing}
	}
	return removed, nil
}

// removedMissing says how many assets went, and how many stay because somebody else describes them.
func removedMissing(missing *marmot.MissingAssets) string {
	said := fmt.Sprintf("Assets removed: %d.", missing.Removed)
	if missing.StillDescribed > 0 {
		said += fmt.Sprintf(" Another pipeline or a person still describes %d of them, so they stay.", missing.StillDescribed)
	}
	return said
}

// missingTypes lists what a run kept, such as "View (12), Table (3)".
func missingTypes(missing *marmot.MissingAssets) string {
	if len(missing.Types) == 0 {
		return "the links, documents and glossary terms"
	}
	types := make([]string, 0, len(missing.Types))
	for _, t := range missing.Types {
		types = append(types, fmt.Sprintf("%s (%d)", t.Type, t.Count))
	}
	return strings.Join(types, ", ")
}

func init() {
	runsRemoveMissingCmd.Flags().BoolP("yes", "y", false, "Skip confirmation prompt")

	runsListCmd.Flags().Int("limit", 20, "Maximum number of results")
	runsListCmd.Flags().Int("offset", 0, "Offset for pagination")
	runsListCmd.Flags().StringSlice("pipelines", nil, "Filter by pipeline names")
	runsListCmd.Flags().StringSlice("statuses", nil, "Filter by statuses: "+strings.Join([]string{"running", "completed", "failed", "cancelled"}, ", "))

	runsEntitiesCmd.Flags().Int("limit", 20, "Maximum number of results")
	runsEntitiesCmd.Flags().Int("offset", 0, "Offset for pagination")

	runsCmd.AddCommand(runsListCmd)
	runsCmd.AddCommand(runsGetCmd)
	runsCmd.AddCommand(runsEntitiesCmd)
	runsCmd.AddCommand(runsRemoveMissingCmd)
	rootCmd.AddCommand(runsCmd)
}

// runSummaryRows are the rows run details show for the run's summary; deleted edges, which only a destroy run reports, appear only when there are some.
func runSummaryRows(r *marmot.Run) [][2]string {
	if r.Summary == nil {
		return nil
	}
	rows := [][2]string{
		{"Assets Created", fmt.Sprintf("%d", r.Summary.AssetsCreated)},
		{"Assets Updated", fmt.Sprintf("%d", r.Summary.AssetsUpdated)},
		{"Assets Deleted", fmt.Sprintf("%d", r.Summary.AssetsDeleted)},
	}
	if r.Summary.LineageDeleted > 0 {
		rows = append(rows, [2]string{"Lineage Deleted", fmt.Sprintf("%d", r.Summary.LineageDeleted)})
	}
	for _, warning := range r.Summary.Warnings {
		rows = append(rows, [2]string{"Warning", warning})
	}
	if r.Summary.Missing != nil && r.Summary.Missing.RemovedAt != "" {
		rows = append(rows, [2]string{"Removed by " + r.Summary.Missing.RemovedBy, removedMissing(r.Summary.Missing)})
	}
	return append(rows, [2]string{"Errors", fmt.Sprintf("%d", r.Summary.ErrorsCount)})
}
