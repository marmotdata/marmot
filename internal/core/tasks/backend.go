package tasks

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/marmotdata/plugin-sdk/mrn"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/core/actions"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/ownership"
	"github.com/marmotdata/marmot/internal/core/pipelinetools"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/tablefacts"
	"github.com/marmotdata/marmot/internal/core/tasks/agent"
)

// governed is the agent's backend for one run. It holds no access of its own: every call re-resolves the run-as principal, so a grant revoked mid-run applies to the next tool call, and every call goes through the same services, checks and audit a request from that principal would.
type governed struct {
	svc      *Service
	runAs    RunAs
	sources  []string
	taskName string
	// runID marks every query the run makes with its origin, task_run:<id>, so the query log, and a serving plugin's audit for a served source, can be traced back to the run.
	runID  string
	taskID string
	// owner is who the task belonged to when the run started, whose right to a service account the run rests on.
	owner *TaskOwner
	// stop ends the run with why.
	stop context.CancelCauseFunc
	// alertTargets are the objects the cluster problems and alerts that started the run are about. A proposal must act on one of them unless its binding allows any target.
	alertTargets []*agent.AlertTarget
	// webhook is set when anything that started the run came to a webhook, held and coalesced events included.
	webhook bool
	// outsideText is set when an alert Marmot fetched had a part in starting the run, or the run was told what an event says in words others wrote.
	outsideText bool
	// byEvent is set when an event had a part in starting the run, whatever it was told of it. Someone outside may have caused the event, and with it chosen what the run looks up.
	byEvent bool
	// toldOutside is set when the run was told text from outside Marmot as it started, also as part of its last result.
	toldOutside bool
	// proposed are the changes the run asked for, in order. A run makes its calls one at a time.
	proposed []string
	// lost is set when the answer to a proposal was no answer, until the changes on record are read.
	lost bool
	// reads are what the run read that returned data, which decide whether a write may run without approval.
	readsMu sync.Mutex
	reads   []runRead
}

func (g *governed) identity(ctx context.Context) (Identity, context.Context, error) {
	if g.stop != nil {
		why, err := g.svc.store.stopping(ctx, g.runID)
		if err != nil {
			return nil, ctx, err
		}
		if why != nil {
			g.stop(why)
			return nil, ctx, &agent.ToolError{Denied: true, From: agent.FromCatalog, Message: "This run was stopped, so nothing was done."}
		}
	}
	id, err := g.svc.actsAs(ctx, g.owner, g.runAs)
	if err != nil {
		if errors.Is(err, ErrRunAsUnavailable) {
			if g.stop != nil {
				// It would only be refused again, so the run ends here and the task waits for someone to look at it
				msg := cannotAct(g.runAs, err)
				g.stop(&errAccessLost{msg})
				g.svc.pauseBroken(context.WithoutCancel(ctx), &Task{ID: g.taskID, RunAs: g.runAs, Owner: g.owner}, msg)
			}
			return nil, ctx, &agent.ToolError{Denied: true, From: agent.FromCatalog, Message: "The principal this task runs as can no longer act."}
		}
		return nil, ctx, err
	}
	return id, id.Context(ctx), nil
}

// inScope reports whether the task may use a source. An empty list means every source the principal may query.
func (g *governed) inScope(source string) bool {
	return len(g.sources) == 0 || slices.Contains(g.sources, source)
}

func (g *governed) outOfScope(source string) error {
	return &agent.ToolError{
		Denied:  true,
		From:    agent.FromCatalog,
		Message: fmt.Sprintf("Source %q is not one this task may use. Its sources are: %s.", source, strings.Join(g.sources, ", ")),
	}
}

func (g *governed) SearchCatalog(ctx context.Context, in agent.CatalogSearch) (*agent.CatalogPage, error) {
	id, ctx, err := g.identity(ctx)
	if err != nil {
		return nil, err
	}
	limit := in.Limit
	if limit <= 0 || limit > 25 {
		limit = 10
	}
	filter := asset.SearchFilter{Query: in.Query, Types: in.Types, NotHeld: true, Limit: limit}
	if !id.NarrowSearch(&filter) {
		return &agent.CatalogPage{Assets: []agent.AssetSummary{}}, nil
	}
	assets, total, _, err := g.svc.catalog.Search(ctx, filter, false)
	if err != nil {
		return nil, fmt.Errorf("searching the catalog: %w", err)
	}
	page := &agent.CatalogPage{Assets: make([]agent.AssetSummary, 0, len(assets)), Total: total}
	owners, err := g.svc.store.assetOwners(ctx, assets...)
	if err != nil {
		return nil, err
	}
	replaced := g.replaced(ctx, id, assets...)
	for _, a := range asset.NewFirst(assets, func(a *asset.Asset) string { return a.ID }, replaced) {
		s := summarize(a, owners)
		s.Replaced = replacedLine(replaced[a.ID])
		page.Assets = append(page.Assets, s)
	}
	g.recordSummaries(page.Assets...)
	return page, nil
}

func summarize(a *asset.Asset, owners map[string][]string) agent.AssetSummary {
	out := agent.AssetSummary{Type: a.Type, Providers: a.Providers, Tags: a.Tags, Owners: owners[a.ID]}
	if out.Owners == nil {
		out.Owners = []string{}
	}
	if a.MRN != nil {
		out.MRN = *a.MRN
	}
	if a.Name != nil {
		out.Name = *a.Name
	}
	switch {
	case a.UserDescription != nil && *a.UserDescription != "":
		out.Description = *a.UserDescription
	case a.Description != nil:
		out.Description = *a.Description
	}
	return out
}

// Bounds on the columns an agent is shown of one asset: as many as an asset's card in MCP has, with what is said of each cut as it is there.
const (
	maxAssetColumns = 80
	maxColumnWords  = 300
)

func (g *governed) GetAsset(ctx context.Context, mrn string) (*agent.AssetDetail, error) {
	id, ctx, err := g.identity(ctx)
	if err != nil {
		return nil, err
	}
	notFound := &agent.ToolError{From: agent.FromCatalog, Message: fmt.Sprintf("No asset %q.", mrn)}
	if !id.SeesEveryAsset("view") {
		ok, err := id.SeesAsset(ctx, "view", mrn)
		if err != nil {
			return nil, fmt.Errorf("checking access: %w", err)
		}
		if !ok {
			// The same answer as a missing asset: whether an asset the principal cannot see exists is not the agent's to learn.
			return nil, notFound
		}
	}
	a, err := g.svc.catalog.GetByMRN(ctx, mrn)
	if errors.Is(err, asset.ErrAssetNotFound) {
		return nil, notFound
	}
	if err != nil {
		return nil, fmt.Errorf("reading asset: %w", err)
	}
	owners, err := g.svc.store.assetOwners(ctx, a)
	if err != nil {
		return nil, err
	}
	detail := &agent.AssetDetail{AssetSummary: summarize(a, owners)}
	detail.Replaced = replacedLine(g.replaced(ctx, id, a)[a.ID])
	if detail.HeldBack, err = g.heldBack(ctx, a); err != nil {
		return nil, err
	}
	marks, err := g.svc.marks.ListFieldAnnotations(ctx, a.ID)
	if err != nil {
		return nil, err
	}
	measured, err := g.svc.measured.Of(ctx, a)
	if err != nil {
		return nil, err
	}
	joins, err := g.svc.measured.Joins(ctx, a, views(id))
	if err != nil {
		// They are the least of what is said of an asset, and one that cannot be looked up now takes nothing else with it
		log.Warn().Err(err).Str("mrn", mrn).Msg("Could not read the joins found from a table")
	}
	tested, err := g.svc.measured.Tested(ctx, a)
	if err != nil {
		return nil, err
	}
	told, err := g.svc.measured.Told(ctx, a)
	if err != nil {
		return nil, err
	}
	a = told[0]
	facts := tablefacts.Of(a.Providers, a.Schema, a.Metadata).With(a.Schema, marks).WithMeasured(measured).WithJoins(joins).WithTested(tested).WithoutAddresses()
	columns := asset.Columns(a.Schema)
	if len(facts.Words) > 0 || len(facts.Declared) > 0 || slices.ContainsFunc(columns, func(c asset.SchemaColumn) bool { return c.Lists() || asset.Unread(a.Schema, c) }) || asset.ListsValuesIn(a.Metadata) {
		terms, err := g.svc.catalog.GetTerms(ctx, a.ID)
		if err != nil {
			return nil, fmt.Errorf("reading the asset's glossary terms: %w", err)
		}
		about, err := sensitivity.DescribeAsSaid(ctx, g.svc.marks, a, terms, marks)
		if err != nil {
			return nil, err
		}
		facts = facts.Without(about.ColumnHeld)
	}
	detail.Key = strings.Join(facts.KeyLines(), " ")
	for _, l := range facts.RepeatLines() {
		detail.SameSums = append(detail.SameSums, sensitivity.NoAddress(l))
	}
	for _, l := range facts.JoinLines() {
		detail.Joins = append(detail.Joins, sensitivity.NoAddress(l))
	}
	if more := facts.MoreJoins(); more != "" {
		detail.Joins = append(detail.Joins, more)
	}
	from, err := g.svc.measured.PointedFrom(ctx, a, views(id), true)
	if err != nil {
		log.Warn().Err(err).Str("mrn", mrn).Msg("Could not read what points to a table")
	}
	for _, l := range facts.WithPointedFrom(from).PointedLines() {
		detail.PointedFrom = append(detail.PointedFrom, sensitivity.NoAddress(l))
	}
	pointsTo, _ := asset.ColumnReferences(a.Metadata)
	if n := len(columns) - maxAssetColumns; n > 0 {
		columns, detail.MoreColumns = columns[:maxAssetColumns], n
	}
	for _, c := range columns {
		comment := truncate(c.Comment, maxColumnWords)
		if comment != c.Comment {
			// Half an address is not known for one
			comment = truncate(sensitivity.NoAddress(c.Comment), maxColumnWords)
		}
		column := agent.AssetColumn{Name: c.Name, Type: facts.TypeOf(c), PointsTo: pointsTo[c.Name], Description: comment}
		if d, ok := facts.DeclaredOn(c.Name); ok && !strings.Contains(c.Type, "'") {
			column.Declared = d.Said(maxColumnWords)
		}
		if m, ok := facts.MeasuredOn(c.Name); ok {
			column.Held = m.Said(maxColumnWords)
		}
		if w, ok := facts.On(c.Name); ok {
			column.PeopleSay = w.Said(maxColumnWords)
		}
		detail.Columns = append(detail.Columns, column)
	}
	if len(a.Metadata) > 0 {
		detail.Metadata = map[string]string{}
		hides := facts.HidesLists(a.Schema)
		for k, v := range a.Metadata {
			if hides {
				v = asset.WithoutListedValuesIn(v)
			}
			switch v.(type) {
			case string, bool, int, int64, float64:
				detail.Metadata[k] = fmt.Sprint(v)
			}
		}
	}
	g.recordSummaries(detail.AssetSummary)
	return detail, nil
}

func (g *governed) ListSources(ctx context.Context) ([]agent.Source, error) {
	id, ctx, err := g.identity(ctx)
	if err != nil {
		return nil, err
	}
	sources, _, err := g.svc.queries.ListSources(ctx, dataquery.SourceFilter{Limit: 200, Principal: id.Principal()})
	if err != nil {
		return nil, fmt.Errorf("listing sources: %w", err)
	}
	out := make([]agent.Source, 0, len(sources))
	for _, src := range sources {
		if !g.inScope(src.Name) {
			continue
		}
		out = append(out, agent.Source{Name: src.Name, Type: src.PluginID})
	}
	return out, nil
}

func (g *governed) ListTables(ctx context.Context, source, search string) ([]agent.SourceTable, error) {
	if !g.inScope(source) {
		return nil, g.outOfScope(source)
	}
	id, ctx, err := g.identity(ctx)
	if err != nil {
		return nil, err
	}
	tables, err := g.svc.queries.ListSourceTables(ctx, id.Principal(), source, search, 50)
	if err != nil {
		if told := whyNoQueries(err); told != nil {
			return nil, told
		}
		if errors.Is(err, dataquery.ErrSourceNotFound) {
			return nil, &agent.ToolError{From: agent.FromCatalog, Message: fmt.Sprintf("No source %q that this task can query.", source)}
		}
		return nil, fmt.Errorf("listing tables: %w", err)
	}
	out := make([]agent.SourceTable, 0, len(tables))
	for _, t := range tables {
		out = append(out, agent.SourceTable{
			MRN: t.MRN, Name: t.Name, Schema: t.Schema, Description: t.Description,
			SampleStatement: t.SampleStatement, RowCount: t.RowCount, Alike: t.Alike, Replaced: replacedLine(t.Replaced),
		})
	}
	return out, nil
}

func (g *governed) Query(ctx context.Context, source, statement string, maxRows int) (*agent.QueryData, error) {
	if !g.inScope(source) {
		return nil, g.outOfScope(source)
	}
	id, ctx, err := g.identity(ctx)
	if err != nil {
		return nil, err
	}
	res, err := g.svc.queries.Query(ctx, id.Principal(), dataquery.QueryInput{
		Source:    source,
		Statement: statement,
		MaxRows:   int64(maxRows),
		Agent:     truncate("task:"+g.taskName, 100),
		Origin:    g.origin(),
		Consumer:  g.consumer(),
	}, ClientTask)
	if err != nil {
		var (
			denied *dataquery.DeniedError
			failed *dataquery.FailedError
		)
		if told := whyNoQueries(err); told != nil {
			return nil, told
		}
		switch {
		case errors.As(err, &denied) && denied.Refusal.Rule == dataquery.ReasonPermission:
			return nil, &agent.ToolError{Denied: true, QueryID: denied.Refusal.QueryID, From: agent.FromCatalog, Message: "Whoever this agent runs as may not query data. An administrator can give them the analyst role."}
		case errors.As(err, &denied):
			return nil, &agent.ToolError{Denied: true, QueryID: denied.Refusal.QueryID, From: agent.FromCatalog, Message: denied.Refusal.Reason, Note: g.failedNote(ctx, id, source, statement)}
		case errors.As(err, &failed):
			// A database may quote the value it stumbled over, so its words are as sensitive as the rows
			read := queryReadOf(source, statement, &dataquery.QueryResult{ReferencedMRNs: failed.ReferencedMRNs})
			g.recordRead(read)
			return nil, &agent.ToolError{Message: err.Error(), Note: g.failedNote(ctx, id, source, statement), From: *read.From}
		case errors.Is(err, dataquery.ErrQueryFailed), errors.Is(err, dataquery.ErrInvalidInput),
			errors.Is(err, dataquery.ErrQueryUnsupported), errors.Is(err, dataquery.ErrPluginsLoading):
			// The database refused it before it ran, and may quote a value all the same
			return nil, &agent.ToolError{From: agent.Untraced("Was told why a query could not be run"), Message: err.Error(), Note: g.failedNote(ctx, id, source, statement)}
		case errors.Is(err, dataquery.ErrSourceNotFound):
			return nil, &agent.ToolError{From: agent.FromCatalog, Message: fmt.Sprintf("No source %q that this task can query.", source)}
		}
		return nil, err
	}
	read := queryReadOf(source, statement, res)
	notes, from := g.tableNotes(ctx, id, statement, res, *read.From)
	read.From = &from
	g.recordRead(read)
	if res.Database != "" {
		notes = append(notes, strings.TrimSpace("Ran in the database "+res.Database+". "+res.Elsewhere))
	}
	out := &agent.QueryData{From: from, QueryID: res.QueryID, Rows: res.Rows, Truncated: res.Truncated, Notes: notes}
	for _, c := range res.Columns {
		out.Columns = append(out.Columns, agent.QueryColumn{Name: c.Name, Type: c.Type})
	}
	return out, nil
}

// whyNoQueries is what a run is told of a source that answers no queries, or nil for any other error.
func whyNoQueries(err error) error {
	var why *pipelinetools.Why
	if !errors.As(err, &why) || why.Cause == pipelinetools.CauseSignIn {
		// What a system said of a sign-in is its own words, not the catalogue's
		return nil
	}
	return &agent.ToolError{From: agent.FromCatalog, Message: why.Error()}
}

// tableNotes is what the catalogue knows of the tables a query read that bears on its statement, for those the principal may see, and the origin of the result with it.
func (g *governed) tableNotes(ctx context.Context, id Identity, statement string, res *dataquery.QueryResult, from sensitivity.Origin) ([]string, sensitivity.Origin) {
	var out []string
	for _, c := range res.Context[:min(len(res.Context), tablefacts.MaxTables)] {
		if ok := id.SeesEveryAsset("view"); !ok {
			if ok, err := id.SeesAsset(ctx, "view", c.MRN); err != nil || !ok {
				continue
			}
		}
		a, err := g.svc.catalog.GetByMRN(ctx, c.MRN)
		if err != nil {
			log.Warn().Err(err).Str("mrn", c.MRN).Msg("Could not read a table to say what is known of it beside a query's result")
			continue
		}
		marks, err := g.svc.marks.ListFieldAnnotations(ctx, a.ID)
		if err != nil {
			log.Warn().Err(err).Str("mrn", c.MRN).Msg("Could not read what people wrote of a table's columns to say it beside a query's result")
		}
		measured, err := g.svc.measured.Of(ctx, a)
		if err != nil {
			log.Warn().Err(err).Str("mrn", c.MRN).Msg("Could not read what was measured of a table to say it beside a query's result")
		}
		joins, err := g.svc.measured.Joins(ctx, a, views(id))
		if err != nil {
			log.Warn().Err(err).Str("mrn", c.MRN).Msg("Could not read the joins found from a table to say them beside a query's result")
		}
		tested, err := g.svc.measured.Tested(ctx, a)
		if err != nil {
			log.Warn().Err(err).Str("mrn", c.MRN).Msg("Could not read which keys tests showed of a table to say them beside a query's result")
		}
		told, _ := g.svc.measured.Told(ctx, a) //nolint:errcheck // logged above, and with an error it holds nothing that a test showed
		a = told[0]
		facts := tablefacts.Of(a.Providers, a.Schema, a.Metadata).With(a.Schema, marks).WithMeasured(measured).WithJoins(joins).WithTested(tested).WithoutAddresses().WithResult(tablefacts.Nothing(res.Rows))
		facts, from = facts.Told(statement, c.MRN, from, func(o sensitivity.Origin) sensitivity.Held { return g.svc.sensitive.Classify(ctx, o) })
		if said := replacedLine(g.replaced(ctx, id, a)[a.ID]); said != "" {
			out = append(out, tableName(c)+": "+said)
		}
		for _, l := range facts.Lines(statement, tablefacts.Room) {
			out = append(out, sensitivity.NoAddress(tableName(c)+": "+l))
		}
	}
	return out, from
}

// failedNote is what the catalogue says of the tables a failed statement names, for those the principal may see, as in Ask Marmot and over MCP.
func (g *governed) failedNote(ctx context.Context, id Identity, source, statement string) string {
	var tables []dataquery.SourceTable
	return sensitivity.NoAddress(tablefacts.Failed(statement, func(name string) []tablefacts.Named {
		var err error
		if tables, err = g.svc.queries.ListSourceTables(ctx, id.Principal(), source, name, 10); err != nil {
			log.Warn().Err(err).Msg("Could not look up a table that a failed query names")
		}
		if !id.SeesEveryAsset("view") {
			tables = slices.DeleteFunc(tables, func(t dataquery.SourceTable) bool {
				ok, err := id.SeesAsset(ctx, "view", t.MRN)
				return err != nil || !ok
			})
		}
		return tablefacts.NamesOf(tables)
	}, func(i int) *tablefacts.Described {
		a, err := g.svc.catalog.GetByMRN(ctx, tables[i].MRN)
		if err != nil {
			log.Warn().Err(err).Str("mrn", tables[i].MRN).Msg("Could not read a table that a failed query names")
			return nil
		}
		return g.described(ctx, a)
	}))
}

// described is a table as a failed query's answer tells of it, with the columns that are sensitive told apart.
func (g *governed) described(ctx context.Context, a *asset.Asset) *tablefacts.Described {
	tested, err := g.svc.measured.Tested(ctx, a)
	if err != nil {
		log.Warn().Err(err).Str("asset", a.ID).Msg("Could not read which keys tests showed of a table")
	}
	told, _ := g.svc.measured.Told(ctx, a) //nolint:errcheck // logged above, and with an error it holds nothing that a test showed
	a = told[0]
	d := &tablefacts.Described{MRN: deref(a.MRN), Name: deref(a.Name), Providers: a.Providers, Description: deref(a.Description), UserDescription: deref(a.UserDescription), Metadata: a.Metadata, Schema: a.Schema, Tested: tested}
	if !slices.ContainsFunc(asset.Columns(a.Schema), asset.SchemaColumn.Lists) {
		return d
	}
	// Nobody knows which columns are marked until both are read
	d.Held = func(string) bool { return true }
	terms, err := g.svc.catalog.GetTerms(ctx, a.ID)
	if err != nil {
		return d
	}
	marks, err := g.svc.marks.ListFieldAnnotations(ctx, a.ID)
	if err != nil {
		return d
	}
	if about, err := sensitivity.DescribeAsSaid(ctx, g.svc.marks, a, terms, marks); err == nil {
		d.Held = about.ColumnHeld
	}
	return d
}

// replaced says which of some assets somebody said are replaced, by ID, as far as the principal may view the other.
func (g *governed) replaced(ctx context.Context, id Identity, assets ...*asset.Asset) map[string]*asset.Replaced {
	ids := make([]string, len(assets))
	for i, a := range assets {
		ids[i] = a.ID
	}
	replaced, err := g.svc.measured.Replaced(ctx, views(id), ids...)
	if err != nil {
		log.Warn().Err(err).Msg("Could not read which tables are replaced")
	}
	return replaced
}

func replacedLine(r *asset.Replaced) string { return sensitivity.NoAddress(r.Advice()) }

// views asks which assets the principal may view.
func views(id Identity) tablefacts.Sees {
	if id.SeesEveryAsset("view") {
		return tablefacts.SeesAll(true)
	}
	return func(ctx context.Context, mrns []string) (map[string]bool, error) {
		out := map[string]bool{}
		for _, m := range mrns {
			ok, err := id.SeesAsset(ctx, "view", m)
			if err != nil {
				return nil, err
			}
			out[m] = ok
		}
		return out, nil
	}
}

// tableName is a table with its database and schema, since a query may read two of one name.
func tableName(c dataquery.AssetContext) string {
	if m, err := mrn.ParseMRN(c.MRN); err == nil && m.Name != "" {
		return m.Name
	}
	return c.Name
}

// consumer is the asset that lineage shows reading what the run queries: the task's own, whoever it runs as.
func (g *governed) consumer() string {
	if g.taskID == "" {
		return ""
	}
	return asset.MarmotAgentMRN(g.taskID)
}

func (g *governed) origin() string {
	if g.runID == "" {
		return ""
	}
	return actions.Origin(actions.OriginTaskRun, g.runID)
}

func truncate(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}

// assetOwners are the names of who owns each of assets and can be asked, by its id.
func (s *store) assetOwners(ctx context.Context, assets ...*asset.Asset) (map[string][]string, error) {
	ids := make([]string, 0, len(assets))
	for _, a := range assets {
		ids = append(ids, a.ID)
	}
	rows, err := s.db.Query(ctx, `
		SELECT o.asset_id, COALESCE(t.name, NULLIF(u.name, ''), u.username) FROM asset_owners o
		LEFT JOIN users u ON u.id = o.user_id
		LEFT JOIN teams t ON t.id = o.team_id
		WHERE o.asset_id = ANY($1) AND COALESCE(t.name, u.username) IS NOT NULL AND NOT `+ownership.ClosedSQL+` ORDER BY 1, 2`, ids)
	if err != nil {
		return nil, fmt.Errorf("reading who owns assets: %w", err)
	}
	defer rows.Close()
	out := map[string][]string{}
	for rows.Next() {
		var id, name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		out[id] = append(out[id], sensitivity.NoAddress(name))
	}
	return out, rows.Err()
}
