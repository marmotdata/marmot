package cmd

import (
	"cmp"

	"github.com/marmotdata/marmot/internal/cmd/output"
	marmot "github.com/marmotdata/marmot/sdk/go"
	"github.com/spf13/cobra"
)

var modelsSensitiveCmd = &cobra.Command{
	Use:   "sensitive-data",
	Short: "Show or set which models may receive sensitive data",
}

var modelsSensitiveShowCmd = &cobra.Command{
	Use:   "show",
	Short: "Show which models may receive sensitive data",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		c, err := newClient()
		if err != nil {
			return err
		}
		st, err := c.Models.SensitiveData(cmd.Context())
		if err != nil {
			return err
		}
		return printSensitiveData(cmd, c, st)
	},
}

var modelsSensitiveSetCmd = &cobra.Command{
	Use:   "set",
	Short: "Set which models may receive sensitive data",
	Long: `Set which models may receive sensitive data. Only the flags given change anything.

Rows from tables the catalog marks as personal or confidential are sensitive. So is what Marmot cannot trace to the catalog, such as what a tool returned, unless --untraced is allowed.`,
	Example: `  marmot models sensitive-data set --allowed local --continue-on "Local GPU"
  marmot models sensitive-data set --untraced allowed`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		f := cmd.Flags()
		if !f.Changed("allowed") && !f.Changed("untraced") && !f.Changed("continue-on") {
			return usageError("give --allowed, --untraced or --continue-on")
		}
		if err := oneOf(cmd, "allowed", []string{"per_model", "local_private", "local", "any"}); err != nil {
			return err
		}
		if err := oneOf(cmd, "untraced", []string{"sensitive", "allowed"}); err != nil {
			return err
		}
		c, err := newClient()
		if err != nil {
			return err
		}
		now, err := c.Models.SensitiveData(cmd.Context())
		if err != nil {
			return err
		}
		in := marmot.ModelSensitiveDataRequest{Allowed: now.Allowed, Untraced: now.Untraced, ContinueOn: now.ContinueOn}
		if f.Changed("allowed") {
			in.Allowed, _ = f.GetString("allowed")
		}
		if f.Changed("untraced") {
			in.Untraced, _ = f.GetString("untraced")
		}
		if f.Changed("continue-on") {
			in.ContinueOn = ""
			if ref, _ := f.GetString("continue-on"); ref != "" {
				m, err := findModel(cmd, c, ref)
				if err != nil {
					return err
				}
				in.ContinueOn = m.ID
			}
		}
		st, err := c.Models.SetSensitiveData(cmd.Context(), in)
		if err != nil {
			return err
		}
		return printSensitiveData(cmd, c, st)
	},
}

func printSensitiveData(cmd *cobra.Command, c *marmot.Client, st *marmot.ModelSensitiveDataState) error {
	p := getPrinter()
	if p.IsRaw() {
		return p.PrintJSON(st)
	}
	continueOn := "none, stop and say why"
	if st.ContinueOn != "" {
		all, err := c.Models.List(cmd.Context())
		if err != nil {
			return err
		}
		continueOn = st.ContinueOn
		for _, m := range all {
			if m.ID == st.ContinueOn {
				continueOn = m.Name
			}
		}
		switch {
		case st.ContinueOnRemoved:
			continueOn += " (no longer connected, so Marmot stops instead)"
		case st.ContinueOnNotAllowed:
			continueOn += " (may not receive sensitive data, so Marmot stops instead)"
		}
	}
	source := func(fromConfig bool) string {
		switch {
		case fromConfig:
			return "configuration"
		case !st.Chosen:
			return "not set"
		}
		return "marmot"
	}
	allowed := map[string]string{"per_model": "as set for each model", "local_private": "local and private models", "local": "local models only", "any": "every model it is not withheld from"}
	untraced := map[string]string{"sensitive": "counts as sensitive", "allowed": "may go to every model"}
	t := output.NewTable("SETTING", "VALUE", "SET IN")
	t.AddRow("Sensitive data may go to", cmp.Or(allowed[st.Allowed], st.Allowed), source(st.AllowedFromConfig))
	t.AddRow("Data that cannot be traced", cmp.Or(untraced[st.Untraced], st.Untraced), source(st.UntracedFromConfig))
	t.AddRow("Continue on", continueOn, source(st.ContinueOnFromConfig))
	p.PrintTable(t)
	return nil
}
