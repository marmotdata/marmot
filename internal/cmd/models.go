package cmd

import (
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/marmotdata/marmot/internal/cmd/output"
	marmot "github.com/marmotdata/marmot/sdk/go"
	"github.com/spf13/cobra"
	"golang.org/x/term"
)

var modelsCmd = &cobra.Command{
	Use:   "models",
	Short: "Manage the language models Ask Marmot and agents use",
}

var modelsListCmd = &cobra.Command{
	Use:   "list",
	Short: "List connected models",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		p := getPrinter()
		c, err := newClient()
		if err != nil {
			return err
		}
		all, err := c.Models.List(cmd.Context())
		if err != nil {
			return err
		}
		if p.IsRaw() {
			return p.PrintJSON(all)
		}
		if len(all) == 0 {
			p.PrintMessage("No models connected. Add one with marmot models add.")
			return nil
		}
		usage, err := c.Models.Usage(cmd.Context(), "")
		if err != nil {
			fmt.Fprintf(os.Stderr, "What the models used this month could not be read: %v\n", err)
		}
		t := output.NewTable("ID", "NAME", "PROTOCOL", "MODEL", "LOCATION", "CONTEXT", "SOURCE", "LAST TEST", "TOKENS THIS MONTH", "COST THIS MONTH")
		for _, m := range all {
			tokens, cost := modelMonth(usage, m.ID)
			t.AddRow(m.ID, m.Name, string(m.Protocol), m.Model, modelLocation(m), strconv.FormatInt(m.ContextTokens, 10), modelSource(m), modelLastTest(m), tokens, cost)
		}
		p.PrintTable(t)
		for _, m := range all {
			if m.NameConflict {
				p.PrintMessage("%s", nameConflict(m))
			}
		}
		d, err := c.Models.Defaults(cmd.Context())
		if err != nil {
			return err
		}
		for _, u := range []struct{ use, id string }{{"chat", d.ChatInUseID}, {"agents", d.TasksInUseID}} {
			if u.id == "" {
				p.PrintMessage("No model answers for %s. Choose a default with marmot models defaults set --%s <name>.", u.use, u.use)
			}
		}
		return nil
	},
}

var modelsGetCmd = &cobra.Command{
	Use:   "get <name|id>",
	Short: "Get a model's settings",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		c, err := newClient()
		if err != nil {
			return err
		}
		m, err := findModel(cmd, c, args[0])
		if err != nil {
			return err
		}
		return printModel(m)
	},
}

var modelsAddCmd = &cobra.Command{
	Use:   "add",
	Short: "Connect a model",
	Long: `Connect a model.

The model's API key is never a flag value, because that would leave it in the shell's history and the process list. Give it with --key-stdin, --key-env or --key-prompt, or leave it out for a server that needs none. The global --api-key flag is the key for Marmot itself.`,
	Example: `  marmot models add --name Local --base-url http://localhost:11434/v1 --model <model> --context-tokens 32768 --location local --test
  marmot models add --name Hosted --base-url https://api.example.com/v1 --model <model> --context-tokens 200000 --location external --key-prompt`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		for _, flag := range []string{"name", "model", "context-tokens"} {
			if !cmd.Flags().Changed(flag) {
				return usageError("--%s is required", flag)
			}
		}
		in := marmot.ModelConnectionInput{Protocol: "openai"}
		if err := applyModelFlags(cmd, &in); err != nil {
			return err
		}
		c, err := newClient()
		if err != nil {
			return err
		}
		if err := applyLocation(cmd, c, &in, nil); err != nil {
			return err
		}
		if err := testBeforeSaving(cmd, c, in, ""); err != nil {
			return err
		}
		m, err := c.Models.Create(cmd.Context(), in)
		if err != nil {
			return err
		}
		return printModel(m)
	},
}

var modelsEditCmd = &cobra.Command{
	Use:   "edit <name|id>",
	Short: "Change a model's settings",
	Long: `Change a model's settings. Only the flags given change anything, and the stored API key is kept unless a --key flag replaces it or --clear-key removes it. A new base URL or protocol needs the key again. A model that moves to another address needs its location again too, because the old one says nothing about the new address.

The model's API key is never a flag value. Give it with --key-stdin, --key-env or --key-prompt. The global --api-key flag is the key for Marmot itself.`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		c, err := newClient()
		if err != nil {
			return err
		}
		m, err := findModel(cmd, c, args[0])
		if err != nil {
			return err
		}
		if err := refuseReadOnlyModel(m); err != nil {
			return err
		}
		in := marmot.ModelConnectionInput{
			Name: m.Name, Protocol: m.Protocol, BaseURL: m.BaseURL, Model: m.Model,
			ContextTokens: m.ContextTokens, MaxOutputTokens: m.MaxOutputTokens, Effort: m.Effort,
			InputPricePerMtok: m.InputPricePerMtok, OutputPricePerMtok: m.OutputPricePerMtok, CachedInputPricePerMtok: m.CachedInputPricePerMtok,
			Location: m.Location,
		}
		if err := applyModelFlags(cmd, &in); err != nil {
			return err
		}
		if in.ClearAPIKey, _ = cmd.Flags().GetBool("clear-key"); in.ClearAPIKey && in.APIKey != "" {
			return usageError("--clear-key removes the stored key, so it cannot be used with a flag that sets a new one")
		}
		if err := applyLocation(cmd, c, &in, m); err != nil {
			return err
		}
		if err := testBeforeSaving(cmd, c, in, m.ID); err != nil {
			return err
		}
		m, err = c.Models.Update(cmd.Context(), m.ID, in)
		if err != nil {
			return err
		}
		return printModel(m)
	},
}

var modelsTestCmd = &cobra.Command{
	Use:   "test <name|id>",
	Short: "Send a model one short message to check the connection",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		p := getPrinter()
		c, err := newClient()
		if err != nil {
			return err
		}
		m, err := findModel(cmd, c, args[0])
		if err != nil {
			return err
		}
		res, err := c.Models.Test(cmd.Context(), m.ID)
		if err != nil {
			return err
		}
		if p.IsRaw() {
			if err := p.PrintJSON(res); err != nil {
				return err
			}
		} else if res.OK {
			printModelTest(os.Stdout, res)
		}
		if !res.OK {
			return fmt.Errorf("the test of %s failed: %s", m.Name, res.Message)
		}
		return nil
	},
}

var modelsDeleteCmd = &cobra.Command{
	Use:   "delete <name|id>",
	Short: "Delete a model connection",
	Args:  cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		c, err := newClient()
		if err != nil {
			return err
		}
		m, err := findModel(cmd, c, args[0])
		if err != nil {
			return err
		}
		if err := refuseReadOnlyModel(m); err != nil {
			return err
		}
		if err := confirm(cmd, fmt.Sprintf("Delete model %s? Ask Marmot and agents stop using it, and a default that names it needs choosing again.", m.Name)); err != nil {
			return err
		}
		if err := c.Models.Delete(cmd.Context(), m.ID); err != nil {
			return err
		}
		fmt.Printf("Model %s deleted.\n", m.Name)
		return nil
	},
}

var modelsDefaultsCmd = &cobra.Command{
	Use:   "defaults",
	Short: "Show or set the default models for chat and agents",
}

var modelsDefaultsShowCmd = &cobra.Command{
	Use:   "show",
	Short: "Show the default models",
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		c, err := newClient()
		if err != nil {
			return err
		}
		d, err := c.Models.Defaults(cmd.Context())
		if err != nil {
			return err
		}
		return printModelDefaults(cmd, c, d)
	},
}

var modelsDefaultsSetCmd = &cobra.Command{
	Use:   "set",
	Short: "Set the default models",
	Long:  `Set the default model for chat, for agents and for deciding on changes in an agent's run, by name or id. Only the flags given change anything. An empty value, such as --chat "", chooses none, and with none for --planning the run's own model decides.`,
	Args:  cobra.NoArgs,
	RunE: func(cmd *cobra.Command, args []string) error {
		if !cmd.Flags().Changed("chat") && !cmd.Flags().Changed("agents") && !cmd.Flags().Changed("planning") {
			return usageError("give --chat, --agents or --planning")
		}
		c, err := newClient()
		if err != nil {
			return err
		}
		current, err := c.Models.Defaults(cmd.Context())
		if err != nil {
			return err
		}
		want := marmot.ModelDefaults{ChatModelID: current.ChatModelID, TasksModelID: current.TasksModelID}
		if cmd.Flags().Changed("planning") {
			want.PlanningModelID = new(string)
		}
		for flag, id := range map[string]*string{"chat": &want.ChatModelID, "agents": &want.TasksModelID, "planning": want.PlanningModelID} {
			if !cmd.Flags().Changed(flag) {
				continue
			}
			ref, _ := cmd.Flags().GetString(flag)
			if ref == "" {
				*id = ""
				continue
			}
			m, err := findModel(cmd, c, ref)
			if err != nil {
				return err
			}
			*id = m.ID
		}
		d, err := c.Models.SetDefaults(cmd.Context(), want)
		if err != nil {
			return err
		}
		return printModelDefaults(cmd, c, d)
	},
}

func nameConflict(m *marmot.ModelConnection) string {
	return fmt.Sprintf("The configuration also names a model %s, and the name means that one. Use %s for the one added in Marmot, and rename or delete it.", m.Name, m.ID)
}

// findModel returns the model with ref as its id or, ignoring case, its name. A name the configuration uses means its model.
func findModel(cmd *cobra.Command, c *marmot.Client, ref string) (*marmot.ModelConnection, error) {
	all, err := c.Models.List(cmd.Context())
	if err != nil {
		return nil, err
	}
	var named *marmot.ModelConnection
	for _, m := range all {
		if m.ID == ref {
			return m, nil
		}
		if strings.EqualFold(m.Name, strings.TrimSpace(ref)) && !m.NameConflict {
			named = m
		}
	}
	if named == nil {
		return nil, withExitCode(ExitNotFound, fmt.Errorf("no model has the name or id %q; run marmot models list to see them", ref))
	}
	return named, nil
}

func refuseReadOnlyModel(m *marmot.ModelConnection) error {
	if !m.ReadOnly {
		return nil
	}
	return withExitCode(ExitInvalid, fmt.Errorf("%s comes from Marmot's configuration, so change it in the server's configuration file or environment variables and restart Marmot", m.Name))
}

// applyModelFlags copies the flags that were given into in.
func applyModelFlags(cmd *cobra.Command, in *marmot.ModelConnectionInput) error {
	f := cmd.Flags()
	for flag, field := range map[string]*string{"name": &in.Name, "base-url": &in.BaseURL, "model": &in.Model, "effort": &in.Effort, "location": &in.Location} {
		if f.Changed(flag) {
			*field, _ = f.GetString(flag)
		}
	}
	if f.Changed("protocol") {
		protocol, _ := f.GetString("protocol")
		if protocol != "openai" && protocol != "anthropic" {
			return usageError("--protocol must be openai or anthropic")
		}
		in.Protocol = marmot.ModelProtocol(protocol)
	}
	if err := oneOf(cmd, "location", modelLocations); err != nil {
		return err
	}
	if err := oneOf(cmd, "private-data", []string{"allowed", "withheld"}); err != nil {
		return err
	}
	if f.Changed("private-data") {
		chosen, _ := f.GetString("private-data")
		in.PrivateData = &chosen
	}
	for flag, field := range map[string]*int64{"context-tokens": &in.ContextTokens, "max-output-tokens": &in.MaxOutputTokens} {
		if f.Changed(flag) {
			*field, _ = f.GetInt64(flag)
		}
	}
	for flag, field := range map[string]**float64{"input-price": &in.InputPricePerMtok, "output-price": &in.OutputPricePerMtok, "cached-input-price": &in.CachedInputPricePerMtok} {
		if f.Changed(flag) {
			price, _ := f.GetFloat64(flag)
			*field = &price
		}
	}
	if force, _ := f.GetBool("force"); force && !f.Changed("test") {
		return usageError("--force saves a model whose test failed, so use it with --test")
	}
	key, err := readModelKey(cmd)
	if err != nil {
		return err
	}
	in.APIKey = key
	return nil
}

// oneOf refuses a flag that was given with a value it does not take.
func oneOf(cmd *cobra.Command, flag string, values []string) error {
	given, _ := cmd.Flags().GetString(flag)
	if cmd.Flags().Changed(flag) && !slices.Contains(values, given) {
		return usageError("--%s must be %s or %s", flag, strings.Join(values[:len(values)-1], ", "), values[len(values)-1])
	}
	return nil
}

// readModelKey returns the model's API key from the place the flags name, or an empty key when they name none. No error repeats what was given, in case the key itself was typed where a variable's name belongs.
func readModelKey(cmd *cobra.Command) (string, error) {
	stdin, _ := cmd.Flags().GetBool("key-stdin")
	prompt, _ := cmd.Flags().GetBool("key-prompt")
	switch {
	case stdin:
		data, err := io.ReadAll(io.LimitReader(cmd.InOrStdin(), 64<<10))
		if err != nil {
			return "", fmt.Errorf("reading the API key from standard input: %w", err)
		}
		return givenKey(string(data), "standard input held no API key; pipe the key in, or leave out --key-stdin for a server that needs none")
	case cmd.Flags().Changed("key-env"):
		name, _ := cmd.Flags().GetString("key-env")
		return givenKey(os.Getenv(name), "the environment variable named by --key-env is not set or is empty; give a variable's name, not the key itself, and export it first")
	case prompt:
		fd := int(os.Stdin.Fd())
		if !term.IsTerminal(fd) {
			return "", usageError("--key-prompt needs a terminal; use --key-stdin or --key-env")
		}
		fmt.Fprint(os.Stderr, "API key: ")
		data, err := term.ReadPassword(fd)
		fmt.Fprintln(os.Stderr)
		if err != nil {
			return "", errors.New("the API key could not be read from the terminal; use --key-stdin or --key-env")
		}
		return givenKey(string(data), "no API key was entered; leave out --key-prompt for a server that needs none")
	}
	return "", nil
}

func givenKey(key, missing string) (string, error) {
	if key = strings.TrimSpace(key); key == "" {
		return "", usageError("%s", missing)
	}
	return key, nil
}

// testBeforeSaving tests in when --test is given. A failed test stops the save unless --force is given too. The result goes to standard error, so -o json still prints only the saved model.
func testBeforeSaving(cmd *cobra.Command, c *marmot.Client, in marmot.ModelConnectionInput, id string) error {
	if test, _ := cmd.Flags().GetBool("test"); !test {
		return nil
	}
	fmt.Fprintln(os.Stderr, "Testing the connection. A local server may load the model first, which can take a minute or two.")
	res, err := c.Models.TestInput(cmd.Context(), marmot.TestModelRequest{
		ID: id, Name: in.Name, Protocol: in.Protocol, BaseURL: in.BaseURL, Model: in.Model,
		ContextTokens: in.ContextTokens, MaxOutputTokens: in.MaxOutputTokens, Effort: in.Effort,
		InputPricePerMtok: in.InputPricePerMtok, OutputPricePerMtok: in.OutputPricePerMtok, CachedInputPricePerMtok: in.CachedInputPricePerMtok,
		Location: in.Location, PrivateData: in.PrivateData,
		APIKey: in.APIKey, ClearAPIKey: in.ClearAPIKey,
	})
	if err != nil {
		return err
	}
	if res.OK {
		printModelTest(os.Stderr, res)
		return nil
	}
	if force, _ := cmd.Flags().GetBool("force"); force {
		fmt.Fprintf(os.Stderr, "The test failed: %s\nSaving anyway because of --force.\n", res.Message)
		return nil
	}
	return fmt.Errorf("the test failed, so nothing was saved: %s\nCorrect the settings, or add --force to save them anyway", res.Message)
}

func printModelTest(w io.Writer, res *marmot.ModelTestResult) {
	fmt.Fprintf(w, "%s (%d ms)\n", res.Message, res.LatencyMs)
	if res.Warning != "" {
		fmt.Fprintf(w, "Warning: %s\n", res.Warning)
	}
}

func modelSource(m *marmot.ModelConnection) string {
	if m.ReadOnly {
		return "configuration"
	}
	return "marmot"
}

func modelLastTest(m *marmot.ModelConnection) string {
	switch {
	case m.LastTestAt == "":
		return "not tested"
	case m.LastTestOK:
		return "passed"
	}
	return "failed"
}

func printModel(m *marmot.ModelConnection) error {
	p := getPrinter()
	if p.IsRaw() {
		return p.PrintJSON(m)
	}
	t := output.NewTable("FIELD", "VALUE")
	t.AddRow("ID", m.ID)
	t.AddRow("Name", m.Name)
	t.AddRow("Source", modelSource(m))
	t.AddRow("Protocol", string(m.Protocol))
	t.AddRow("Base URL", m.BaseURL)
	t.AddRow("Model", m.Model)
	location := modelLocation(m)
	if m.Location == "" && m.LocationSuggested != "" {
		location += fmt.Sprintf(", so it counts as external; Marmot suggests %s, because %s", m.LocationSuggested, m.LocationReason)
	}
	t.AddRow("Location", location)
	if m.PrivateData != "" {
		t.AddRow("Private data", m.PrivateData)
	}
	t.AddRow("Context tokens", strconv.FormatInt(m.ContextTokens, 10))
	if m.MaxOutputTokens > 0 {
		t.AddRow("Maximum output tokens", strconv.FormatInt(m.MaxOutputTokens, 10))
	}
	if m.Effort != "" {
		t.AddRow("Effort", m.Effort)
	}
	for _, row := range modelPrices(m) {
		t.AddRow(row[0], row[1])
	}
	if w := m.WorkloadIdentity; w != nil {
		t.AddRow("Signs in with", "a workload identity, without an API key")
		for _, row := range [][2]string{
			{"Federation rule", w.FederationRuleID}, {"Organisation", w.OrganizationID}, {"Service account", w.ServiceAccountID},
			{"Workspace", w.WorkspaceID}, {"Identity token file", w.IdentityTokenPath},
		} {
			if row[1] != "" {
				t.AddRow(row[0], row[1])
			}
		}
	} else {
		t.AddRow("API key", modelKey(m))
	}
	t.AddRow("Agents that name it", strconv.FormatInt(m.AgentCount, 10))
	t.AddRow("Last test", strings.TrimSpace(modelLastTest(m)+" "+m.LastTestAt))
	if m.LastTestMessage != "" {
		t.AddRow("Last test result", m.LastTestMessage)
	}
	p.PrintTable(t)
	if m.NameConflict {
		p.PrintMessage("%s", nameConflict(m))
	}
	return nil
}

// modelKey says whether a model has a key and where the configuration takes it from, never the key.
func modelKey(m *marmot.ModelConnection) string {
	switch {
	case !m.HasAPIKey:
		return "none"
	case m.APIKeySource == nil:
		return "set (never shown)"
	}
	switch m.APIKeySource.Type {
	case "env":
		return "set, from the environment variable " + m.APIKeySource.Name
	case "file":
		return "set, from the file " + m.APIKeySource.Name
	}
	return "set, in the configuration file"
}

func printModelDefaults(cmd *cobra.Command, c *marmot.Client, d *marmot.ModelDefaultsState) error {
	p := getPrinter()
	if p.IsRaw() {
		return p.PrintJSON(d)
	}
	all, err := c.Models.List(cmd.Context())
	if err != nil {
		return err
	}
	t := output.NewTable("USED FOR", "MODEL", "SET IN")
	names := map[string]string{}
	for _, m := range all {
		names[m.ID] = m.Name
	}
	for _, row := range []struct {
		use, id, inUse      string
		fromConfig, removed bool
	}{
		{"chat", d.ChatModelID, d.ChatInUseID, d.ChatFromConfig, d.ChatRemoved},
		{"agents", d.TasksModelID, d.TasksInUseID, d.TasksFromConfig, d.TasksRemoved},
		{"planning", d.PlanningModelID, "", d.PlanningFromConfig, d.PlanningRemoved},
	} {
		name, source := names[row.id], "marmot"
		switch {
		case row.fromConfig:
			source = "configuration"
		case row.id == "":
			name, source = "none", "not set"
			if row.use == "planning" {
				name = "the run's own model"
			}
			if row.removed {
				source = "not set, the model chosen before is no longer connected"
			}
			if row.inUse != "" {
				name = names[row.inUse] + " (the only model)"
			}
		}
		t.AddRow(row.use, name, source)
	}
	p.PrintTable(t)
	return nil
}

func addModelFlags(cmd *cobra.Command, defaultProtocol string) {
	f := cmd.Flags()
	f.String("name", "", "Name people pick the model by")
	f.String("protocol", defaultProtocol, "The API it speaks: openai (OpenAI-compatible, as most do) or anthropic (Anthropic-compatible)")
	f.String("base-url", "", "Where the API starts, such as http://localhost:11434/v1; with --protocol anthropic it can be left out for Anthropic's own API")
	f.String("model", "", "The model's name as the server knows it")
	f.Int64("context-tokens", 0, "The model's context window in tokens")
	f.Int64("max-output-tokens", 0, "Most tokens in one reply; 0 uses Marmot's default")
	f.String("effort", "", "How much the model reasons: low, medium or high, and xhigh or max for anthropic")
	f.Float64("input-price", 0, "US dollars per million input tokens, if not the list price")
	f.Float64("output-price", 0, "US dollars per million output tokens, if not the list price")
	f.Float64("cached-input-price", 0, "US dollars per million input tokens read from the provider's cache, if not the list price")
	f.String("location", "", "Where the model runs: local (hardware you control), private (a provider under your own contract) or external")
	f.String("private-data", "", "Whether the model may be sent personal and confidential data and what tools return: allowed or withheld; left out, the location decides")
	f.Bool("key-stdin", false, "Read the model's API key from standard input")
	f.String("key-env", "", "Name of the environment variable that holds the model's API key")
	f.Bool("key-prompt", false, "Ask for the model's API key without showing it")
	f.Bool("test", false, "Test the connection first and save only if it works")
	f.Bool("force", false, "With --test, save even if the test fails")
	cmd.MarkFlagsMutuallyExclusive("key-stdin", "key-env", "key-prompt")
}

func init() {
	addModelFlags(modelsAddCmd, "openai")
	addModelFlags(modelsEditCmd, "")
	modelsEditCmd.Flags().Bool("clear-key", false, "Remove the stored API key")
	modelsDeleteCmd.Flags().BoolP("yes", "y", false, "Skip confirmation prompt")
	modelsDefaultsSetCmd.Flags().String("chat", "", "Name or id of the default model for chat")
	modelsDefaultsSetCmd.Flags().String("agents", "", "Name or id of the default model for agents")
	modelsDefaultsSetCmd.Flags().String("planning", "", "Name or id of the model that decides on changes in an agent's run")
	modelsUsageCmd.Flags().String("month", "", "Month as YYYY-MM; the current one when left out")
	modelsSensitiveSetCmd.Flags().String("allowed", "", "Models sensitive data may go to: per_model (the default, as set for each model), local_private, local or any")
	modelsSensitiveSetCmd.Flags().String("untraced", "", "What cannot be traced to the catalog: sensitive (the default) or allowed, which lets it go to every model")
	modelsSensitiveSetCmd.Flags().String("continue-on", "", "Name or id of the model to go on with when the one in use may not receive something; empty stops instead")

	modelsDefaultsCmd.AddCommand(modelsDefaultsShowCmd, modelsDefaultsSetCmd)
	modelsSensitiveCmd.AddCommand(modelsSensitiveShowCmd, modelsSensitiveSetCmd)
	modelsCmd.AddCommand(modelsUsageCmd, modelsSensitiveCmd, modelsListCmd, modelsGetCmd, modelsAddCmd, modelsEditCmd, modelsTestCmd, modelsDeleteCmd, modelsDefaultsCmd)
	rootCmd.AddCommand(modelsCmd)
}

// modelPrices are the rows that say what m costs per million tokens: the prices somebody entered, or else the ones Marmot knows, with where they are from.
func modelPrices(m *marmot.ModelConnection) [][2]string {
	in, out, cached, from := m.InputPricePerMtok, m.OutputPricePerMtok, m.CachedInputPricePerMtok, ""
	d := m.DefaultPrices
	if in == nil && out == nil && cached == nil {
		if d == nil {
			return [][2]string{{"Price", "unknown"}}
		}
		in, out, from = &d.InputPricePerMtok, &d.OutputPricePerMtok, " (runs locally)"
		if d.Source == "list" {
			from = fmt.Sprintf(" (list price of %s)", d.ReadOn)
			if d.CachedInputPricePerMtok > 0 {
				cached = &d.CachedInputPricePerMtok
			}
		}
	}
	price := func(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }
	var rows [][2]string
	for _, p := range []struct {
		name  string
		price *float64
	}{{"Input price", in}, {"Output price", out}, {"Cached input price", cached}} {
		if p.price != nil {
			rows = append(rows, [2]string{p.name, price(*p.price) + from})
		}
	}
	if from != "" && d.LongPrompt != nil {
		rows = append(rows, [2]string{"Long prompts", fmt.Sprintf("over %d tokens, %s times the input and %s times the output price", d.LongPrompt.AboveTokens, price(d.LongPrompt.InputTimes), price(d.LongPrompt.OutputTimes))})
	}
	return rows
}
