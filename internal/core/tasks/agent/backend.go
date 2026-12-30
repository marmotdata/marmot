package agent

import (
	"context"
	"encoding/json"
	"time"

	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// Backend is everything the agent can reach. The caller binds one to the
// principal a task runs as and to the task's scope, so every call is the
// call that principal would make: same permission checks, same audit.
//
// A method returns a *ToolError for an outcome the model should hear
// about (not found, denied, a query the database refused). Any other
// error is treated as internal: it is logged and the model is told only
// that the tool failed.
type Backend interface {
	SearchCatalog(ctx context.Context, in CatalogSearch) (*CatalogPage, error)
	GetAsset(ctx context.Context, mrn string) (*AssetDetail, error)
	ListSources(ctx context.Context) ([]Source, error)
	ListTables(ctx context.Context, source, search string) ([]SourceTable, error)
	Query(ctx context.Context, source, statement string, maxRows int) (*QueryData, error)
	SearchKnowledge(ctx context.Context, in KnowledgeSearch) (*KnowledgePage, error)
	ReadKnowledge(ctx context.Context, mrn string) (*KnowledgeEntry, error)
	RecentPipelineRuns(ctx context.Context, in PipelineRunSearch) (*PipelineRunPage, error)
}

// ToolError is a tool outcome the model is told about.
type ToolError struct {
	// Denied marks a permission refusal, as opposed to a failure.
	Denied bool
	// Declined marks a change that a person declined before, so that asking for it again is no news.
	Declined bool
	// QueryID is the query audit entry, when the governed query made one.
	QueryID string
	Message string
	// Note is what the catalog says of the tables a failed query names. The model is told it after Message, and the run's record keeps Message alone.
	Note string
	// From says where Message came from. Unset, it cannot be traced, as with what a plugin or a database said.
	From sensitivity.Origin
}

func (e *ToolError) Error() string { return e.Message }

// CatalogSearch is a catalog search request.
type CatalogSearch struct {
	Query string
	Types []string
	Limit int
}

// CatalogPage is one page of catalog search results.
type CatalogPage struct {
	Assets []AssetSummary
	Total  int
}

// AssetSummary is an asset as a search lists it.
type AssetSummary struct {
	MRN         string   `json:"mrn"`
	Name        string   `json:"name"`
	Type        string   `json:"type"`
	Providers   []string `json:"providers,omitempty"`
	Description string   `json:"description,omitempty"`
	Tags        []string `json:"tags,omitempty"`
	// Owners are the people and teams it belongs to by name, without anyone whose account is closed. An asset with nobody to ask says so with an empty list.
	Owners []string `json:"owners"`
	// Replaced says which table somebody said to use in its place.
	Replaced string `json:"replaced,omitempty"`
}

// AssetDetail is an asset with its schema and metadata.
type AssetDetail struct {
	AssetSummary
	// Key says what one row of a table is, in words.
	Key     string        `json:"key,omitempty"`
	Columns []AssetColumn `json:"columns,omitempty"`
	// Joins are what its columns refer to by Marmot's own count, in words, where nobody declared it.
	Joins []string `json:"joins_found,omitempty"`
	// SameSums are the rows of it that add up to the same as other rows, so that a sum over both is too high.
	SameSums []string `json:"rows_that_add_up_to_the_same,omitempty"`
	// PointedFrom is what points to its columns, a line for each that something does.
	PointedFrom []string `json:"pointed_from,omitempty"`
	// MoreColumns is how many columns are not shown.
	MoreColumns int               `json:"columns_not_shown,omitempty"`
	Metadata    map[string]string `json:"metadata,omitempty"`
	// HeldBack says why an asset that is a knowledge entry is not to be relied on.
	HeldBack string `json:"do_not_rely_on_it,omitempty"`
}

// AssetColumn is one field of an asset's schema.
type AssetColumn struct {
	Name string `json:"name"`
	Type string `json:"type,omitempty"`
	// PointsTo is the column of another table it refers to.
	PointsTo    string `json:"points_to,omitempty"`
	Description string `json:"description,omitempty"`
	// Declared is every value it may hold, for one whose source says so elsewhere than in its type.
	Declared string `json:"declared,omitempty"`
	// Held is what Marmot counted in it, and when.
	Held string `json:"held,omitempty"`
	// PeopleSay is what people wrote of it: a description, glossary terms or both.
	PeopleSay string `json:"people_say,omitempty"`
}

// KnowledgeSearch asks for the organisation's written knowledge: by words,
// or everything that applies to one asset.
type KnowledgeSearch struct {
	Query string
	// About is an asset's MRN; the entries that apply to it are returned.
	About string
	Kinds []string
	Limit int
}

// KnowledgePage is the knowledge a search found.
type KnowledgePage struct {
	Entries []KnowledgeSummary
	Total   int
}

// KnowledgeSummary is a knowledge entry as a search lists it.
type KnowledgeSummary struct {
	// ID is the entry's asset id, kept for the run record and never shown
	// to the model, which works by MRN.
	ID      string `json:"-"`
	MRN     string `json:"mrn"`
	Title   string `json:"title"`
	Kind    string `json:"kind"`
	Status  string `json:"status,omitempty"`
	Summary string `json:"summary,omitempty"`
	// ReviewBy is the date it is to be looked at again, and Owners who by.
	ReviewBy string   `json:"review_by,omitempty"`
	Owners   []string `json:"owners,omitempty"`
	// AppliesVia says why an entry found by About applies: linked to the
	// asset itself, to something that contains it, or matched by a rule.
	AppliesVia string `json:"applies_via,omitempty"`
}

// KnowledgeEntry is one knowledge entry in full.
type KnowledgeEntry struct {
	KnowledgeSummary
	Fields map[string]any `json:"fields,omitempty"`
	// SupersededBy names the entries that replace this one.
	SupersededBy []string `json:"superseded_by,omitempty"`
	Writeup      string   `json:"writeup,omitempty"`
	// WriteupCut says the write-up was longer than what is shown.
	WriteupCut bool `json:"writeup_cut,omitempty"`
	// SourceTexts is what sources hold of the entry, such as a page of a wiki.
	SourceTexts []SourceText `json:"source_texts,omitempty"`
	// HeldBack says why the entry is not to be relied on until someone looks at it.
	HeldBack string `json:"do_not_rely_on_it,omitempty"`
}

// SourceText is a text of an entry that people wrote somewhere else than in Marmot.
type SourceText struct {
	From string `json:"from"`
	URL  string `json:"url,omitempty"`
	Text string `json:"text,omitempty"`
	// Cut says the text was longer than what is shown.
	Cut bool `json:"cut,omitempty"`
	// NotShown says why the text is left out.
	NotShown string `json:"not_shown,omitempty"`
}

// PipelineRunSearch asks for the ingestion runs that started since a time,
// newest first.
type PipelineRunSearch struct {
	Since time.Time
	// Status keeps runs in one state: running, completed, failed or
	// cancelled. Empty keeps every run.
	Status string
	// Pipeline keeps one pipeline's runs.
	Pipeline string
	Limit    int
}

// PipelineRunPage is the runs a search found.
type PipelineRunPage struct {
	Runs []PipelineRun
	// More says the limit left out runs that started in the window.
	More bool
}

// PipelineRun is one ingestion run: a pipeline loading its source into the
// catalog.
type PipelineRun struct {
	Pipeline      string     `json:"pipeline"`
	Source        string     `json:"source,omitempty"`
	Status        string     `json:"status"`
	StartedAt     time.Time  `json:"started_at"`
	FinishedAt    *time.Time `json:"finished_at,omitempty"`
	AssetsCreated int        `json:"assets_created"`
	AssetsUpdated int        `json:"assets_updated"`
	AssetsDeleted int        `json:"assets_deleted"`
	// Warnings is how many warnings a run that succeeded left. Their text is written outside Marmot, so only the number is told.
	Warnings int `json:"warnings,omitempty"`
	// Error is why a failed run failed, cut short.
	Error string `json:"error,omitempty"`
}

// Source is a queryable source.
type Source struct {
	Name        string `json:"name"`
	Type        string `json:"type,omitempty"`
	Description string `json:"description,omitempty"`
}

// SourceTable is a catalogued table a source can query.
type SourceTable struct {
	MRN             string `json:"mrn"`
	Name            string `json:"name"`
	Schema          string `json:"schema,omitempty"`
	Description     string `json:"description,omitempty"`
	SampleStatement string `json:"sample_statement,omitempty"`
	RowCount        *int64 `json:"row_count,omitempty"`
	// Alike is set when nothing matches the search and the name is only spelt like it.
	Alike bool `json:"-"`
	// Replaced says which table somebody said to use in its place.
	Replaced string `json:"replaced,omitempty"`
}

// QueryData is the outcome of a governed query.
type QueryData struct {
	QueryID   string
	Columns   []QueryColumn
	Rows      [][]any
	Truncated bool
	// Notes is what the catalog says of the tables read that bears on the statement, a line each.
	Notes []string
	// From says which tables the rows came from. Unset, they cannot be traced.
	From sensitivity.Origin
}

// QueryColumn is one column of a query result.
type QueryColumn struct {
	Name string
	Type string
}

// StepKind says what a step in the run record is.
type StepKind string

const (
	// StepMessage is text the model wrote while working.
	StepMessage StepKind = "message"
	// StepTool is a tool call and its outcome.
	StepTool StepKind = "tool"
	// StepNote is something the harness did or decided.
	StepNote StepKind = "note"
)

// StepStatus is the outcome of a step.
type StepStatus string

const (
	// StepOK is a step that did what was asked.
	StepOK StepStatus = "ok"
	// StepError is a tool call that failed.
	StepError StepStatus = "error"
	// StepDenied is a tool call the permission checks refused.
	StepDenied StepStatus = "denied"
	// StepRejected is a tool call the harness itself refused: a write
	// statement, a source outside the task's scope, an untraced number.
	StepRejected StepStatus = "rejected"
)

// Step is one entry in the record of a run.
type Step struct {
	Kind     StepKind
	Tool     string
	Input    json.RawMessage
	Summary  string
	Status   StepStatus
	QueryID  string
	Duration time.Duration
	// Handle is the step's handle (q1, o1, ...) when a proposal may cite it.
	Handle string
	// Kept is how sensitive the words in it are that the run's model was not given, and empty when there are none. The run's class says nothing of those.
	Kept sensitivity.Class
	// Output is what an observation returned, bounded, kept so the people
	// who approve can read the evidence a proposal cites.
	Output string
}

// Recorder receives the steps of a run as they happen.
type Recorder interface {
	Record(ctx context.Context, step Step)
}

// UsageRecorder is a Recorder that also keeps the running totals, so a
// run that dies halfway still has what it spent on record.
type UsageRecorder interface {
	RecordUsage(ctx context.Context, usage Usage)
}
