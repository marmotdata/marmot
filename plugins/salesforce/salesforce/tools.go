package salesforce

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

// ToolsConfig bounds what the plugin's tools may read and change, on top of what the Salesforce user itself may do. It is the runner's own config, so a caller choosing a tool cannot widen it.
type ToolsConfig struct {
	CountObjects []string `json:"count_objects,omitempty" label:"Objects tools may count" description:"API names of the objects whose records tools may count. Empty allows no counts."`
	Reports      []string `json:"reports,omitempty" label:"Reports tools may run" description:"IDs of the reports whose results tools may read. Empty allows none."`
	CaseQueues   []string `json:"case_queues,omitempty" label:"Queues whose Cases tools may change" description:"IDs of the queues whose Cases tools may comment on or change the status of, while the queue owns the Case. Empty allows no changes."`
}

// queuePattern is a queue's ID: a group ID, which starts 00G.
var queuePattern = regexp.MustCompile(`^00G[A-Za-z0-9]{12}([A-Za-z0-9]{3})?$`)

// Validate checks the tools settings.
func (c *ToolsConfig) Validate() error {
	for _, n := range c.CountObjects {
		if !apiNamePattern.MatchString(n) {
			return fmt.Errorf("tools.count_objects: %q is not an API name", n)
		}
	}
	for _, id := range c.Reports {
		if !reportIDPattern.MatchString(id) {
			return fmt.Errorf("tools.reports: %q is not a report ID", id)
		}
	}
	for _, id := range c.CaseQueues {
		if !queuePattern.MatchString(id) {
			return fmt.Errorf("tools.case_queues: %q is not a queue ID", id)
		}
	}
	return nil
}

// sameID compares two record IDs in either form: an 18-character ID is its 15-character form with a checksum.
func sameID(a, b string) bool {
	if len(a) < 15 || len(b) < 15 {
		return false
	}
	return a[:15] == b[:15]
}

// countable returns the allowed object a name matches, spelt as the config spells it, or "".
func (c *ToolsConfig) countable(object string) string {
	if i := slices.IndexFunc(c.CountObjects, func(n string) bool { return strings.EqualFold(n, object) }); i >= 0 {
		return c.CountObjects[i]
	}
	return ""
}

func (c *ToolsConfig) readableReport(id string) bool {
	return slices.ContainsFunc(c.Reports, func(r string) bool { return sameID(r, id) })
}

func (c *ToolsConfig) writableQueue(owner string) bool {
	return slices.ContainsFunc(c.CaseQueues, func(q string) bool { return sameID(q, owner) })
}

// Target kinds, for policy to scope tools by what they touch.
const (
	kindCase   pluginsdk.TargetKind = "salesforce/case"
	kindObject pluginsdk.TargetKind = "salesforce/object"
	kindReport pluginsdk.TargetKind = "salesforce/report"
)

// Tool names.
const (
	toolCountRecords   = "count_records"
	toolReportResults  = "get_report_results"
	toolAddCaseComment = "add_case_comment"
	toolSetCaseStatus  = "set_case_status"
)

const (
	apiNameChars     = `[A-Za-z][A-Za-z0-9_]{0,79}`
	maxCommentLength = 4000
	// maxReportRows bounds the rows a report read returns.
	maxReportRows = 50
)

var reportIDPattern = regexp.MustCompile(`^00O` + `[A-Za-z0-9]{12}([A-Za-z0-9]{3})?$`)

// countOperators are the comparisons a count may filter with.
var countOperators = []string{"=", "!=", "<", "<=", ">", ">=", "LIKE"}

var caseParam = pluginsdk.ToolParam{
	Name: "case_number", Description: "Case number, such as 00001026", Type: pluginsdk.ParamString, Required: true, MaxLength: 30, Pattern: `[A-Za-z0-9-]{1,30}`,
}

// ToolSpecs is the plugin's tool manifest. The writes add a private comment to a Case and change a Case's status, each only on a Case an allowed queue owns. None changes any other object, a user or a setting. The reads count the records of an allowed object and read an allowed report's results.
func ToolSpecs() []pluginsdk.ToolSpec {
	return []pluginsdk.ToolSpec{
		{
			Name:        toolAddCaseComment,
			Version:     1,
			Title:       "Add a comment to a Case",
			Description: "Adds a private comment, which the customer does not see, to a Case an allowed queue owns, with a line naming the task run. Salesforce notifies the Case's followers, and a comment a tool adds is not taken back.",
			Targets:     []pluginsdk.TargetKind{kindCase},
			Params: []pluginsdk.ToolParam{caseParam, {
				Name: "comment", Description: "Text of the comment: what was found or done and links to the evidence. Marmot adds a line naming the task run", Type: pluginsdk.ParamString, Required: true, MaxLength: maxCommentLength, Multiline: true,
			}},
			// Irreversible, which the SDK ranks costly at least: the comment is seen by the people working the Case and stays in its history.
			Reversibility: pluginsdk.ReversibilityIrreversible,
			Risk:          pluginsdk.RiskCostly,
		},
		{
			Name:          toolSetCaseStatus,
			Version:       1,
			Title:         "Change a Case's status",
			Description:   "Sets the status of a Case an allowed queue owns to one of the active values of the org's Case status picklist. Undone by setting back the status it had, which the result names.",
			Targets:       []pluginsdk.TargetKind{kindCase},
			Params:        []pluginsdk.ToolParam{caseParam, {Name: "status", Description: "New status, an active value of the Case status picklist, such as Working", Type: pluginsdk.ParamString, Required: true, MaxLength: 255}},
			Reversibility: pluginsdk.ReversibilityReversible,
			Risk:          pluginsdk.RiskBounded,
			Inverse:       toolSetCaseStatus,
		},
		{
			Name:        toolCountRecords,
			Version:     1,
			Title:       "Count records",
			Description: "Counts the records of an allowed object where one field compares to a value, such as Case where Priority = High. Returns the count only, never a record.",
			Targets:     []pluginsdk.TargetKind{kindObject},
			Params: []pluginsdk.ToolParam{
				{Name: "object", Description: "API name of the object, such as Case", Type: pluginsdk.ParamString, Required: true, MaxLength: 80, Pattern: apiNameChars},
				{Name: "field", Description: "API name of a filterable field of the object", Type: pluginsdk.ParamString, Required: true, MaxLength: 80, Pattern: apiNameChars},
				{Name: "operator", Description: "Comparison. LIKE takes % and _ wildcards", Type: pluginsdk.ParamEnum, Required: true, Enum: countOperators},
				{Name: "value", Description: "Value to compare with, written as the field's type: text, a number, true or false, a date such as 2026-01-31 or a date and time such as 2026-01-31T09:00:00Z. Empty compares with null", Type: pluginsdk.ParamString, MaxLength: 255},
			},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
		{
			Name:          toolReportResults,
			Version:       1,
			Title:         "Read a report's results",
			Description:   "Runs an allowed report as the signed-in user and returns its columns, its grand totals and up to 50 detail rows. Cell values are text people entered in Salesforce.",
			Targets:       []pluginsdk.TargetKind{kindReport},
			Params:        []pluginsdk.ToolParam{{Name: "report_id", Description: "ID of the report, as the catalog shows it", Type: pluginsdk.ParamString, Required: true, MaxLength: 18, Pattern: "00O" + `[A-Za-z0-9]{12}([A-Za-z0-9]{3})?`}},
			Reversibility: pluginsdk.ReversibilityReadOnly,
			Risk:          pluginsdk.RiskRead,
		},
	}
}

// Tools returns the plugin's tool manifest.
func (s *Source) Tools() []pluginsdk.ToolSpec {
	return ToolSpecs()
}

// PlanTool previews a write without changing anything.
func (s *Source) PlanTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	e, err := s.newEngine(ctx, rawConfig, req.Origin)
	if err != nil {
		return nil, err
	}
	plan, err := e.Plan(ctx, req)
	return plan, wireError(err)
}

// ExecuteTool runs a read, or a write against the state its plan saw.
func (s *Source) ExecuteTool(ctx context.Context, rawConfig pluginsdk.RawConfig, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	e, err := s.newEngine(ctx, rawConfig, req.Origin)
	if err != nil {
		return nil, err
	}
	result, err := e.Execute(ctx, req)
	return result, wireError(err)
}

var (
	// ErrStale is returned when the target changed after it was planned.
	ErrStale = errors.New("changed since the tool was planned; plan it again")
	// ErrOutOfScope is returned for an object, report or Case the runner's config does not let tools use.
	ErrOutOfScope = errors.New("outside the tools scope")
	// ErrState refuses a change the target's state does not allow, such as a status the Case already has.
	ErrState = errors.New("not in a state that allows this")
	// ErrNotFound is returned for a Case, object or field Salesforce does not return.
	ErrNotFound = errors.New("not found")
	// ErrInvalid is returned for a value the target does not accept, such as a status outside the picklist.
	ErrInvalid = errors.New("not accepted")
)

// wireError gives a refusal the gRPC code that says what to do about it, so Marmot can tell "plan it again" from "not allowed here" from a fault.
func wireError(err error) error {
	if err == nil {
		return nil
	}
	if _, ok := status.FromError(err); ok {
		return err
	}
	switch {
	case errors.Is(err, ErrStale), errors.Is(err, ErrState):
		return status.Error(codes.FailedPrecondition, err.Error())
	case errors.Is(err, ErrOutOfScope):
		return status.Error(codes.PermissionDenied, err.Error())
	case errors.Is(err, ErrNotFound):
		return status.Error(codes.NotFound, err.Error())
	case errors.Is(err, ErrInvalid):
		return status.Error(codes.InvalidArgument, err.Error())
	}
	switch statusOf(err) {
	case http.StatusUnauthorized, http.StatusForbidden:
		return status.Error(codes.PermissionDenied, err.Error())
	case http.StatusNotFound:
		return status.Error(codes.NotFound, err.Error())
	case http.StatusPreconditionFailed:
		return status.Error(codes.FailedPrecondition, ErrStale.Error())
	case http.StatusBadRequest:
		return status.Error(codes.FailedPrecondition, err.Error())
	}
	return err
}

const footerPrefix = "\n\n[Posted by Marmot, " + pluginsdk.TaskRunOrigin

// engine plans and executes the plugin's tools.
type engine struct {
	c      *client
	config *Config
	origin string
}

func (s *Source) newEngine(ctx context.Context, rawConfig pluginsdk.RawConfig, origin string) (*engine, error) {
	st, err := s.loadConfig(rawConfig)
	if err != nil {
		return nil, err
	}
	// The SDK has already refused an origin that is not printable ASCII without spaces, so it cannot split the header.
	c, err := s.newAPIClient(ctx, st, fmt.Sprintf("marmot-plugin-salesforce/tools (origin %s)", origin))
	if err != nil {
		return nil, err
	}
	return &engine{c: c, config: st.Config, origin: origin}, nil
}

func (e *engine) footer() string {
	return footerPrefix + strings.TrimPrefix(e.origin, pluginsdk.TaskRunOrigin) + "]"
}

// prepared is what a write would do, worked out against live state.
type prepared struct {
	target       string
	summary      string
	before       any
	after        any
	precondition string
	warnings     []string
	// run makes the change; only Execute calls it.
	run func(ctx context.Context) (after any, undo *pluginsdk.ToolRequest, err error)
}

// Plan previews a write. Every call it makes is a read.
func (e *engine) Plan(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolPlan, error) {
	if _, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, false); err != nil {
		return nil, err
	}
	p, err := e.prepare(ctx, req)
	if err != nil {
		return nil, err
	}
	before, after, err := marshalPair(p.before, p.after)
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolPlan{
		Target: p.target, TargetKind: kindCase, Summary: p.summary, Before: before, After: after,
		Precondition: p.precondition, Warnings: p.warnings,
	}, nil
}

// Execute runs a read, or a write only if its Case is still as its plan saw it: a fresh read of SystemModstamp just before the write, and for a status change Salesforce's own If-Unmodified-Since check on the update.
func (e *engine) Execute(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	spec, err := pluginsdk.CheckToolRequest(ToolSpecs(), req, true)
	if err != nil {
		return nil, err
	}
	if spec.ReadOnly() {
		return e.read(ctx, req)
	}
	p, err := e.prepare(ctx, req)
	if err != nil {
		return nil, err
	}
	if p.precondition != req.Precondition {
		return nil, fmt.Errorf("%s %w (planned at %s, now %s)", p.target, ErrStale, req.Precondition, p.precondition)
	}
	afterState, undo, err := p.run(ctx)
	if err != nil {
		return nil, err
	}
	before, after, err := marshalPair(p.before, afterState)
	if err != nil {
		// The change has happened; failing now would report it as not.
		before, after = nil, nil
	}
	return &pluginsdk.ToolResult{
		Target: p.target, TargetKind: kindCase, Summary: p.summary, Before: before, After: after, Undo: undo, Warnings: p.warnings,
	}, nil
}

func marshalPair(before, after any) (json.RawMessage, json.RawMessage, error) {
	b, err := json.Marshal(before)
	if err != nil {
		return nil, nil, err
	}
	a, err := json.Marshal(after)
	if err != nil {
		return nil, nil, err
	}
	return b, a, nil
}

func (e *engine) prepare(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	switch req.Tool {
	case toolAddCaseComment:
		return e.addCaseComment(ctx, req)
	case toolSetCaseStatus:
		return e.setCaseStatus(ctx, req)
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

// caseRecord is what the tools read of a Case. Of the people on a Case only the owner's ID is read.
type caseRecord struct {
	ID             string `json:"Id"`
	CaseNumber     string `json:"CaseNumber"`
	Status         string `json:"Status"`
	OwnerID        string `json:"OwnerId"`
	IsClosed       bool   `json:"IsClosed"`
	SystemModstamp string `json:"SystemModstamp"`
}

// scopedCase reads a Case by number and refuses it unless an allowed queue owns it.
func (e *engine) scopedCase(ctx context.Context, number string) (*caseRecord, error) {
	rows, err := queryAll[caseRecord](ctx, e.c, "SELECT Id, CaseNumber, Status, OwnerId, IsClosed, SystemModstamp FROM Case WHERE CaseNumber = "+soqlString(number)+" LIMIT 1")
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 || !idPattern.MatchString(rows[0].ID) {
		return nil, fmt.Errorf("case %s: %w", number, ErrNotFound)
	}
	cs := rows[0]
	if !e.config.Tools.writableQueue(cs.OwnerID) {
		return nil, fmt.Errorf("case %s is owned by %s, which is %w: allow its queue in tools.case_queues", number, cs.OwnerID, ErrOutOfScope)
	}
	return &cs, nil
}

// caseVersion is the precondition for a change to a Case: when Salesforce last changed it.
func caseVersion(cs *caseRecord) string {
	return "modstamp:" + cs.SystemModstamp
}

func (e *engine) addCaseComment(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	cs, err := e.scopedCase(ctx, req.StringParam("case_number"))
	if err != nil {
		return nil, err
	}
	body := req.StringParam("comment") + e.footer()
	p := &prepared{
		target:       "case/" + cs.CaseNumber,
		summary:      fmt.Sprintf("Add a private comment to Case %s", cs.CaseNumber),
		after:        map[string]any{"comment": body, "published": false},
		precondition: caseVersion(cs),
		warnings:     []string{"A Case comment stays in the Case's history; this tool does not remove it."},
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		var out struct {
			ID      string `json:"id"`
			Success bool   `json:"success"`
		}
		comment := map[string]any{"ParentId": cs.ID, "CommentBody": body, "IsPublished": false}
		if err := e.c.write(ctx, http.MethodPost, e.c.dataPath("/sobjects/CaseComment/"), comment, nil, &out); err != nil {
			return nil, nil, err
		}
		return map[string]any{"comment_id": out.ID, "comment": body, "published": false}, nil, nil
	}
	return p, nil
}

// statusValues returns the active values of the Case status picklist.
func (e *engine) statusValues(ctx context.Context) ([]string, error) {
	d, err := e.c.describe(ctx, "Case")
	if err != nil {
		return nil, err
	}
	f := d.field("Status")
	if f == nil {
		return nil, fmt.Errorf("the Case object has no Status field: %w", ErrNotFound)
	}
	var values []string
	for _, v := range f.PicklistValues {
		if v.Active {
			values = append(values, v.Value)
		}
	}
	return values, nil
}

// unmodifiedSince is the If-Unmodified-Since value that lets an update through only while the record is unchanged since a SystemModstamp. HTTP dates have whole seconds, so the stamp is rounded up to the next one.
func unmodifiedSince(stamp string) (string, error) {
	t, err := time.Parse("2006-01-02T15:04:05.000-0700", stamp)
	if err != nil {
		t, err = time.Parse(time.RFC3339Nano, stamp)
	}
	if err != nil {
		return "", fmt.Errorf("reading the Case's SystemModstamp %q: %w", stamp, err)
	}
	return t.UTC().Truncate(time.Second).Add(time.Second).Format(http.TimeFormat), nil
}

func (e *engine) setCaseStatus(ctx context.Context, req pluginsdk.ToolRequest) (*prepared, error) {
	cs, err := e.scopedCase(ctx, req.StringParam("case_number"))
	if err != nil {
		return nil, err
	}
	values, err := e.statusValues(ctx)
	if err != nil {
		return nil, err
	}
	want := req.StringParam("status")
	i := slices.IndexFunc(values, func(v string) bool { return strings.EqualFold(v, want) })
	if i < 0 {
		return nil, fmt.Errorf("status %q is %w: the Case status picklist's active values are %s", want, ErrInvalid, strings.Join(values, ", "))
	}
	want = values[i]
	if cs.Status == want {
		return nil, fmt.Errorf("case %s already has status %s: %w", cs.CaseNumber, want, ErrState)
	}
	since, err := unmodifiedSince(cs.SystemModstamp)
	if err != nil {
		return nil, err
	}
	p := &prepared{
		target:       "case/" + cs.CaseNumber,
		summary:      fmt.Sprintf("Change the status of Case %s from %s to %s", cs.CaseNumber, cs.Status, want),
		before:       map[string]string{"status": cs.Status},
		after:        map[string]string{"status": want},
		precondition: caseVersion(cs),
	}
	if !slices.Contains(values, cs.Status) {
		p.warnings = append(p.warnings, "The Case's current status is not an active picklist value, so the undo will be refused.")
	}
	p.run = func(ctx context.Context) (any, *pluginsdk.ToolRequest, error) {
		header := http.Header{"If-Unmodified-Since": {since}}
		if err := e.c.write(ctx, http.MethodPatch, e.c.dataPath("/sobjects/Case/"+cs.ID), map[string]string{"Status": want}, header, nil); err != nil {
			return nil, nil, err
		}
		undo := &pluginsdk.ToolRequest{Tool: toolSetCaseStatus, Params: map[string]any{"case_number": cs.CaseNumber, "status": cs.Status}}
		return map[string]string{"status": want}, undo, nil
	}
	return p, nil
}

// read answers a read tool.
func (e *engine) read(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	switch req.Tool {
	case toolCountRecords:
		return e.countRecords(ctx, req)
	case toolReportResults:
		return e.reportResults(ctx, req)
	}
	return nil, fmt.Errorf("unknown tool %q", req.Tool)
}

var (
	datePattern     = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}$`)
	dateTimePattern = regexp.MustCompile(`^\d{4}-\d{2}-\d{2}T\d{2}:\d{2}:\d{2}(\.\d{1,3})?(Z|[+-]\d{2}:\d{2})$`)
)

// literal writes a value as a SOQL literal of a field's type, refusing one the type cannot hold, so the value can never become more than one literal.
func literal(f *fieldDescribe, operator, value string) (string, error) {
	if value == "" {
		if operator != "=" && operator != "!=" {
			return "", fmt.Errorf("compare with null using = or !=: %w", ErrInvalid)
		}
		return "null", nil
	}
	if operator == "LIKE" {
		switch f.Type {
		case "string", "textarea", "picklist", "multipicklist", "email", "phone", "url", "combobox", "id", "reference":
			return soqlString(value), nil
		}
		return "", fmt.Errorf("LIKE works on text fields, and %s is %s: %w", f.Name, f.Type, ErrInvalid)
	}
	switch f.Type {
	case "int", "double", "currency", "percent", "long":
		if _, err := strconv.ParseFloat(value, 64); err != nil {
			return "", fmt.Errorf("%s is a number field, and %q is not a number: %w", f.Name, value, ErrInvalid)
		}
		return value, nil
	case "boolean":
		if value != "true" && value != "false" {
			return "", fmt.Errorf("%s is a checkbox, so compare with true or false: %w", f.Name, ErrInvalid)
		}
		return value, nil
	case "date":
		if !datePattern.MatchString(value) {
			return "", fmt.Errorf("%s is a date field, written such as 2026-01-31: %w", f.Name, ErrInvalid)
		}
		return value, nil
	case "datetime":
		if !dateTimePattern.MatchString(value) {
			return "", fmt.Errorf("%s is a date and time field, written such as 2026-01-31T09:00:00Z: %w", f.Name, ErrInvalid)
		}
		return value, nil
	case "base64", "address", "location", "anyType", "complexvalue":
		return "", fmt.Errorf("%s cannot be compared: %w", f.Name, ErrInvalid)
	}
	return soqlString(value), nil
}

func (e *engine) countRecords(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	object := e.config.Tools.countable(req.StringParam("object"))
	if object == "" {
		return nil, fmt.Errorf("object %s is %w: allow it in tools.count_objects", req.StringParam("object"), ErrOutOfScope)
	}
	d, err := e.c.describe(ctx, object)
	if err != nil {
		if statusOf(err) == http.StatusNotFound {
			return nil, fmt.Errorf("object %s: %w", object, ErrNotFound)
		}
		return nil, err
	}
	f := d.field(req.StringParam("field"))
	if f == nil {
		return nil, fmt.Errorf("field %s of %s: %w", req.StringParam("field"), d.Name, ErrNotFound)
	}
	if !f.Filterable {
		return nil, fmt.Errorf("field %s of %s cannot be filtered on: %w", f.Name, d.Name, ErrInvalid)
	}
	operator := req.StringParam("operator")
	lit, err := literal(f, operator, req.StringParam("value"))
	if err != nil {
		return nil, err
	}
	soql := "SELECT COUNT() FROM " + d.Name + " WHERE " + f.Name + " " + operator + " " + lit
	total, err := e.c.query(ctx, soql, func([]json.RawMessage) (bool, error) { return false, nil })
	if err != nil {
		return nil, err
	}
	out, err := json.Marshal(map[string]any{"object": d.Name, "field": f.Name, "operator": operator, "value": req.StringParam("value"), "count": total})
	if err != nil {
		return nil, err
	}
	return &pluginsdk.ToolResult{Target: "object/" + d.Name, TargetKind: kindObject, Summary: fmt.Sprintf("%d %s records where %s %s %s", total, d.Name, f.Name, operator, lit), Output: out}, nil
}

// reportRun is what the plugin reads of a report run with its details.
type reportRun struct {
	Attributes struct {
		ReportName string `json:"reportName"`
	} `json:"attributes"`
	ReportExtendedMetadata struct {
		DetailColumnInfo map[string]struct {
			Label string `json:"label"`
		} `json:"detailColumnInfo"`
		AggregateColumnInfo map[string]struct {
			Label string `json:"label"`
		} `json:"aggregateColumnInfo"`
	} `json:"reportExtendedMetadata"`
	ReportMetadata struct {
		DetailColumns []string `json:"detailColumns"`
		Aggregates    []string `json:"aggregates"`
	} `json:"reportMetadata"`
	FactMap map[string]struct {
		Rows []struct {
			DataCells []struct {
				Label string `json:"label"`
			} `json:"dataCells"`
		} `json:"rows"`
		Aggregates []struct {
			Label string `json:"label"`
		} `json:"aggregates"`
	} `json:"factMap"`
	AllData bool `json:"allData"`
}

func (e *engine) reportResults(ctx context.Context, req pluginsdk.ToolRequest) (*pluginsdk.ToolResult, error) {
	id := req.StringParam("report_id")
	if !e.config.Tools.readableReport(id) {
		return nil, fmt.Errorf("report %s is %w: allow it in tools.reports", id, ErrOutOfScope)
	}
	var run reportRun
	q := map[string][]string{"includeDetails": {"true"}}
	if err := e.c.get(ctx, e.c.dataPath("/analytics/reports/"+id), q, &run); err != nil {
		return nil, err
	}
	columns := make([]string, 0, len(run.ReportMetadata.DetailColumns))
	for _, c := range run.ReportMetadata.DetailColumns {
		columns = append(columns, firstNonEmpty(oneLine(run.ReportExtendedMetadata.DetailColumnInfo[c].Label), c))
	}
	totals := map[string]string{}
	grand := run.FactMap["T!T"]
	for i, a := range run.ReportMetadata.Aggregates {
		if i < len(grand.Aggregates) {
			totals[firstNonEmpty(oneLine(run.ReportExtendedMetadata.AggregateColumnInfo[a].Label), a)] = oneLine(grand.Aggregates[i].Label)
		}
	}
	rows := [][]string{}
	for _, r := range grand.Rows {
		if len(rows) == maxReportRows {
			break
		}
		cells := make([]string, 0, len(r.DataCells))
		for _, c := range r.DataCells {
			cells = append(cells, capText(oneLine(c.Label), 512))
		}
		rows = append(rows, cells)
	}
	output := map[string]any{
		"report_id": id, "name": oneLine(run.Attributes.ReportName), "columns": columns, "totals": totals, "rows": rows,
		"truncated": len(grand.Rows) > len(rows) || !run.AllData,
	}
	out, err := json.Marshal(output)
	if err != nil {
		return nil, err
	}
	for len(out) > pluginsdk.MaxReadOutputBytes && len(rows) > 0 {
		rows = rows[:len(rows)/2]
		output["rows"], output["truncated"] = rows, true
		if out, err = json.Marshal(output); err != nil {
			return nil, err
		}
	}
	return &pluginsdk.ToolResult{Target: "report/" + id, TargetKind: kindReport, Summary: fmt.Sprintf("Results of report %s", firstNonEmpty(oneLine(run.Attributes.ReportName), id)), Output: out, Untrusted: true}, nil
}
