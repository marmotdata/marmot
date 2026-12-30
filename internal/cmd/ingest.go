package cmd

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"slices"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/marmotdata/plugin-sdk/mrn"

	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/lineage"
	"github.com/marmotdata/marmot/internal/core/runs"
	"github.com/marmotdata/marmot/internal/plugin"
	"github.com/marmotdata/marmot/internal/pluginserve"
	"github.com/rs/zerolog"
	"github.com/spf13/cobra"
	"sigs.k8s.io/yaml"
)

const (
	apiRunsStart        = "/api/v1/runs/start"
	apiRunsComplete     = "/api/v1/runs/complete"
	apiRunsRenew        = "/api/v1/runs/renew"
	apiRunsAssetsBatch  = "/api/v1/runs/assets/batch"
	apiPipelineTemplate = "/api/v1/pipelines/%s"
	apiLineageBatch     = "/api/v1/lineage/batch"
	apiDocsBatch        = "/api/v1/assets/documentation/batch"

	statusCreated   = "created"
	statusUpdated   = "updated"
	statusUnchanged = "unchanged"
	statusDeleted   = "deleted"
	statusFailed    = "failed"
	statusSkipped   = "skipped"

	symbolAdd      = "+"
	symbolUpdate   = "~"
	symbolUnchange = "="
	symbolDelete   = "-"
	symbolSkip     = "?"

	colorGreen  = "\033[32m"
	colorYellow = "\033[33m"
	colorCyan   = "\033[36m"
	colorRed    = "\033[31m"
	colorReset  = "\033[0m"

	httpTimeout = 120 * time.Second

	confirmYes = "yes"
	confirmY   = "y"

	maxDisplayEntities = 10
)

var (
	configFile  string
	quiet       bool
	destroy     bool
	destroyZone string
)

type StartRunRequest struct {
	PipelineName string                 `json:"pipeline_name"`
	SourceName   string                 `json:"source_name"`
	Config       plugin.RawPluginConfig `json:"config"`
}

type CompleteRunRequest struct {
	RunID   string             `json:"run_id"`
	Status  plugin.RunStatus   `json:"status"`
	Summary *plugin.RunSummary `json:"summary"`
	Error   string             `json:"error,omitempty"`
}

type BatchCreateRequest struct {
	Assets        []CreateAssetRequest        `json:"assets"`
	Lineage       []CreateLineageRequest      `json:"lineage"`
	Documentation []CreateDocRequest          `json:"documentation"`
	Statistics    []CreateStatisticRequest    `json:"statistics"`
	RunHistory    []CreateRunHistoryRequest   `json:"run_history"`
	GlossaryTerms []CreateGlossaryTermRequest `json:"glossary_terms,omitempty"`
	// ZoneBindings are the hosts the plugin connected to and the zone each belongs to.
	ZoneBindings []asset.ZoneBinding `json:"zone_bindings,omitempty"`
	// NotRead are the parts of the source the plugin could not read, which the server keeps.
	NotRead []plugin.NotRead `json:"not_read,omitempty"`
	// ReachedAt are the addresses the plugin reached the source at. A server that predates them and the identifiers of assets ignores both.
	ReachedAt []pluginsdk.Identifier `json:"reached_at,omitempty"`
	// ReadInFull says that whatever is missing, apart from NotRead, is really gone from the source.
	ReadInFull bool `json:"read_in_full,omitempty"`
	// RemoveAll removes everything earlier runs of the pipeline sent.
	RemoveAll    bool                   `json:"remove_all,omitempty"`
	Config       plugin.RawPluginConfig `json:"config"`
	PipelineName string                 `json:"pipeline_name"`
	SourceName   string                 `json:"source_name"`
	RunID        string                 `json:"run_id"`
}

// CreateGlossaryTermRequest is one business term the source system
// curates. Identity is the Name, so Parent names the term this one sits
// under. A server that predates this field ignores it.
type CreateGlossaryTermRequest struct {
	Name        string                 `json:"name"`
	Definition  string                 `json:"definition"`
	Description string                 `json:"description,omitempty"`
	Parent      string                 `json:"parent,omitempty"`
	Synonyms    []string               `json:"synonyms,omitempty"`
	Tags        []string               `json:"tags,omitempty"`
	Metadata    map[string]interface{} `json:"metadata,omitempty"`
	// RelatedTerms and AssetMRNs link the term to other terms and to assets the catalog holds. A server that predates them ignores them.
	RelatedTerms []string `json:"related_terms,omitempty"`
	AssetMRNs    []string `json:"asset_mrns,omitempty"`
}

type CreateAssetRequest struct {
	Name string `json:"name"`
	// MRN is the plugin's own MRN, which carries the schema, database and zone a bare name cannot.
	MRN *string `json:"mrn,omitempty"`
	// PreviousMRNs are MRNs earlier versions of the plugin gave the asset, so the server moves it rather than replacing it.
	PreviousMRNs []string `json:"previous_mrns,omitempty"`
	// AttachOnly adds the asset's details only to an asset the server already holds, which never creates it. A server that predates it ignores it and creates the asset.
	AttachOnly bool `json:"attach_only,omitempty"`
	// AnswersTo and PointsAt are what the asset is reached by and what it names.
	AnswersTo   []pluginsdk.Identifier `json:"answers_to,omitempty"`
	PointsAt    []pluginsdk.Pointer    `json:"points_at,omitempty"`
	Type        string                 `json:"type"`
	Providers   []string               `json:"providers"`
	Description *string                `json:"description"`
	Metadata    map[string]interface{} `json:"metadata"`
	Schema      map[string]interface{} `json:"schema"`
	Tags        []string               `json:"tags"`
	// Sources carry the provenance a plugin recorded: which run wrote the
	// asset, when, with what properties and at what priority. Sending only
	// the names left the Sources panel permanently blank for every
	// plugin-ingested asset.
	Sources       []AssetSource       `json:"sources"`
	ExternalLinks []map[string]string `json:"external_links"`
	// Terms are the names of glossary terms the source assigned to this
	// asset. An older server ignores them, so an asset still lands.
	Terms []string `json:"terms,omitempty"`
}

type AssetSource struct {
	Name       string                 `json:"name"`
	LastSyncAt time.Time              `json:"last_sync_at"`
	Properties map[string]interface{} `json:"properties,omitempty"`
	Priority   int                    `json:"priority"`
}

type CreateLineageRequest struct {
	Source        string               `json:"source"`
	Target        string               `json:"target"`
	Type          string               `json:"type"`
	JobMRN        string               `json:"job_mrn,omitempty"`
	ColumnLineage []lineage.ColumnEdge `json:"column_lineage,omitempty"`
}

type CreateDocRequest struct {
	AssetMRN string `json:"asset_mrn"`
	Content  string `json:"content"`
	Type     string `json:"type"`
}

// CreateRunHistoryRequest is one run event a plugin observed, flattened
// from the per-asset run history a discovery returns.
type CreateRunHistoryRequest struct {
	AssetMRN     string                 `json:"asset_mrn"`
	RunID        string                 `json:"run_id"`
	JobNamespace string                 `json:"job_namespace"`
	JobName      string                 `json:"job_name"`
	EventType    string                 `json:"event_type"`
	EventTime    time.Time              `json:"event_time"`
	RunFacets    map[string]interface{} `json:"run_facets,omitempty"`
	JobFacets    map[string]interface{} `json:"job_facets,omitempty"`
}

type CreateStatisticRequest struct {
	AssetMRN   string  `json:"asset_mrn"`
	MetricName string  `json:"metric_name"`
	Value      float64 `json:"value"`
}

type BatchCreateResponse struct {
	Assets               []AssetResult         `json:"assets"`
	Lineage              []LineageResult       `json:"lineage"`
	Documentation        []DocumentationResult `json:"documentation"`
	StaleEntitiesRemoved []string              `json:"stale_entities_removed,omitempty"`
	// StaleContributionsWithdrawn are assets this run stopped describing that another writer still describes, so they were kept.
	StaleContributionsWithdrawn []string `json:"stale_contributions_withdrawn,omitempty"`
	// Warnings are identity problems the server worked around.
	Warnings []string `json:"warnings,omitempty"`
	// Glossary is absent when the source curates no business terms, and
	// from servers that predate them.
	Glossary *GlossaryResult `json:"glossary,omitempty"`
}

type GlossaryResult struct {
	TermsCreated   int `json:"terms_created"`
	TermsUpdated   int `json:"terms_updated"`
	TermsUnchanged int `json:"terms_unchanged"`
	AssetsLinked   int `json:"assets_linked"`
	TermsFailed    int `json:"terms_failed"`
	TermsRemoved   int `json:"terms_removed"`
	// Failed are the terms the server could not create, such as those past the instance's limit, each with the reason.
	Failed []GlossaryTermFailure `json:"failed,omitempty"`
}

// GlossaryTermFailure is a term the server could not create and why.
type GlossaryTermFailure struct {
	Name  string `json:"name"`
	Error string `json:"error"`
}

type AssetResult struct {
	Name     string      `json:"name"`
	Type     string      `json:"type"`
	Provider string      `json:"provider"`
	MRN      string      `json:"mrn"`
	Asset    interface{} `json:"asset"`
	Status   string      `json:"status"`
	Error    string      `json:"error,omitempty"`
}

type LineageResult struct {
	Source string `json:"source"`
	Target string `json:"target"`
	Type   string `json:"type"`
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}

type DocumentationResult struct {
	AssetMRN string `json:"asset_mrn"`
	Type     string `json:"type"`
	Status   string `json:"status"`
	Error    string `json:"error,omitempty"`
}

type Summary struct {
	AssetsCreated        int
	AssetsUpdated        int
	AssetsDeleted        int
	AssetsUnchanged      int
	AssetsSkipped        int
	LineageCreated       int
	LineageUpdated       int
	DocumentationAdded   int
	GlossaryTermsCreated int
	GlossaryTermsUpdated int
	GlossaryTermsRemoved int
	AssetsTermsLinked    int
	ErrorsEncountered    int
}

type DestroyRunResponse struct {
	AssetsDeleted        int      `json:"assets_deleted"`
	LineageDeleted       int      `json:"lineage_deleted"`
	DocumentationDeleted int      `json:"documentation_deleted"`
	GlossaryTermsDeleted int      `json:"glossary_terms_deleted"`
	DeletedEntityMRNs    []string `json:"deleted_entity_mrns"`
	// Warnings are what a person should know of it, such as assets kept because people wrote on them.
	Warnings []string `json:"warnings,omitempty"`
}

func init() {
	ingestCmd.Flags().StringVarP(&configFile, "config", "c", "", "Path to ingestion config file (required)")
	ingestCmd.Flags().BoolVarP(&quiet, "quiet", "q", true, "Hide info logs, show errors only")
	ingestCmd.Flags().BoolVarP(&destroy, "destroy", "d", false, "Delete all resources for this pipeline (requires confirmation)")
	ingestCmd.Flags().StringVar(&destroyZone, "zone", "", "With --destroy, delete only what your runs of this pipeline under this zone keep; \"\" is the runs without a zone")
	ingestCmd.Flags().StringArrayVar(&ingestAllowHosts, "allow-host", nil, "Allow the pipeline's community plugins to connect to this private endpoint, as host:port or unix:/path; repeat for more")
	ingestCmd.Flags().StringArrayVar(&ingestAllowPaths, "allow-path", nil, "Allow the pipeline's community plugins to open this local path; repeat for more")
	ingestCmd.Flags().BoolVarP(&ingestYes, "yes", "y", false, "Allow the pipeline's community plugins every private endpoint and local path their settings name, without being asked")
	ingestCmd.Flags().BoolVar(&serve, "serve", false, "After ingesting, stay running and answer Marmot's queries for the run marked queryable: true")
	ingestCmd.MarkFlagRequired("config")
	rootCmd.AddCommand(ingestCmd)
}

var ingestCmd = &cobra.Command{
	Use:     "ingest",
	Aliases: []string{"plugin"},
	Short:   "Ingest data from sources into Marmot",
	RunE: func(cmd *cobra.Command, args []string) error {
		return runIngestion(cmd.Context(), cmd.Flags().Changed("zone"))
	},
}

type apiClient struct {
	baseURL   string
	token     string
	isSAToken bool
	client    *http.Client
	// renewEvery is how often a run says that it is still going.
	renewEvery time.Duration
}

// statusError is a request the server refused.
type statusError struct {
	code   int
	reason string
	// name is the code the server gave the refusal, which newer ones do for what a client acts on.
	name string
}

func (e *statusError) Error() string {
	if e.reason == "" {
		return fmt.Sprintf("request failed with status %d", e.code)
	}
	return fmt.Sprintf("request failed with status %d: %s", e.code, e.reason)
}

func newAPIClient(baseURL, token string, isSAToken bool) (*apiClient, error) {
	httpClient, err := apiHTTPClient(httpTimeout)
	if err != nil {
		return nil, err
	}
	return &apiClient{
		baseURL:   baseURL,
		token:     token,
		isSAToken: isSAToken,
		client:    httpClient,

		renewEvery: time.Minute,
	}, nil
}

func (c *apiClient) startRun(ctx context.Context, request StartRunRequest) (*plugin.Run, error) {
	req, err := c.newRequest(ctx, http.MethodPost, apiRunsStart, request)
	if err != nil {
		return nil, err
	}

	var run plugin.Run
	if err := c.do(req, &run); err != nil {
		return nil, err
	}

	return &run, nil
}

func (c *apiClient) completeRun(ctx context.Context, request CompleteRunRequest) error {
	req, err := c.newRequest(ctx, http.MethodPost, apiRunsComplete, request)
	if err != nil {
		return err
	}

	return c.do(req, nil)
}

// batchAgain is how long an ingest waits before it sends a batch again that the server told to wait.
var batchAgain = 2 * time.Second

// errRunEnded is why an ingest stops whose run Marmot has ended.
var errRunEnded = errors.New("This run has already ended in Marmot, so it stops here. Run it again if you still need it") //nolint:staticcheck // ST1005: shown as it is

// errRunSilent is why an ingest stops whose run Marmot ended for want of a sign.
var errRunSilent = errors.New("Marmot heard nothing from this run for 15 minutes, such as while this machine slept, and ended it. Run it again") //nolint:staticcheck // ST1005: shown as it is

// errRunCancelled is why an ingest stops whose run somebody cancelled.
var errRunCancelled = errors.New("Somebody cancelled this run in Marmot, so it stops here. Run it again if you still need it") //nolint:staticcheck // ST1005: shown as it is

// ended is why Marmot takes nothing more for a run, or nil when it refused for another reason.
func (e *statusError) ended() error {
	switch {
	case e.code != http.StatusConflict:
		return nil
	case e.name == "cancelled":
		return errRunCancelled
	case e.name == "silent":
		return errRunSilent
	}
	return errRunEnded
}

// keepRun tells Marmot every minute that the run is still going, so that it ends one that nobody is at any more. The context it returns ends when Marmot has ended the run. A signal ends the run at once and then this process. An older server knows no signs, which changes nothing.
func (c *apiClient) keepRun(parent context.Context, runID string) (context.Context, func()) {
	ctx, cancel := context.WithCancelCause(parent)
	signals, unstopped := make(chan os.Signal, 1), make(chan struct{})
	for _, s := range []os.Signal{os.Interrupt, syscall.SIGTERM, syscall.SIGHUP} {
		// One started with nohup or in the background was told to ignore some.
		if !signal.Ignored(s) {
			signal.Notify(signals, s)
		}
	}
	// Unguarded: this is the command's own process
	go func() {
		defer close(unstopped)
		s, ok := <-signals
		if !ok {
			return
		}
		// A second one ends the process as it always does.
		signal.Stop(signals)
		printWarning("Stopping, and telling Marmot that this run was cancelled")
		telling, done := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer done()
		_ = c.completeRun(telling, CompleteRunRequest{RunID: runID, Status: plugin.StatusCancelled})
		plugin.EndPlugins()
		code := 1
		if number, ok := s.(syscall.Signal); ok {
			code = 128 + int(number)
		}
		os.Exit(code) //nolint:gocritic // exitAfterDefer: the process goes, and with it the timer
	}()
	say := func() (wait time.Duration) {
		err, refused := c.renewRun(ctx, runID), (*statusError)(nil)
		switch known := errors.As(err, &refused); {
		case known && refused.ended() != nil:
			cancel(refused.ended())
		case err != nil && (!known || refused.code >= http.StatusInternalServerError):
			// A server that is back after a while soon ends the runs it did not hear of.
			return min(c.renewEvery, 5*time.Second)
		}
		return c.renewEvery
	}
	// The first goes out before anything is sent, as it also tells Marmot that this run sends all it finds.
	wait := say()
	// Unguarded: this is the command's own process
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
				wait = say()
			}
		}
	}()
	return ctx, sync.OnceFunc(func() {
		signal.Stop(signals)
		close(signals)
		// A run that was stopped goes no further, not even to say that it went well.
		<-unstopped
		cancel(nil)
	})
}

// whyStopped is err, or that Marmot has ended the run when that is the reason for it.
func (c *apiClient) whyStopped(ctx context.Context, runID string, err error) error {
	refused := (*statusError)(nil)
	if errors.As(c.renewRun(ctx, runID), &refused) && refused.ended() != nil {
		return refused.ended()
	}
	return err
}

func (c *apiClient) renewRun(ctx context.Context, runID string) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := c.newRequest(ctx, http.MethodPost, apiRunsRenew, map[string]string{"run_id": runID})
	if err != nil {
		return err
	}
	return c.do(req, nil)
}

func (c *apiClient) batchCreateAssets(ctx context.Context, request BatchCreateRequest) (*BatchCreateResponse, error) {
	for waited := false; ; waited = true {
		req, err := c.newRequest(ctx, http.MethodPost, apiRunsAssetsBatch, request)
		if err != nil {
			return nil, err
		}

		var response BatchCreateResponse
		err = c.do(req, &response)
		if refused := (*statusError)(nil); !errors.As(err, &refused) || refused.name != "wait" {
			if err != nil {
				return nil, err
			}
			return &response, nil
		}
		// Nothing of the batch was taken in while somebody has the assets removed that an earlier run did not find.
		if !waited {
			printStep("Waiting until what an earlier run didn't find is removed...")
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(batchAgain):
		}
	}
}

func (c *apiClient) destroyPipeline(ctx context.Context, pipelineName string) (*DestroyRunResponse, error) {
	path := fmt.Sprintf(apiPipelineTemplate, pipelineName)
	req, err := c.newRequest(ctx, http.MethodDelete, path, nil)
	if err != nil {
		return nil, err
	}

	var response DestroyRunResponse
	if err := c.do(req, &response); err != nil {
		return nil, err
	}

	return &response, nil
}

func (c *apiClient) newRequest(ctx context.Context, method, path string, body interface{}) (*http.Request, error) {
	var buf bytes.Buffer
	if body != nil {
		if err := json.NewEncoder(&buf).Encode(body); err != nil {
			return nil, err
		}
	}

	req, err := http.NewRequestWithContext(ctx, method, c.baseURL+path, &buf)
	if err != nil {
		return nil, err
	}

	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "marmot-cli")
	if c.isSAToken {
		req.Header.Set("Authorization", "Bearer "+c.token)
	} else if c.token != "" {
		req.Header.Set("X-API-Key", c.token)
	}
	return req, nil
}

func (c *apiClient) do(req *http.Request, v interface{}) error {
	resp, err := c.client.Do(req) //nolint:gosec // G704: URL is from operator-provided --server flag
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 400 {
		var body struct {
			Error string `json:"error"`
			Code  string `json:"code"`
		}
		if json.NewDecoder(io.LimitReader(resp.Body, 64<<10)).Decode(&body) == nil && body.Error != "" {
			return &statusError{code: resp.StatusCode, reason: body.Error, name: body.Code}
		}
		return &statusError{code: resp.StatusCode}
	}

	if v != nil {
		return json.NewDecoder(resp.Body).Decode(v)
	}
	return nil
}

func runIngestion(ctx context.Context, oneZone bool) error {
	if quiet {
		zerolog.SetGlobalLevel(zerolog.ErrorLevel)
	}

	data, err := os.ReadFile(configFile)
	if err != nil {
		return fmt.Errorf("reading config file: %w", err)
	}

	var config plugin.Config
	if err := yaml.Unmarshal(data, &config); err != nil {
		return fmt.Errorf("parsing config file: %w", err)
	}

	if config.Name == "" {
		return fmt.Errorf("pipeline name is required")
	}

	if err := expandRunsEnv(config.Runs); err != nil {
		return fmt.Errorf("expanding config: %w", err)
	}

	queryable, err := takeQueryableRuns(config.Runs)
	if err != nil {
		return err
	}

	token, isSAToken := getAuthToken()
	client, err := newAPIClient(getHost(), token, isSAToken)
	if err != nil {
		return err
	}

	if oneZone && !destroy {
		return fmt.Errorf("--zone only applies with --destroy; set a zone for a run in the pipeline file")
	}
	if destroy {
		if serve {
			return fmt.Errorf("--serve cannot be combined with --destroy")
		}
		if oneZone {
			return runDestroyZone(ctx, config, client, destroyZone)
		}
		return runDestroy(ctx, config, client)
	}

	// A plugin that is killed leaves its socket behind. The folder goes with this process, or with the next Marmot when this one is stopped. Without one, plugins use the temp folder itself.
	if sockets, err := plugin.NewSocketDir(); err == nil {
		plugin.UseSocketDir(sockets)
		defer sockets.Remove()
	}
	// Only the plugins this pipeline names are downloaded, not every core plugin.
	if err := loadPlugins(ctx, pluginInstallOptions(), sourceNames(config)); err != nil {
		return err
	}

	var served []pluginserve.LocalSource
	var marmotURL *url.URL
	var settings *serveSettings
	if !serve && serveOnlyFlagsSet() {
		return fmt.Errorf("--ca-fingerprint, --policy, --audit-log and --allow-tools only apply with --serve")
	}
	if serve {
		if marmotURL, err = enrolmentURL(getHost()); err != nil {
			return err
		}
		if served, err = servedSources(config.Name, queryable); err != nil {
			return err
		}
		if settings, err = loadServeSettings(); err != nil {
			return err
		}
	}

	fmt.Printf("Pipeline: %s\n\n", config.Name)

	overallSummary := &Summary{}

	for _, run := range config.Runs {
		if err := executeRun(ctx, run, client, overallSummary, config); err != nil {
			return err
		}
	}

	printSummary(overallSummary)

	if serve {
		return serveQueries(ctx, marmotURL, served, settings)
	}
	return nil
}

// sourceNames returns the plugin ID of every source in a pipeline config, in order.
func sourceNames(config plugin.Config) []string {
	var names []string
	for _, run := range config.Runs {
		for name := range run {
			names = append(names, name)
		}
	}
	sort.Strings(names)
	return names
}

func runDestroy(ctx context.Context, config plugin.Config, client *apiClient) error {
	fmt.Printf("Pipeline: %s\n\n", config.Name)

	fmt.Printf("⚠️  WARNING: This will permanently delete ALL resources from pipeline: %s\n", config.Name)
	fmt.Printf("   This includes all assets, lineage, and documentation created by any source in this pipeline.\n")
	fmt.Printf("\n")

	if ok, err := confirmDestroy(); err != nil || !ok {
		return err
	}

	printStep("Destroying pipeline resources...")
	destroyResp, err := client.destroyPipeline(ctx, config.Name)
	if err != nil {
		printError(fmt.Sprintf("Failed to destroy pipeline: %v", err))
		return err
	}

	totalDeleted := destroyResp.AssetsDeleted + destroyResp.LineageDeleted + destroyResp.DocumentationDeleted + destroyResp.GlossaryTermsDeleted

	for _, warning := range destroyResp.Warnings {
		printWarning(warning)
	}
	if totalDeleted == 0 {
		printWarning("Nothing was deleted")
	} else {
		printSuccess(fmt.Sprintf("Deleted %d assets, %d lineage edges, %d documentation entries",
			destroyResp.AssetsDeleted, destroyResp.LineageDeleted, destroyResp.DocumentationDeleted))

		if len(destroyResp.DeletedEntityMRNs) > 0 {
			fmt.Printf("  Deleted entities:\n")
			for i, mrn := range destroyResp.DeletedEntityMRNs {
				if i >= maxDisplayEntities {
					fmt.Printf("    ... and %d more\n", len(destroyResp.DeletedEntityMRNs)-maxDisplayEntities)
					break
				}
				fmt.Printf("    - %s\n", mrn)
			}
		}
	}

	fmt.Println()
	printDestroySummary(destroyResp, totalDeleted, config.Name)
	fmt.Println()
	return nil
}

// confirmDestroy asks before anything is deleted and reports whether the answer was yes.
func confirmDestroy() (bool, error) {
	fmt.Printf("This action cannot be undone. Are you sure you want to continue? (y/N): ")
	reader := bufio.NewReader(os.Stdin)
	response, err := reader.ReadString('\n')
	if err != nil {
		return false, fmt.Errorf("reading confirmation: %w", err)
	}

	response = strings.TrimSpace(strings.ToLower(response))
	if response != confirmY && response != confirmYes {
		fmt.Println("Operation cancelled.")
		return false, nil
	}

	fmt.Println()
	return true, nil
}

// runDestroyZone deletes what this person's runs of a pipeline under one zone keep, by recording a run of each source that found nothing there. What another zone, pipeline or person also describes stays.
func runDestroyZone(ctx context.Context, config plugin.Config, client *apiClient, zone string) error {
	from := "without a zone"
	if zone != "" {
		from = fmt.Sprintf("with zone %q", zone)
	}
	fmt.Printf("Pipeline: %s\n\n", config.Name)
	fmt.Printf("⚠️  WARNING: This will permanently delete what only your runs %s keep, including anything your other runs could not read\n\n", from)
	if ok, err := confirmDestroy(); err != nil || !ok {
		return err
	}

	deleted, kept := 0, 0
	for _, sourceName := range slices.Compact(sourceNames(config)) {
		zoneConfig := plugin.RawPluginConfig{}
		if zone != "" {
			zoneConfig[pluginsdk.ZoneKey] = zone
		}
		run, err := client.startRun(ctx, StartRunRequest{PipelineName: config.Name, SourceName: sourceName, Config: zoneConfig})
		if err != nil {
			printError(fmt.Sprintf("Failed to start run: %v", err))
			return err
		}
		_ = client.renewRun(ctx, run.RunID)
		result, err := client.batchCreateAssets(ctx, BatchCreateRequest{RemoveAll: true, Config: zoneConfig, PipelineName: config.Name, SourceName: sourceName, RunID: run.RunID})
		if err != nil {
			printError(fmt.Sprintf("Failed to delete: %v", err))
			_ = client.completeRun(ctx, CompleteRunRequest{RunID: run.RunID, Status: plugin.StatusFailed, Error: err.Error()})
			return err
		}
		for _, mrn := range result.StaleEntitiesRemoved {
			printChange(symbolDelete, "asset", "", mrn, statusDeleted)
		}
		for _, warning := range result.Warnings {
			printWarning(warning)
		}
		deleted += len(result.StaleEntitiesRemoved)
		kept += len(result.StaleContributionsWithdrawn)
		if err := client.completeRun(ctx, CompleteRunRequest{RunID: run.RunID, Status: plugin.StatusCompleted, Summary: &plugin.RunSummary{AssetsDeleted: len(result.StaleEntitiesRemoved), Warnings: result.Warnings}}); err != nil {
			return err
		}
	}
	printSuccess(fmt.Sprintf("Deleted %d assets; %d stay because another source still describes them", deleted, kept))
	return nil
}

// localZone names this machine and user for plugins that read local files.
func localZone() string {
	host, _ := os.Hostname()
	host, _, _ = strings.Cut(host, ".")
	who := os.Getenv("USER")
	if who == "" {
		who = os.Getenv("USERNAME")
	}
	parts := make([]string, 0, 2)
	for _, p := range []string{who, host} {
		if p != "" {
			parts = append(parts, p)
		}
	}
	if len(parts) == 0 {
		return "local"
	}
	return mrn.Asset("x", strings.Join(parts, "-"), "x").Provider
}

func executeRun(parent context.Context, run plugin.SourceRun, client *apiClient, overallSummary *Summary, config plugin.Config) error {
	registry := plugin.GetRegistry()

	for sourceName, rawConfig := range run {
		ctx := parent
		// A community plugin runs only at the version the server approved, and only with what the pipeline's owner allowed it.
		if plugin.IsCommunityID(sourceName) {
			prepared, err := prepareCommunityRun(ctx, client, registry, communityEnv, config.Name, sourceName, rawConfig, ingestAllow(config))
			if err != nil {
				printError(err.Error())
				return err
			}
			ctx = prepared
		}
		entry, err := registry.Get(sourceName)
		if err != nil {
			return fmt.Errorf("unknown source: %s", sourceName)
		}
		if err := ingestSource(ctx, client, overallSummary, config.Name, sourceName, entry.Meta, entry.Source, rawConfig); err != nil {
			return err
		}
	}

	return nil
}

// ingestSource runs one source of a pipeline and sends what it discovers to the server as one run.
func ingestSource(ctx context.Context, client *apiClient, overallSummary *Summary, pipeline, sourceName string, meta pluginsdk.Meta, source plugin.Source, rawConfig plugin.RawPluginConfig) error {
	printSourceHeader(sourceName)

	// A local file is a different database on every machine, so without a zone each machine gets its own and ten people ingesting their own dev.duckdb never land on one asset.
	if meta.IdentityScope == pluginsdk.IdentityScopeFile && pluginsdk.RawZone(pluginsdk.RawConfig(rawConfig)) == "" {
		rawConfig = maps.Clone(rawConfig)
		rawConfig[pluginsdk.ZoneKey] = localZone()
		printStep(fmt.Sprintf("Using zone %q for local files; set zone in the config to share one", rawConfig[pluginsdk.ZoneKey]))
	}

	if _, err := plugin.ValidateConfig(ctx, source, rawConfig); err != nil {
		printError(fmt.Sprintf("Config validation failed: %v", err))
		return err
	}

	maskedConfig := plugin.MaskSensitiveFieldsFromSpec(rawConfig, meta.ConfigSpec)
	if sum := plugin.Fingerprint(rawConfig, meta.ConfigSpec); sum != "" && maskedConfig != nil {
		maskedConfig[plugin.SettingsFingerprint] = sum
	}
	// The server stores the error a run reports and shows it to everyone who can see the run, so the secrets this config holds are swept out of it first.
	redactSecrets := plugin.SecretRedactor(plugin.SecretValues(rawConfig, meta.ConfigSpec))

	printStep("Starting run...")
	startTime := time.Now()

	runStartReq := StartRunRequest{
		PipelineName: pipeline,
		SourceName:   sourceName,
		Config:       maskedConfig,
	}

	ingestionRun, err := client.startRun(ctx, runStartReq)
	if err != nil {
		printError(fmt.Sprintf("Failed to start run: %v", err))
		return err
	}

	printSuccess(fmt.Sprintf("Run started (ID: %s)", ingestionRun.RunID))
	command := ctx
	ctx, stopKeeping := client.keepRun(ctx, ingestionRun.RunID)
	defer stopKeeping()

	printStep("Discovering assets...")
	discoverCtx := plugin.WithRun(ctx, pipeline, ingestionRun.RunID)
	if ingestionRun.KeepsNotRead {
		discoverCtx = pluginsdk.AcceptNotRead(discoverCtx)
	}
	result, err := source.Discover(discoverCtx, rawConfig)
	discoveryTime := time.Since(startTime)
	// A result from the dev container was read before the server was asked, and an older server would remove what it could not read.
	if err == nil && len(result.NotRead) > 0 && !ingestionRun.KeepsNotRead {
		err = fmt.Errorf("this Marmot server can't keep what a run could not read: %s", result.NotRead[0].Reason)
	}

	if err != nil {
		stopKeeping()
		err = client.whyStopped(command, ingestionRun.RunID, err)
		printError(fmt.Sprintf("Discovery failed: %v", err))
		_ = client.completeRun(command, CompleteRunRequest{
			RunID:  ingestionRun.RunID,
			Status: plugin.StatusFailed,
			Error:  redactSecrets(err.Error()),
		})
		return err
	}

	leftOut := plugin.FilterDiscoveryResult(result, rawConfig)
	nothing := plugin.FoundNothing(meta, rawConfig, result, leftOut)

	// The batch is sent after every successful discovery, as a scheduled run does, even with no assets: a glossary-only plugin sends terms alone, and the server says what it kept when a run finds nothing at all.
	totalAssets := len(plugin.Catalogued(result))
	if totalAssets == 0 {
		printWarning("No assets discovered")
	} else {
		printSuccess(fmt.Sprintf("Discovered %d assets in %v", totalAssets, discoveryTime))
	}

	runSummary := &plugin.RunSummary{
		TotalEntities: totalAssets + len(result.Lineage) + len(result.Documentation),
	}

	printStep("Syncing assets...")

	assets := make([]CreateAssetRequest, 0, len(result.Assets))

	prepared := 0
	for _, asset := range result.Assets {
		if !plugin.IsClosed(asset) {
			prepared++
			printProgress(fmt.Sprintf("Preparing assets (%d/%d)", prepared, totalAssets))
		}

		name := ""
		if asset.Name != nil {
			name = *asset.Name
		}

		schema := make(map[string]interface{})
		for k, v := range asset.Schema {
			schema[k] = v
		}

		sources := make([]AssetSource, len(asset.Sources))
		for j, source := range asset.Sources {
			sources[j] = AssetSource{
				Name:       source.Name,
				LastSyncAt: source.LastSyncAt,
				Properties: source.Properties,
				Priority:   source.Priority,
			}
		}

		assets = append(assets, CreateAssetRequest{
			Name:          name,
			MRN:           asset.MRN,
			PreviousMRNs:  asset.PreviousMRNs,
			AttachOnly:    asset.AttachOnly,
			AnswersTo:     asset.AnswersTo,
			PointsAt:      asset.PointsAt,
			Type:          asset.Type,
			Providers:     asset.Providers,
			Description:   asset.Description,
			Metadata:      asset.Metadata,
			Schema:        schema,
			Tags:          asset.Tags,
			Sources:       sources,
			ExternalLinks: convertExternalLinks(asset.ExternalLinks),
			Terms:         asset.Terms,
		})
	}

	lineageBatch := make([]CreateLineageRequest, 0, len(result.Lineage))
	for _, edge := range result.Lineage {
		lineageBatch = append(lineageBatch, CreateLineageRequest{
			Source:        edge.Source,
			Target:        edge.Target,
			Type:          edge.Type,
			JobMRN:        edge.JobMRN,
			ColumnLineage: edge.ColumnLineage,
		})
	}

	documentation := make([]CreateDocRequest, 0, len(result.Documentation))
	for _, doc := range result.Documentation {
		documentation = append(documentation, CreateDocRequest{
			AssetMRN: doc.MRN,
			Content:  doc.Content,
			Type:     doc.Source,
		})
	}

	runHistory := make([]CreateRunHistoryRequest, 0)
	for _, assetRuns := range result.RunHistory {
		for _, event := range assetRuns.Runs {
			runHistory = append(runHistory, CreateRunHistoryRequest{
				AssetMRN:     assetRuns.AssetMRN,
				RunID:        event.RunID,
				JobNamespace: event.JobNamespace,
				JobName:      event.JobName,
				EventType:    event.EventType,
				EventTime:    event.EventTime,
				RunFacets:    event.RunFacets,
				JobFacets:    event.JobFacets,
			})
		}
	}

	glossaryTerms := make([]CreateGlossaryTermRequest, 0, len(result.GlossaryTerms))
	for _, term := range result.GlossaryTerms {
		glossaryTerms = append(glossaryTerms, CreateGlossaryTermRequest{
			Name:        term.Name,
			Definition:  term.Definition,
			Description: term.Description,
			Parent:      term.Parent,
			Synonyms:    term.Synonyms,
			Tags:        term.Tags,
			Metadata:    term.Metadata,

			RelatedTerms: term.RelatedTerms,
			AssetMRNs:    term.AssetMRNs,
		})
	}

	for i := range result.NotRead {
		result.NotRead[i].Reason = redactSecrets(result.NotRead[i].Reason)
	}

	batchReq := BatchCreateRequest{
		Assets:        assets,
		Lineage:       lineageBatch,
		Documentation: documentation,
		Statistics:    statisticRequests(result.Statistics),
		RunHistory:    runHistory,
		GlossaryTerms: glossaryTerms,
		ZoneBindings:  result.ZoneBindings,
		NotRead:       result.NotRead,
		ReachedAt:     result.ReachedAt,
		ReadInFull:    plugin.SaysNotRead(meta),
		Config:        maskedConfig,
		PipelineName:  pipeline,
		SourceName:    sourceName,
		RunID:         ingestionRun.RunID,
	}

	printProgress("Syncing with server...")
	assetResponse, err := client.batchCreateAssets(ctx, batchReq)
	if err != nil {
		clearProgress()
		stopKeeping()
		err = client.whyStopped(command, ingestionRun.RunID, err)
		printError(fmt.Sprintf("Asset sync failed: %v", err))
		_ = client.completeRun(command, CompleteRunRequest{
			RunID:  ingestionRun.RunID,
			Status: plugin.StatusFailed,
			Error:  redactSecrets(err.Error()),
		})
		return err
	}

	runSummary.Warnings, runSummary.FoundNothing = runs.WithNothing(assetResponse.Warnings, redactSecrets(nothing), leftOut > 0 && totalAssets == 0)
	processAssetResults(assetResponse.Assets, runSummary, overallSummary)
	processLineageResults(assetResponse.Lineage, runSummary, overallSummary)
	processDocumentationResults(assetResponse.Documentation, runSummary, overallSummary)
	processGlossaryResult(assetResponse.Glossary, runSummary, overallSummary)

	runSummary.AssetsDeleted = len(assetResponse.StaleEntitiesRemoved)
	overallSummary.AssetsDeleted += runSummary.AssetsDeleted

	for _, staleMRN := range assetResponse.StaleEntitiesRemoved {
		printChange(symbolDelete, "asset", "", staleMRN, statusDeleted)
	}
	if n := len(assetResponse.StaleContributionsWithdrawn); n > 0 {
		printWarning(fmt.Sprintf("%d assets this run no longer found were kept because another source still describes them", n))
	}
	for _, warning := range runSummary.Warnings {
		printWarning(warning)
	}

	printAssetSummary(runSummary, overallSummary)

	totalTime := time.Since(startTime)
	runSummary.DurationSeconds = int(totalTime.Seconds())

	status := plugin.StatusCompleted
	if runSummary.ErrorsCount > 0 {
		status = plugin.StatusFailed
	}

	// No more signs, as one that crosses with the end would be told that the run is over.
	stopKeeping()
	err = client.completeRun(command, CompleteRunRequest{
		RunID:   ingestionRun.RunID,
		Status:  status,
		Summary: runSummary,
	})

	if err != nil {
		printWarning(fmt.Sprintf("Failed to complete run: %v", err))
	}

	printSuccess(fmt.Sprintf("Run completed in %v", totalTime))

	if runSummary.ErrorsCount > 0 {
		printWarning(fmt.Sprintf("%d errors encountered", runSummary.ErrorsCount))
	}

	fmt.Println()
	return nil
}

func processAssetResults(results []AssetResult, runSummary *plugin.RunSummary, overallSummary *Summary) {
	clearProgress()

	for _, result := range results {
		if result.Error != "" {
			runSummary.ErrorsCount++
			overallSummary.ErrorsEncountered++
			// The reason matters more than the symbol: a collision with another asset in the run reads as a deletion otherwise.
			printError(fmt.Sprintf("%s.%s.%s: %s", result.Type, result.Provider, result.Name, result.Error))
		} else {
			switch result.Status {
			case statusCreated:
				runSummary.AssetsCreated++
				overallSummary.AssetsCreated++
				printChange(symbolAdd, result.Type, result.Provider, result.Name, statusCreated)
			case statusUpdated:
				runSummary.AssetsUpdated++
				overallSummary.AssetsUpdated++
				printChange(symbolUpdate, result.Type, result.Provider, result.Name, statusUpdated)
			case statusUnchanged:
				overallSummary.AssetsUnchanged++
				printChange(symbolUnchange, result.Type, result.Provider, result.Name, statusUnchanged)
			case statusSkipped:
				// How much is closed is not shown.
				if result.Name == "" {
					continue
				}
				// An attach-only asset the catalog does not hold yet: nothing was written, and a later run attaches it once the asset exists.
				overallSummary.AssetsSkipped++
				printChange(symbolSkip, result.Type, result.Provider, result.Name, statusSkipped)
			}
		}
	}
}

func processLineageResults(results []LineageResult, runSummary *plugin.RunSummary, overallSummary *Summary) {
	for _, result := range results {
		if result.Error != "" {
			runSummary.ErrorsCount++
		} else {
			switch result.Status {
			case statusCreated:
				runSummary.LineageCreated++
				overallSummary.LineageCreated++
				printChange(symbolAdd, "lineage", result.Type, fmt.Sprintf("%s -> %s", result.Source, result.Target), statusCreated)
			case statusUpdated:
				runSummary.LineageUpdated++
				overallSummary.LineageUpdated++
				printChange(symbolUpdate, "lineage", result.Type, fmt.Sprintf("%s -> %s", result.Source, result.Target), statusUpdated)
			}
		}
	}
}

func processDocumentationResults(results []DocumentationResult, runSummary *plugin.RunSummary, overallSummary *Summary) {
	for _, result := range results {
		if result.Error != "" {
			runSummary.ErrorsCount++
		} else if result.Status == statusCreated {
			runSummary.DocumentationAdded++
			overallSummary.DocumentationAdded++
			printChange(symbolAdd, "documentation", result.Type, result.AssetMRN, statusCreated)
		}
	}
}

// processGlossaryResult folds what the server did to the glossary into
// the run and overall summaries. A server that knows nothing about
// glossary terms sends nothing, and the run reports nothing.
func processGlossaryResult(result *GlossaryResult, runSummary *plugin.RunSummary, overallSummary *Summary) {
	if result == nil {
		return
	}

	runSummary.GlossaryTermsCreated = result.TermsCreated
	runSummary.GlossaryTermsUpdated = result.TermsUpdated
	runSummary.GlossaryTermsRemoved = result.TermsRemoved
	runSummary.AssetsTermsLinked = result.AssetsLinked

	overallSummary.GlossaryTermsCreated += result.TermsCreated
	overallSummary.GlossaryTermsUpdated += result.TermsUpdated
	overallSummary.GlossaryTermsRemoved += result.TermsRemoved
	overallSummary.AssetsTermsLinked += result.AssetsLinked

	if result.TermsCreated > 0 {
		printChange(symbolAdd, "glossary", "", fmt.Sprintf("%d terms", result.TermsCreated), statusCreated)
	}
	if result.TermsUpdated > 0 {
		printChange(symbolUpdate, "glossary", "", fmt.Sprintf("%d terms", result.TermsUpdated), statusUpdated)
	}
	if result.TermsRemoved > 0 {
		printChange(symbolDelete, "glossary", "", fmt.Sprintf("%d terms", result.TermsRemoved), statusDeleted)
	}
	// A refused term is an error of the run, as a failed asset is.
	for _, f := range result.Failed {
		runSummary.ErrorsCount++
		overallSummary.ErrorsEncountered++
		printError(fmt.Sprintf("glossary.%s: %s", f.Name, f.Error))
	}
}

// statisticRequests carries the metrics a plugin measured while it was
// connected to the source. Only the plugin can take them, so they travel with
// the batch that carries the assets they belong to.
func statisticRequests(statistics []plugin.Statistic) []CreateStatisticRequest {
	requests := make([]CreateStatisticRequest, 0, len(statistics))
	for _, statistic := range statistics {
		requests = append(requests, CreateStatisticRequest{
			AssetMRN:   statistic.AssetMRN,
			MetricName: statistic.MetricName,
			Value:      statistic.Value,
		})
	}
	return requests
}

func convertExternalLinks(links []asset.ExternalLink) []map[string]string {
	result := make([]map[string]string, 0, len(links))
	for _, link := range links {
		result = append(result, map[string]string{
			"name": link.Name,
			"url":  link.URL,
		})
	}
	return result
}

func printProgress(message string) {
	fmt.Printf("\r  %s", message)
}

func clearProgress() {
	fmt.Print("\r\033[K")
}

func printAssetSummary(runSummary *plugin.RunSummary, overallSummary *Summary) {
	if overallSummary.AssetsUnchanged > 0 {
		printSuccess(fmt.Sprintf("Assets synced: %d created, %d updated, %d unchanged, %d deleted",
			runSummary.AssetsCreated, runSummary.AssetsUpdated, overallSummary.AssetsUnchanged, runSummary.AssetsDeleted))
	} else {
		printSuccess(fmt.Sprintf("Assets synced: %d created, %d updated, %d deleted",
			runSummary.AssetsCreated, runSummary.AssetsUpdated, runSummary.AssetsDeleted))
	}
}

func printSourceHeader(sourceName string) {
	fmt.Printf("📊 %s\n", sourceName)
	fmt.Printf("%s\n", strings.Repeat("-", len(sourceName)+4))
}

func printStep(message string) {
	fmt.Printf("  %s\n", message)
}

func printSuccess(message string) {
	fmt.Printf("  ✅ %s\n", message)
}

func printWarning(message string) {
	fmt.Printf("  ⚠️  %s\n", message)
}

func printError(message string) {
	fmt.Printf("  ❌ %s\n", message)
}

func printChange(symbol, resourceType, provider, name, action string) {
	var color string
	switch symbol {
	case symbolAdd:
		color = colorGreen
	case symbolUpdate:
		color = colorYellow
	case symbolUnchange:
		color = colorCyan
	case symbolDelete:
		color = colorRed
	default:
		color = colorReset
	}

	if provider != "" {
		fmt.Printf("  %s%s %s.%s.%s%s\n", color, symbol, resourceType, provider, name, colorReset)
	} else {
		fmt.Printf("  %s%s %s.%s%s\n", color, symbol, resourceType, name, colorReset)
	}
}

func printSummary(summary *Summary) {
	changes := []string{}

	if summary.AssetsCreated > 0 {
		changes = append(changes, fmt.Sprintf("%s%d created%s", colorGreen, summary.AssetsCreated, colorReset))
	}
	if summary.AssetsUpdated > 0 {
		changes = append(changes, fmt.Sprintf("%s%d updated%s", colorYellow, summary.AssetsUpdated, colorReset))
	}
	if summary.AssetsUnchanged > 0 {
		changes = append(changes, fmt.Sprintf("%s%d unchanged%s", colorCyan, summary.AssetsUnchanged, colorReset))
	}
	if summary.AssetsDeleted > 0 {
		changes = append(changes, fmt.Sprintf("%s%d deleted%s", colorRed, summary.AssetsDeleted, colorReset))
	}
	if summary.AssetsSkipped > 0 {
		changes = append(changes, fmt.Sprintf("%d skipped", summary.AssetsSkipped))
	}

	if len(changes) > 0 {
		fmt.Printf("Assets: %s\n", strings.Join(changes, ", "))
	}

	changes = []string{}
	if summary.LineageCreated > 0 {
		changes = append(changes, fmt.Sprintf("%s%d created%s", colorGreen, summary.LineageCreated, colorReset))
	}
	if summary.LineageUpdated > 0 {
		changes = append(changes, fmt.Sprintf("%s%d updated%s", colorYellow, summary.LineageUpdated, colorReset))
	}

	if len(changes) > 0 {
		fmt.Printf("Lineage: %s\n", strings.Join(changes, ", "))
	}

	if summary.DocumentationAdded > 0 {
		fmt.Printf("Documentation: %s%d added%s\n", colorGreen, summary.DocumentationAdded, colorReset)
	}

	changes = []string{}
	if summary.GlossaryTermsCreated > 0 {
		changes = append(changes, fmt.Sprintf("%s%d created%s", colorGreen, summary.GlossaryTermsCreated, colorReset))
	}
	if summary.GlossaryTermsUpdated > 0 {
		changes = append(changes, fmt.Sprintf("%s%d updated%s", colorYellow, summary.GlossaryTermsUpdated, colorReset))
	}
	if summary.GlossaryTermsRemoved > 0 {
		changes = append(changes, fmt.Sprintf("%s%d removed%s", colorRed, summary.GlossaryTermsRemoved, colorReset))
	}
	if summary.AssetsTermsLinked > 0 {
		changes = append(changes, fmt.Sprintf("%s%d assets linked%s", colorCyan, summary.AssetsTermsLinked, colorReset))
	}

	if len(changes) > 0 {
		fmt.Printf("Glossary: %s\n", strings.Join(changes, ", "))
	}

	if summary.ErrorsEncountered > 0 {
		fmt.Printf("Errors: %s%d encountered%s\n", colorRed, summary.ErrorsEncountered, colorReset)
		fmt.Printf("\n%s⚠️  Some operations completed with errors%s\n", colorYellow, colorReset)
	} else {
		fmt.Printf("\n%s✅ All operations completed successfully%s\n", colorGreen, colorReset)
	}

	fmt.Println()
}

func printDestroySummary(response *DestroyRunResponse, totalDeleted int, pipelineName string) {
	fmt.Printf("🗑️  Destruction Summary\n")
	fmt.Printf("Pipeline: %s\n", pipelineName)

	if totalDeleted > 0 {
		changes := []string{}
		if response.AssetsDeleted > 0 {
			changes = append(changes, fmt.Sprintf("%s%d assets%s", colorRed, response.AssetsDeleted, colorReset))
		}
		if response.LineageDeleted > 0 {
			changes = append(changes, fmt.Sprintf("%s%d lineage%s", colorRed, response.LineageDeleted, colorReset))
		}
		if response.DocumentationDeleted > 0 {
			changes = append(changes, fmt.Sprintf("%s%d docs%s", colorRed, response.DocumentationDeleted, colorReset))
		}
		if response.GlossaryTermsDeleted > 0 {
			changes = append(changes, fmt.Sprintf("%s%d glossary terms%s", colorRed, response.GlossaryTermsDeleted, colorReset))
		}

		fmt.Printf("Deleted: %s\n", strings.Join(changes, ", "))
		fmt.Printf("\n%s✅ All pipeline resources have been permanently deleted%s\n", colorGreen, colorReset)
	} else {
		fmt.Printf("\n%s⚠️  Nothing was deleted%s\n", colorYellow, colorReset)
	}
}
