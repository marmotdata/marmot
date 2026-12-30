package cmd

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/marmotdata/marmot/internal/localrunner"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/pluginserve"
	"github.com/marmotdata/marmot/pkg/config"
)

const (
	apiServeEnrol = "/api/v1/query/serve/enrol"
	// queryableKey marks a run whose plugin answers queries under --serve. It is Marmot's setting, so it is removed before the config reaches the plugin.
	queryableKey = "queryable"
	// serveInstanceIdleTTL is how long an unused local plugin process is kept between queries.
	serveInstanceIdleTTL = 5 * time.Minute
	// serveDrain is how long queries and tools already running may take to finish once the process is asked to stop. Kubernetes kills what is still there after thirty.
	serveDrain = 20 * time.Second
)

var (
	serve               bool
	serveCAFingerprints []string
	servePolicyFile     string
	serveAuditLogFile   string
	serveAllowTools     bool
	verifyWithDatabase  bool
)

// serveFlagsHelp documents the serving flags and the policy file, in the help of the command that takes them.
const serveFlagsHelp = `With --serve, the process stays running after ingesting and answers Marmot's queries for the run marked queryable: true.

  --ca-fingerprint sha256:<hex>   Check Marmot's serving CA before first trusting it. Repeatable;
                                  copy the values from 'marmot admin serve-keys'.
  --policy <file.yaml>            This process's own limits on what Marmot may run here.
  --audit-log <path>              Append a hash-chained JSON line per query served or refused;
                                  check it with 'marmot ingest verify-audit-log <path>'.
  --allow-tools                 Also serve plugin tools and run triggers, each only if the policy
                                  names it. Needs --audit-log: a tool's intent is written there
                                  before it runs.

A policy file names each source this process may serve. Once a policy is given, a source it does
not name is refused, and unknown keys are an error:

  sources:
    warehouse:
      query: true            # default true; false refuses every plan and execute
      max_rows: 5000         # optional ceiling; a signed row limit above it is lowered to it
      actors: ["user:alice", "task:*"]   # optional allow-list of the signed actor; * matches anything
      origins: ["task_run:*"]            # optional allow-list of what caused the query; tools only ever come from task runs

Tools are refused unless --allow-tools is given and the policy names each one. Rules on an
tool only narrow what the plugin's manifest allows; a constrained parameter must be given:

  sources:
    prod-cluster:
      query: false
      manifest: sha256:<hex>   # optional; refuse tools if the plugin's manifest changes
      tools:
        rollout_restart: {}
        scale:
          approvals: 1           # people who must approve each execute; default 1, at most 2
          params:
            namespace: {values: [payments, checkout]}
            replicas: {min: 1, max: 10}
        workload_status: {}    # a read: never needs approval
      triggers:                # only these run, with these parameters; Marmot only receives events
        workload_unhealthy:
          params: {kinds: [deployment], namespaces: [payments], conditions: [crash_looping]}
          cooldown: 30m

A write runs only with an approval Marmot signed with its approval key, pinned
from enrolment like the query signing keys, and checked here: the signature,
the expiry and enough distinct approvers. Approvals are Marmot-signed, which
this process logs at start and states on every receipt:

  approvals:
    trust: marmot          # the only mode today; oidc is planned
    max_age: 15m
    key_fingerprint: sha256:<from marmot admin serve-keys>   # optional
    sole_admin: false      # true lets one admin approve a tool of the highest risk when nobody else may
    standing: false        # true accepts an approval given in advance for one tool on one target until a date`

// serveSettings reads the serving flags before anything is ingested, so a bad fingerprint, policy or audit log path fails at once rather than after a long ingestion.
type serveSettings struct {
	fingerprints []string
	policy       *pluginserve.Policy
	auditLog     *pluginserve.AuditLog
}

func loadServeSettings() (*serveSettings, error) {
	settings := &serveSettings{}
	for _, raw := range serveCAFingerprints {
		fp, err := pluginserve.ParseCAFingerprint(raw)
		if err != nil {
			return nil, err
		}
		settings.fingerprints = append(settings.fingerprints, fp)
	}
	if servePolicyFile != "" {
		policy, err := pluginserve.LoadPolicy(servePolicyFile)
		if err != nil {
			return nil, err
		}
		settings.policy = policy
	}
	if serveAllowTools && serveAuditLogFile == "" {
		return nil, errors.New("--allow-tools needs --audit-log: no tool runs unless its intent is written down first")
	}
	if serveAuditLogFile != "" {
		auditLog, err := pluginserve.OpenAuditLog(serveAuditLogFile)
		if err != nil {
			return nil, err
		}
		settings.auditLog = auditLog
	}
	return settings, nil
}

// serveOnlyFlagsSet reports a serving flag given without --serve, which would otherwise be silently ignored.
func serveOnlyFlagsSet() bool {
	return len(serveCAFingerprints) > 0 || servePolicyFile != "" || serveAuditLogFile != "" || serveAllowTools
}

var verifyAuditLogCmd = &cobra.Command{
	Use:   "verify-audit-log <file or directory>",
	Short: "Check that a serving process's audit log has not been changed",
	Long: `Checks that every line of an audit log written with --audit-log follows from the one before it. A changed or removed line breaks the chain at the line after it, which is reported. Lines removed from the end leave no break; compare the log with the receipts Marmot records for each query to catch those.

Given the local runner's audit directory it checks every file there and that each follows from the one before it. With --with-database it also reports files that are missing or cut short, by the last line of each that Marmot's database recorded.`,
	Args: cobra.ExactArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		info, err := os.Stat(args[0])
		if err != nil {
			return fmt.Errorf("reading the audit log: %w", err)
		}
		if info.IsDir() {
			return verifyAuditDir(cmd.Context(), cmd.OutOrStdout(), args[0])
		}
		if verifyWithDatabase {
			return errors.New("--with-database checks the local runner's audit directory, not a single file")
		}
		n, err := pluginserve.VerifyAuditLog(args[0])
		if err != nil {
			return err
		}
		_, err = fmt.Fprintf(cmd.OutOrStdout(), "%s checked\n%s. %s, so compare it with the receipts in Query audit\n", counted(n, "line"), auditIntact, auditEndUnseen)
		return err
	},
}

// verifyAuditDir checks the local runner's audit files as one chain.
func verifyAuditDir(ctx context.Context, out io.Writer, dir string) error {
	var known []pluginserve.AuditFile
	if verifyWithDatabase {
		cfg, err := config.Load(cfgFile)
		if err != nil {
			return fmt.Errorf("loading the server's configuration: %w", err)
		}
		conn, err := pgx.Connect(ctx, cfg.BuildDSN())
		if err != nil {
			return fmt.Errorf("connecting to Marmot's database: %w", err)
		}
		defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
		if known, err = localrunner.AuditFiles(ctx, conn); err != nil {
			return err
		}
	}
	chain, err := pluginserve.VerifyAuditChain(dir, known)
	if err != nil {
		return err
	}
	if _, err := fmt.Fprintf(out, "%s in %s checked\n", counted(chain.Lines, "line"), counted(chain.Files, "file")); err != nil {
		return err
	}
	if len(chain.Problems) > 0 {
		return fmt.Errorf("%w:\n  %s", pluginserve.ErrAuditChainBroken, strings.Join(chain.Problems, "\n  "))
	}
	if verifyWithDatabase {
		_, err = fmt.Fprintf(out, "%s and matches what the database recorded\n", auditIntact)
	} else {
		_, err = fmt.Fprintf(out, "%s. %s; --with-database finds those\n", auditIntact, auditEndUnseen)
	}
	return err
}

// auditIntact is what verify-audit-log says when it found nothing wrong, followed by auditEndUnseen when only the files were checked.
const (
	auditIntact    = "The audit log is intact"
	auditEndUnseen = "Lines removed from its end do not show here"
)

// counted writes a number with its noun, in the singular for one.
func counted(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}

func init() {
	ingestCmd.Flags().StringArrayVar(&serveCAFingerprints, "ca-fingerprint", nil, "With --serve, a SHA-256 fingerprint (sha256:<hex>) of a CA Marmot's first enrolment must include; repeatable")
	ingestCmd.Flags().StringVar(&servePolicyFile, "policy", "", "With --serve, a YAML policy limiting what this process serves")
	ingestCmd.Flags().StringVar(&serveAuditLogFile, "audit-log", "", "With --serve, append a hash-chained JSON line per query to this file")
	ingestCmd.Flags().BoolVar(&serveAllowTools, "allow-tools", false, "With --serve, also serve the plugin tools the policy names; needs --audit-log")
	ingestCmd.Long = serveFlagsHelp
	verifyAuditLogCmd.Flags().BoolVar(&verifyWithDatabase, "with-database", false, "With a directory, also compare it with what Marmot's database recorded, using the server's configuration")
	ingestCmd.AddCommand(verifyAuditLogCmd, localRunnerCmd)
}

// localRunnerCmd is the process the server starts to run plugin tools. Execute hands over before any command runs, so it reads none of the CLI's configuration; the command is registered so the name is taken and says what it is when someone runs it by hand.
var localRunnerCmd = &cobra.Command{
	Use:    localrunner.CommandName,
	Short:  "Run plugin tools for the Marmot that started it (used by Marmot itself)",
	Hidden: true,
	RunE: func(*cobra.Command, []string) error {
		return errors.New("this command is how Marmot starts its local runner and is not meant to be run directly")
	},
}

// isLocalRunner reports whether this process was started as the server's local runner.
func isLocalRunner(args []string) bool {
	return len(args) == 3 && args[1] == "ingest" && args[2] == localrunner.CommandName
}

// runLocalRunner serves the pipelines the server names until it stops or goes away. It ingests nothing and downloads nothing.
func runLocalRunner() error {
	if term.IsTerminal(int(os.Stdin.Fd())) { //nolint:gosec // G115: a file descriptor
		return localRunnerCmd.RunE(localRunnerCmd, nil)
	}
	plugin.SetHostVersion(Version)
	return localrunner.Serve(func() (localrunner.ToolHost, pluginserve.Querier, func()) {
		instances := plugin.NewInstanceManager(serveInstanceIdleTTL)
		return plugin.NewToolHost(instances), instances, instances.Stop
	})
}

// takeQueryableRuns removes the queryable flag from every run and returns the plugin IDs and configs of the runs that set it.
func takeQueryableRuns(runs []plugin.SourceRun) (map[string]plugin.RawPluginConfig, error) {
	queryable := make(map[string]plugin.RawPluginConfig)
	for _, run := range runs {
		for pluginID, config := range run {
			flag, present := config[queryableKey]
			delete(config, queryableKey)
			if !present {
				continue
			}
			on, ok := flag.(bool)
			if !ok {
				return nil, fmt.Errorf("%s: %s must be true or false", pluginID, queryableKey)
			}
			if on {
				queryable[pluginID] = config
			}
		}
	}
	return queryable, nil
}

// servedSources turns the pipeline's queryable runs into the sources this process serves. A served source takes the pipeline's name, which is how it is queried, so a pipeline serves at most one source.
func servedSources(pipeline string, queryable map[string]plugin.RawPluginConfig) ([]pluginserve.LocalSource, error) {
	if len(queryable) == 0 {
		return nil, errors.New("--serve needs a run with queryable: true")
	}
	if len(queryable) > 1 {
		return nil, errors.New("a pipeline can serve one queryable run; split the others into their own pipelines")
	}

	var sources []pluginserve.LocalSource
	for pluginID, config := range queryable {
		entry, err := plugin.GetRegistry().Get(pluginID)
		if err != nil {
			return nil, fmt.Errorf("unknown source: %s", pluginID)
		}
		// A plugin with tools and no queries, such as Kubernetes, is worth serving only when this process may run tools
		if !entry.Meta.SupportsQuery && !(serveAllowTools && entry.Meta.SupportsTools) {
			if entry.Meta.SupportsTools {
				return nil, fmt.Errorf("plugin %s does not support queries; it has tools, which it serves only with --allow-tools", pluginID)
			}
			return nil, fmt.Errorf("plugin %s does not support queries", pluginID)
		}
		if _, err := entry.Source.Validate(config); err != nil {
			return nil, fmt.Errorf("%s: config validation failed: %w", pluginID, err)
		}
		sources = append(sources, pluginserve.LocalSource{
			Name:          pipeline,
			PluginID:      pluginID,
			Config:        config,
			DisplayConfig: plugin.MaskSensitiveFieldsFromSpec(config, entry.Meta.ConfigSpec),
			Queries:       &entry.Meta.SupportsQuery,
		})
	}
	return sources, nil
}

// serveQueries keeps this process connected to Marmot, answering queries for sources from local plugin processes, until it is interrupted.
func serveQueries(ctx context.Context, marmotURL *url.URL, sources []pluginserve.LocalSource, settings *serveSettings) error {
	ctx, cutOff, release := pluginserve.StopSignals(ctx)
	defer release()
	if settings.auditLog != nil {
		defer func() { _ = settings.auditLog.Close() }()
	}

	instances := plugin.NewInstanceManager(serveInstanceIdleTTL)
	defer instances.Stop()

	// The tool host is built only when tools are switched on, and only here: this serving process is the one place a plugin's tools may run.
	var runner pluginserve.PluginTools
	var watcher pluginserve.TriggerWatcher
	if serveAllowTools {
		host := plugin.NewToolHost(instances)
		runner, watcher = host, host
	}

	printStep(fmt.Sprintf("Serving queries for %s", sources[0].Name))
	return pluginserve.Serve(ctx, pluginserve.ServeOptions{
		Host:    marmotURL.Hostname(),
		Sources: sources,
		Enrol:   enrolFunc(marmotURL.String()),
		Querier: instances,

		CAFingerprints: settings.fingerprints,
		Policy:         settings.policy,
		AuditLog:       settings.auditLog,
		AllowTools:     serveAllowTools,
		PluginTools:    runner,
		Watcher:        watcher,

		Drain:  serveDrain,
		CutOff: cutOff,
	})
}

// enrolmentURL checks host is safe to enrol over. The enrolment request carries this process's Marmot credential, and the response carries the CAs and signing keys it will trust, so it must travel over HTTPS. Plain HTTP is refused even to localhost: on a shared machine another user can listen on a loopback port first. Use --ca-file for a Marmot behind a private CA.
func enrolmentURL(host string) (*url.URL, error) {
	u, err := url.Parse(host)
	if err != nil || u.Host == "" {
		return nil, fmt.Errorf("invalid Marmot host %q", host)
	}
	if u.Scheme != "https" {
		return nil, fmt.Errorf("--serve needs an https Marmot host, because it sends its credential to it and learns what to trust from it")
	}
	return u, nil
}

// enrolFunc enrols over the API, resolving the credential afresh each time so a rotated Kubernetes ServiceAccount token is picked up.
func enrolFunc(baseURL string) pluginserve.EnrolFunc {
	return func(ctx context.Context, in pluginserve.EnrolInput) (*pluginserve.EnrolResult, error) {
		token, isBearer := getAuthToken()
		client, err := newAPIClient(baseURL, token, isBearer)
		if err != nil {
			return nil, err
		}
		req, err := client.newRequest(ctx, http.MethodPost, apiServeEnrol, in)
		if err != nil {
			return nil, err
		}
		var res pluginserve.EnrolResult
		if err := client.do(req, &res); err != nil {
			return nil, err
		}
		return &res, nil
	}
}
