package mcp

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"

	mcpsdk "github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/rs/zerolog/log"

	"github.com/marmotdata/marmot/internal/api/v1/common"
	"github.com/marmotdata/marmot/internal/core/asset"
	"github.com/marmotdata/marmot/internal/core/assistant/caution"
	"github.com/marmotdata/marmot/internal/core/assistant/origin"
	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/pipelinetools"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
	"github.com/marmotdata/marmot/internal/core/tablefacts"
	"github.com/marmotdata/marmot/internal/fault"
	"github.com/marmotdata/marmot/internal/telemetry/lookups"
)

// ListQueryableSourcesInput optionally narrows the list by name or plugin.
type ListQueryableSourcesInput struct {
	Search string `json:"search,omitempty"`
}

// sourcesPageSize caps how many sources one tool call lists, so a large
// deployment does not flood the agent's context.
const sourcesPageSize = 50

// QueryDataInput is one read-only SQL statement to run against a source.
type QueryDataInput struct {
	Source    string `json:"source"`
	Statement string `json:"statement"`
	MaxRows   int64  `json:"max_rows,omitempty"`
}

// canQuery asks the data query authorizer whether the caller may query at all.
func (tc *ToolContext) canQuery(ctx context.Context) bool {
	return tc.principal != nil && tc.queryService != nil && tc.queryService.Admits(ctx, tc.principal)
}

// mayNotQuery refuses a caller who may not query at all, and names the role that lets them, which is what an administrator looks for.
func mayNotQuery() *mcpsdk.CallToolResult {
	return toolError(codePermission, "The user may not query data. Tell them so, and that an administrator can give them the analyst role.")
}

// mayNotQueryLine tells a client at the start that there is data to query and that its user may not, so it doesn't look for another way to it.
const mayNotQueryLine = "This user may not query data through Marmot. An administrator can give them the analyst role. Don't work round it."

// withQueryRefusal answers a caller who may not query: a call to a query tool, which they are not offered but may know of, with mayNotQuery, and the instructions with mayNotQueryLine when a source answers queries. It looks for one only as they are read, because a server is made for every request.
func (tc *ToolContext) withQueryRefusal(next mcpsdk.MethodHandler) mcpsdk.MethodHandler {
	return func(ctx context.Context, method string, req mcpsdk.Request) (mcpsdk.Result, error) {
		if call, ok := req.(*mcpsdk.CallToolRequest); ok && (call.Params.Name == "query_data" || call.Params.Name == "list_queryable_sources") {
			return mayNotQuery(), nil
		}
		res, err := next(ctx, method, req)
		var instructions *string
		switch r := res.(type) {
		case *mcpsdk.InitializeResult:
			if r != nil {
				instructions = &r.Instructions
			}
		case *mcpsdk.DiscoverResult:
			if r != nil {
				instructions = &r.Instructions
			}
		}
		if err != nil || instructions == nil {
			return res, err
		}
		if sources, _, err := tc.queryService.ListSources(ctx, dataquery.SourceFilter{Limit: 1}); err != nil {
			log.Warn().Err(err).Msg("Could not tell whether any source answers queries for the MCP instructions")
		} else if len(sources) > 0 {
			*instructions += "\n\n" + mayNotQueryLine
		}
		return res, nil
	}
}

func (tc *ToolContext) listQueryableSources(
	ctx context.Context,
	req *mcpsdk.CallToolRequest,
	args ListQueryableSourcesInput,
) (*mcpsdk.CallToolResult, any, error) {
	if !tc.canQuery(ctx) {
		return mayNotQuery(), nil, nil
	}

	sources, total, err := tc.queryService.ListSources(ctx, dataquery.SourceFilter{Search: args.Search, Limit: sourcesPageSize, Principal: tc.principal})
	if err != nil {
		log.Warn().Err(err).Msg("MCP list_queryable_sources failed")
		return unavailable("list the queryable sources"), nil, nil
	}
	if len(sources) == 0 && args.Search != "" {
		return textResult(fmt.Sprintf("No queryable source matches %q. Try a shorter search, or call with no search to see them all.", args.Search)), nil, nil
	}
	if len(sources) == 0 {
		return textResult("No sources answer queries yet. An administrator can switch on \"Answer agent queries\" for a source in Marmot."), nil, nil
	}

	var b strings.Builder
	b.WriteString("# Queryable sources\n\n")
	for _, s := range sources {
		fmt.Fprintf(&b, "- **%s** (%s, %d catalogued tables)\n", oneLine(s.Name), oneLine(s.PluginID), s.TableCount)
	}
	if total > len(sources) {
		fmt.Fprintf(&b, "\nShowing %d of %d sources. Pass \"search\" with part of a name or plugin to narrow the list.\n", len(sources), total)
	}
	b.WriteString("\nRun a query with query_data, passing one of these names as \"source\". Use search first to find the tables you need and how they are described.")
	return textResult(b.String()), nil, nil
}

func (tc *ToolContext) queryData(
	ctx context.Context,
	req *mcpsdk.CallToolRequest,
	args QueryDataInput,
) (*mcpsdk.CallToolResult, any, error) {
	if !tc.canQuery(ctx) {
		return mayNotQuery(), nil, nil
	}
	if strings.TrimSpace(args.Source) == "" || strings.TrimSpace(args.Statement) == "" {
		return tc.errorWithGuidance(
			"Both source and statement are required",
			"Call list_queryable_sources to find a source name, then pass one read-only SQL statement.",
			map[string]string{
				"Example": `{"source": "warehouse", "statement": "SELECT * FROM public.orders LIMIT 10"}`,
			},
		), nil, nil
	}

	input := dataquery.QueryInput{
		Source:    args.Source,
		Statement: args.Statement,
		MaxRows:   args.MaxRows,
	}
	// The MCP client names itself, which is the agent behind the caller's identity in the query log.
	if info := clientInfo(req); info != nil {
		input.Agent = info.Name
	}
	if credential, ok := common.CredentialFromContext(ctx); ok {
		input.Credential = credential.Type
	}
	client := dataquery.ClientMCP
	if origin.IsAssistant(ctx) {
		client = dataquery.ClientAssistant
	}
	result, err := tc.queryService.Query(ctx, tc.principal, input, client)
	if err != nil {
		return tc.queryFailed(ctx, args, err), nil, nil
	}

	tc.recordLookup(ctx, lookups.CategoryAssetDetail)
	return textResult(renderQueryResult(result, tc.queryPageURL(args.Source, args.Statement), tc.tableFacts(ctx, result, args.Source, args.Statement))), nil, nil
}

// queryFailed is why a query gave nothing, with what the catalogue says of the tables it names, so the next one can be right.
func (tc *ToolContext) queryFailed(ctx context.Context, args QueryDataInput, err error) *mcpsdk.CallToolResult {
	var (
		res *mcpsdk.CallToolResult
		why *pipelinetools.Why
	)
	switch {
	case errors.As(err, &why):
		said := oneLine(why.Error())
		if why.Cause == pipelinetools.CauseMissing {
			said += "\n\nCall list_queryable_sources to see the sources you can query."
		}
		res = toolError(whyCodes[why.Cause], said)
		if path, label := why.Page(); path != "" && origin.IsAssistant(ctx) {
			// Marmot's own button, so the model is not asked for the address
			res.Meta = mcpsdk.Meta{origin.PageKey: origin.Page{Path: path, Label: label}}
		}
		return res
	case errors.Is(err, dataquery.ErrDenied):
		caution.Add(ctx, caution.Denied, "")
		res = tc.errorWithGuidance(
			"Access denied",
			err.Error()+"\n\nDon't rewrite the query to get round this. Tell the user which access is missing so an administrator can give your identity access to the data this statement reads.",
			nil,
		)
	case errors.Is(err, fault.Err):
		res = toolError(codeInternal, wentWrong)
	case errors.Is(err, dataquery.ErrSourceNotFound):
		return tc.errorWithGuidance("Unknown source", "Call list_queryable_sources to see the sources you can query.", nil)
	default:
		res = tc.errorWithGuidance(
			"Query failed",
			err.Error(),
			map[string]string{
				"Read only": "Only read statements run; writes are refused",
				"Dialect":   "Write the statement in the source's own SQL dialect, e.g. catalog.schema.table for Trino",
			},
		)
	}
	if text, ok := res.Content[0].(*mcpsdk.TextContent); ok {
		text.Text += scrubAnswer(tc.failedNote(ctx, args.Source, args.Statement))
	}
	return res
}

// failedNote is what the catalogue says of the tables a failed statement names, for a caller who may read it. Ask Marmot adds the same itself, as its person.
func (tc *ToolContext) failedNote(ctx context.Context, source, statement string) string {
	if origin.IsAssistant(ctx) || tc.assetService == nil || !tc.may(ctx, "assets", "view") {
		return ""
	}
	var tables []dataquery.SourceTable
	return sensitivity.NoAddress(tablefacts.Failed(statement, func(name string) []tablefacts.Named {
		var err error
		if tables, err = tc.queryService.ListSourceTables(ctx, tc.principal, source, name, 10); err != nil {
			log.Warn().Err(err).Msg("Could not look up a table that a failed query names")
		}
		return tablefacts.NamesOf(tables)
	}, func(i int) *tablefacts.Described {
		a, err := tc.assetService.Get(ctx, tables[i].AssetID)
		if err != nil {
			log.Warn().Err(err).Str("asset", tables[i].AssetID).Msg("Could not read a table that a failed query names")
			return nil
		}
		return tc.described(ctx, tc.told(ctx, a))
	}))
}

// described is a table as a query's answer tells of it, with the columns that are sensitive told apart.
func (tc *ToolContext) described(ctx context.Context, a *asset.Asset) *tablefacts.Described {
	d := &tablefacts.Described{MRN: deref(a.MRN), Name: deref(a.Name), Providers: a.Providers, Description: deref(a.Description), UserDescription: deref(a.UserDescription), Metadata: a.Metadata, Schema: a.Schema}
	var err error
	if d.Tested, err = tc.measured.Tested(ctx, a); err != nil {
		log.Warn().Err(err).Str("asset", a.ID).Msg("Could not read which keys tests showed of a table")
	}
	if !slices.ContainsFunc(asset.Columns(a.Schema), asset.SchemaColumn.Lists) {
		return d
	}
	// Nobody knows which columns are marked until both are read
	d.Held = func(string) bool { return true }
	terms, err := tc.assetService.GetTerms(ctx, a.ID)
	if err != nil || tc.marks == nil {
		return d
	}
	marks, err := tc.marks.ListFieldAnnotations(ctx, a.ID)
	if err != nil {
		return d
	}
	if about, err := sensitivity.DescribeAsSaid(ctx, tc.marks, a, terms, marks); err == nil {
		d.Held = about.ColumnHeld
	}
	return d
}

// tableFacts is what the catalogue knows of the tables a query read that bears on its statement, by their MRNs. Ask Marmot says the same in a note of its own.
func (tc *ToolContext) tableFacts(ctx context.Context, result *dataquery.QueryResult, source, statement string) map[string][]string {
	if origin.IsAssistant(ctx) || tc.assetService == nil {
		return nil
	}
	out, nothing := map[string][]string{}, tablefacts.Nothing(result.Rows)
	for _, c := range result.Context[:min(len(result.Context), tablefacts.MaxTables)] {
		a, err := tc.assetService.GetByMRN(ctx, c.MRN)
		if err != nil {
			log.Warn().Err(err).Str("mrn", c.MRN).Msg("Could not read a table to say what is known of it beside a query's result")
			continue
		}
		a = tc.told(ctx, a)
		facts, marks := tc.factsOf(ctx, a)
		terms, err := tc.assetService.GetTerms(ctx, a.ID)
		facts = tc.withoutHeld(ctx, facts, a, terms, err, marks)
		if r := tc.replacedOf(ctx, a.ID)[a.ID]; r != nil {
			out[c.MRN] = []string{oneLine(r.Advice())}
		}
		out[c.MRN] = append(out[c.MRN], facts.MeasuredIn(source).WithResult(nothing).Lines(statement, tablefacts.Room)...)
	}
	return out
}

// queryBudget and maxCell keep a result table under the size clients warn about; a wide text column can't push one row past maxCell runes.
const (
	queryBudget = 24000
	maxCell     = 500
)

// maxQueryLink bounds the Open in Query link; a longer statement is left for the user to paste.
const maxQueryLink = 6000

// queryPageURL is the Query page with this source and statement filled in and run, as Ask Marmot's query card opens it, or empty when the root URL is unknown or the statement too long for a link.
func (tc *ToolContext) queryPageURL(source, statement string) string {
	if tc.rootURL == "" {
		return ""
	}
	u := tc.rootURL + "/query?" + url.Values{"source": {source}, "q": {statement}, "run": {"1"}}.Encode()
	if len(u) > maxQueryLink {
		return ""
	}
	return u
}

// renderQueryResult formats rows as a markdown table, with a single value also given on its own with its column's name, then the catalog's description of every table the query read with facts, by MRN, on the lines below it, so the agent gets meaning alongside the data, and a link to open the query in Marmot. The heading and table come first in that shape, as Ask Marmot's query card reads them.
func renderQueryResult(result *dataquery.QueryResult, openURL string, facts map[string][]string) string {
	var b strings.Builder

	fmt.Fprintf(&b, "# Query result: %d row(s)", result.RowCount)
	if result.Truncated {
		b.WriteString(", truncated at the row limit")
	}
	b.WriteString("\n\n")
	if len(result.Columns) == 1 && len(result.Rows) == 1 && len(result.Rows[0]) == 1 {
		fmt.Fprintf(&b, "**%s**: %s\n\n", formatCell(result.Columns[0].Name), formatCell(result.Rows[0][0]))
	}

	if len(result.Columns) > 0 {
		header := make([]string, len(result.Columns))
		for i, c := range result.Columns {
			header[i] = formatCell(c.Name)
		}
		b.WriteString("| " + strings.Join(header, " | ") + " |\n")
		b.WriteString("|" + strings.Repeat(" --- |", len(header)) + "\n")

		nulls, texts := make([]bool, len(header)), make([]bool, len(header))
		for n, row := range result.Rows {
			if b.Len() > queryBudget {
				fmt.Fprintf(&b, "\n[%d more rows not shown to keep this answer readable. Aggregate in SQL, select fewer columns or lower max_rows.]\n", len(result.Rows)-n)
				break
			}
			cells := make([]string, len(header))
			for i := range header {
				if i < len(row) {
					cells[i] = formatCell(row[i])
				}
			}
			for i, cell := range cells {
				if strings.TrimSpace(cell) != "" {
					continue
				}
				if i < len(row) && row[i] != nil {
					texts[i] = true
				} else {
					nulls[i] = true
				}
			}
			b.WriteString("| " + strings.Join(cells, " | ") + " |\n")
		}
		// NULL and an empty text look the same in the table, and a filter treats them differently. Ask Marmot reads these lines
		writeEmpty := func(lead string, in []bool) {
			var names []string
			for i, h := range header {
				if in[i] {
					names = append(names, "`"+strings.ReplaceAll(strings.ReplaceAll(h, "\\|", "|"), "`", "'")+"`")
				}
			}
			if len(names) > 0 {
				b.WriteString("\n" + lead + strings.Join(names, ", ") + "\n")
			}
		}
		writeEmpty("Columns with NULL, shown as an empty cell: ", nulls)
		writeEmpty("Columns with empty text, shown as an empty cell: ", texts)
	}

	if len(result.Context) > 0 {
		b.WriteString("\n## What the catalog says about the tables read\n\n")
		for _, c := range result.Context {
			fmt.Fprintf(&b, "- **%s**", oneLine(c.Name))
			if c.Type != "" {
				fmt.Fprintf(&b, " (%s)", oneLine(c.Type))
			}
			if len(c.Partitions) > 0 {
				fmt.Fprintf(&b, " [%s read]", plural(len(c.Partitions), "partition"))
			}
			if c.Description != "" {
				fmt.Fprintf(&b, ": %s", oneLine(c.Description))
			}
			if len(c.Tags) > 0 {
				fmt.Fprintf(&b, " · tags: %s", oneLine(strings.Join(c.Tags, ", ")))
			}
			fmt.Fprintf(&b, " · `%s`\n", oneLine(c.MRN))
			for _, f := range facts[c.MRN] {
				b.WriteString("  " + f + "\n")
			}
		}
	}

	if result.Database != "" {
		fmt.Fprintf(&b, "\nRan in the database %s.", oneLine(result.Database))
		if result.Elsewhere != "" {
			b.WriteString(" " + oneLine(result.Elsewhere))
		}
		b.WriteString("\n")
	}
	if openURL != "" {
		fmt.Fprintf(&b, "\n[Open in Query](%s)\n", openURL)
	}
	fmt.Fprintf(&b, "\n_Recorded in Marmot's query log as %s._", result.QueryID)
	return b.String()
}

func formatCell(v any) string {
	if v == nil {
		return ""
	}
	// Keep each row on one line.
	s := truncate(strings.Map(func(r rune) rune {
		if r == '\n' {
			return ' '
		}
		return r
	}, scrubAnswer(fmt.Sprintf("%v", v))), maxCell)
	return strings.ReplaceAll(s, "|", "\\|")
}

func textResult(text string) *mcpsdk.CallToolResult {
	return &mcpsdk.CallToolResult{
		Content: []mcpsdk.Content{&mcpsdk.TextContent{Text: scrubAnswer(text)}},
	}
}

// clientInfo reads the calling MCP client's self-description, which tests and in-process callers may not have.
func clientInfo(req *mcpsdk.CallToolRequest) *mcpsdk.Implementation {
	if req == nil {
		return nil
	}
	return req.ClientInfo()
}
