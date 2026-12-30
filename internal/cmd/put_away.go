package cmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/spf13/cobra"

	"github.com/marmotdata/marmot/internal/cmd/output"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/metrics"
	"github.com/marmotdata/marmot/pkg/config"
)

var putAwayFlags putAwayAsked

// putAwayAsked is what somebody asks of what is put away.
type putAwayAsked struct {
	id, to, pipeline        string
	words, giveBack, forget bool
}

var putAwayCmd = &cobra.Command{
	Use:   "put-away [id or MRN]",
	Short: "See and give back what people wrote on items a source no longer sends",
	Long: `What a source stops sending leaves Marmot. What people wrote on it is put away and comes back
when the pipeline sends it again, however long that takes. This lists what is away.

Another pipeline that sends the same item creates it with its tags, terms and column marks only.
--give-back lets the next run that sends the item bring back the rest, whichever pipeline it is.

--give-back --to puts it on an asset that is there now, for something that got another name. That
shows what people wrote to everyone who sees that asset, so check who that is first.

Run it where the server runs, with the server's configuration. It signs in to Marmot's database,
so it shows whoever can run it everything that is away.`,
	Example: `  marmot put-away
  marmot put-away 3f0c... --words
  marmot put-away mrn://asset/table/postgresql/shop.public.orders --give-back
  marmot put-away 3f0c... --give-back
  marmot put-away 3f0c... --give-back --to 91ab...
  marmot put-away --give-back --pipeline warehouse
  marmot put-away 3f0c... --forget`,
	Args: cobra.MaximumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		asked := putAwayFlags
		if len(args) > 0 {
			asked.id = args[0]
		}
		if err := asked.check(); err != nil {
			return err
		}
		if asked.forget {
			if err := confirm(cmd, "Delete for good what people wrote on "+asked.id+"?"); err != nil {
				return err
			}
		}
		config.Quiet = true
		cfg, err := config.Load(cfgFile)
		if err != nil {
			return fmt.Errorf("loading the server's configuration: %w", err)
		}
		db, err := pgxpool.New(cmd.Context(), cfg.BuildDSN())
		if err != nil {
			return fmt.Errorf("connecting to Marmot's database: %w", err)
		}
		defer db.Close()
		return asked.run(cmd.Context(), db, cmd.OutOrStdout(), getPrinter())
	},
}

func init() {
	f := putAwayCmd.Flags()
	f.BoolVar(&putAwayFlags.words, "words", false, "Show what people wrote on the item")
	f.BoolVar(&putAwayFlags.giveBack, "give-back", false, "Let the next run that sends the item bring it back, whichever pipeline it is")
	f.StringVar(&putAwayFlags.to, "to", "", "With --give-back, the ID of the asset to put it on now")
	f.StringVar(&putAwayFlags.pipeline, "pipeline", "", "With --give-back, everything this pipeline had sent")
	f.BoolVar(&putAwayFlags.forget, "forget", false, "Delete it for good")
	f.Bool("yes", false, "Do not ask before --forget")
	rootCmd.AddCommand(putAwayCmd)
}

func (a putAwayAsked) check() error {
	switch {
	case a.words && a.giveBack || a.words && a.forget || a.giveBack && a.forget:
		return errors.New("use one of --words, --give-back and --forget")
	case (a.to != "" || a.pipeline != "") && !a.giveBack:
		return errors.New("--to and --pipeline go with --give-back")
	case a.pipeline != "" && (a.id != "" || a.to != ""):
		return errors.New("--pipeline goes without an ID and without --to")
	case (a.words || a.forget || a.giveBack && a.pipeline == "") && a.id == "":
		return errors.New("say which item, by its ID or MRN: marmot put-away lists them")
	}
	return nil
}

func (a putAwayAsked) run(ctx context.Context, db *pgxpool.Pool, out io.Writer, p *output.Printer) error {
	repo := asset.NewPostgresRepository(db, noMetrics{})
	said := func(what string) error {
		_, err := fmt.Fprintln(out, what)
		return err
	}
	named := func(err error) error {
		if errors.Is(err, asset.ErrNotPutAway) {
			return fmt.Errorf("nothing is put away under the ID %s", a.id)
		}
		return err
	}
	if strings.HasPrefix(a.id, "mrn:") {
		had, err := repo.ListAllPutAway(ctx, a.id)
		if err != nil {
			return err
		}
		switch len(had) {
		case 0:
			return fmt.Errorf("nothing is put away under the MRN %s", a.id)
		case 1:
			a.id = had[0].ID
		default:
			ids := make([]string, len(had))
			for i, item := range had {
				ids[i] = item.ID
			}
			return fmt.Errorf("several items had that MRN, so use the ID of one: %s", strings.Join(ids, ", "))
		}
	}
	switch {
	case a.forget:
		if err := repo.ForgetPutAway(ctx, a.id); err != nil {
			return named(err)
		}
		return said("What people wrote on it is deleted")
	case a.to != "":
		if err := asset.NewService(repo).GiveTo(ctx, a.id, a.to); err != nil {
			if errors.Is(err, asset.ErrAssetNotFound) {
				return fmt.Errorf("there is no asset with the ID %s", a.to)
			}
			return named(err)
		}
		return said("What people wrote is on " + a.to + " now")
	}
	list, err := repo.ListAllPutAway(ctx, a.id)
	if err != nil {
		return err
	}
	if a.id != "" && len(list) == 0 {
		return named(asset.ErrNotPutAway)
	}
	switch {
	case a.giveBack:
		var ids []string
		for _, item := range list {
			if a.pipeline == "" || slices.ContainsFunc(item.Writers, func(w string) bool { return asset.ParseWriter(w).Pipeline == a.pipeline }) {
				ids = append(ids, item.ID)
			}
		}
		if len(ids) == 0 {
			return fmt.Errorf("nothing is put away that the pipeline %s had sent", a.pipeline)
		}
		freed, err := repo.Free(ctx, ids)
		if err != nil {
			return err
		}
		return said(fmt.Sprintf("The next run that sends it brings it back. Items: %d", freed))
	case a.words:
		words, err := repo.PutAwayWords(ctx, a.id)
		if err != nil {
			return err
		}
		if p.IsRaw() {
			return printPayload(p, words)
		}
		for _, w := range words {
			var row map[string]any
			if err := json.Unmarshal(w.Kept, &row); err != nil {
				return fmt.Errorf("reading what is put away: %w", err)
			}
			text, err := json.MarshalIndent(row, "", "  ")
			if err != nil {
				return err
			}
			// A terminal obeys control characters, which JSON escapes but for these.
			if err := said(w.Table + " " + strings.Map(printable, string(text))); err != nil {
				return err
			}
		}
		return nil
	}
	if p.IsRaw() {
		return printPayload(p, list)
	}
	if len(list) == 0 {
		return said("Nothing is put away")
	}
	t := output.NewTable("ID", "MRN", "REMOVED", "PIPELINE", "ROWS", "ANY PIPELINE")
	for _, item := range list {
		var from []string
		for _, w := range item.Writers {
			if name := asset.ParseWriter(w).Pipeline; name != "" && !slices.Contains(from, name) {
				from = append(from, name)
			}
		}
		freed := ""
		if item.Freed {
			freed = "yes"
		}
		t.AddRow(item.ID, strings.Map(printable, item.MRN), item.RemovedAt.Format(time.DateOnly), strings.Map(printable, strings.Join(from, ", ")), strconv.Itoa(item.Rows), freed)
	}
	p.PrintTable(t)
	return nil
}

// printable drops what a terminal could take for a command.
func printable(r rune) rune {
	if r == '\n' || r >= ' ' && (r < 0x7f || r > 0x9f) {
		return r
	}
	return -1
}

// noMetrics is for a command that is no server and counts nothing.
type noMetrics struct{}

func (noMetrics) RecordSearchQuery(context.Context, string, string)               {}
func (noMetrics) RecordAssetView(context.Context, string, string, string, string) {}
func (noMetrics) RecordDBQuery(context.Context, string, time.Duration, bool)      {}
func (noMetrics) RecordCustomMetrics(context.Context, []metrics.Metric) error     { return nil }
func (noMetrics) WrapDBQuery(_ context.Context, _ string, fn func() error) error  { return fn() }
