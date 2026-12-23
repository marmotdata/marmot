package cmd

import (
	"cmp"
	"fmt"
	"strconv"
	"time"

	"github.com/marmotdata/marmot/internal/cmd/output"
	marmot "github.com/marmotdata/marmot/sdk/go"
	"github.com/spf13/cobra"
)

var modelsUsageCmd = &cobra.Command{
	Use:   "usage",
	Short: "Show what models used and cost in a month",
	Long:  "Show the tokens and cost of a calendar month in UTC, for each model, for each kind of work and for each agent whose results you may read. The other agents are one line.",
	Example: `  marmot models usage
  marmot models usage --month 2026-11`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		month, _ := cmd.Flags().GetString("month")
		if _, err := time.Parse("2006-01", month); month != "" && err != nil {
			return usageError("--month must be a month such as 2026-12")
		}
		c, err := newClient()
		if err != nil {
			return err
		}
		u, err := c.Models.Usage(cmd.Context(), month)
		if err != nil {
			return err
		}
		return printModelUsage(u)
	},
}

func printModelUsage(u *marmot.ModelUsage) error {
	p := getPrinter()
	if p.IsRaw() {
		return p.PrintJSON(u)
	}
	if u.Total == nil || u.Total.Calls == 0 {
		p.PrintMessage("No model was used in %s.", u.Month)
		return nil
	}
	row := func(t *output.Table, name string, calls, in, out int64, cost string) {
		t.AddRow(name, strconv.FormatInt(calls, 10), strconv.FormatInt(in, 10), strconv.FormatInt(out, 10), cost)
	}
	t := output.NewTable("MODEL", "CALLS", "INPUT TOKENS", "OUTPUT TOKENS", "COST")
	for _, m := range u.Connections {
		name := cmp.Or(m.Name, m.ConnectionID)
		switch {
		case m.ConnectionID == "":
			name = "Tests before saving"
		case !m.Connected:
			name += " (no longer connected)"
		}
		row(t, name, m.Calls, m.InputTokens, m.OutputTokens, modelCost(m.CostUsd, m.UnpricedTokens, m.CostStatus))
	}
	row(t, "Total in "+u.Month, u.Total.Calls, u.Total.InputTokens, u.Total.OutputTokens, modelCost(u.Total.CostUsd, u.Total.UnpricedTokens, u.Total.CostStatus))
	p.PrintTable(t)

	t = output.NewTable("USED FOR", "CALLS", "INPUT TOKENS", "OUTPUT TOKENS", "COST")
	for _, w := range u.Uses {
		row(t, w.Use, w.Calls, w.InputTokens, w.OutputTokens, modelCost(w.CostUsd, w.UnpricedTokens, w.CostStatus))
	}
	p.PrintTable(t)

	if len(u.Agents) == 0 && u.OtherAgents.Calls == 0 {
		return nil
	}
	t = output.NewTable("AGENT", "CALLS", "INPUT TOKENS", "OUTPUT TOKENS", "COST")
	for _, a := range u.Agents {
		row(t, a.Name, a.Calls, a.InputTokens, a.OutputTokens, modelCost(a.CostUsd, a.UnpricedTokens, a.CostStatus))
	}
	if o := u.OtherAgents; o.Calls > 0 {
		row(t, "Other agents", o.Calls, o.InputTokens, o.OutputTokens, modelCost(o.CostUsd, o.UnpricedTokens, o.CostStatus))
	}
	p.PrintTable(t)
	return nil
}

// modelCost is a cost for people. A part nobody knows is said to be unknown and never shown as zero.
func modelCost(usd *float64, unpriced int64, status string) string {
	if usd == nil {
		return "unknown"
	}
	cost := fmt.Sprintf("$%.2f", *usd)
	if *usd > 0 && *usd < 0.01 {
		cost = "under $0.01"
	} else if status == "estimated" {
		cost = "about " + cost
	}
	if unpriced > 0 {
		cost += fmt.Sprintf(" plus %d tokens on models with no price", unpriced)
	}
	return cost
}

// modelMonth is the tokens and cost of one model in usage, which is nil when it could not be read.
func modelMonth(usage *marmot.ModelUsage, id string) (tokens, cost string) {
	if usage == nil {
		return "unknown", "unknown"
	}
	for _, u := range usage.Connections {
		if u.ConnectionID == id {
			return strconv.FormatInt(u.InputTokens+u.OutputTokens, 10), modelCost(u.CostUsd, u.UnpricedTokens, u.CostStatus)
		}
	}
	return "0", "none"
}
