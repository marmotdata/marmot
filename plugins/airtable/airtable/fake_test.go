package airtable

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

const testToken = "patE2Etest.0a1b2c3d4e5f60718293a4b5c6d7e8f9"

// Privacy traps the fake puts in records, where only a preview may read them.
const (
	trapEmail = "ada.private@example.org"
	trapPhone = "+44 7700 900123"
)

// id builds an Airtable-shaped ID: a three-letter prefix and fourteen characters.
func id(prefix, s string) string {
	return prefix + s + strings.Repeat("0", 14-len(s))
}

var (
	baseOps  = id("app", "Ops")
	baseCRM  = id("app", "Sales")
	tblProj  = id("tbl", "Projects")
	tblTasks = id("tbl", "Tasks")
	tblVend  = id("tbl", "Vendors")
	tblCli   = id("tbl", "Clients")
	tblAcct  = id("tbl", "Accounts")

	fldProjName   = id("fld", "PName")
	fldProjStatus = id("fld", "PStatus")
	fldProjTasks  = id("fld", "PTasks")
	fldProjHours  = id("fld", "PHours")
	fldProjOwner  = id("fld", "POwner")
	fldProjDone   = id("fld", "PDone")
	fldTaskTitle  = id("fld", "TTitle")
	fldTaskEst    = id("fld", "TEst")
	fldTaskProj   = id("fld", "TProj")
	fldTaskPStat  = id("fld", "TPStat")
	fldVendName   = id("fld", "VName")
	fldVendSync   = id("fld", "VSync")
	fldAcctName   = id("fld", "AName")
	fldProjClient = id("fld", "PClient")
	fldCliName    = id("fld", "CName")
	fldCliProj    = id("fld", "CProj")
)

type recorded struct {
	Method string
	Path   string
	Query  string
	Auth   string
	Body   map[string]any
}

// fake is an Airtable Web API fake, shaped after Airtable's published reference (https://airtable.com/developers/web/api): bases listed under bases with an offset for the next page, tables under tables with fields and views, records under records, and errors as {"error": {"type", "message"}}.
type fake struct {
	t   *testing.T
	srv *httptest.Server
	mu  sync.Mutex

	requests []recorded
	fail     map[string]int
	tables   map[string][]map[string]any
	records  map[string][]map[string]any
}

func fld(fid, name, typ, desc string, options map[string]any) map[string]any {
	f := map[string]any{"id": fid, "name": name, "type": typ}
	if desc != "" {
		f["description"] = desc
	}
	if options != nil {
		f["options"] = options
	}
	return f
}

func newFake(t *testing.T) *fake {
	f := &fake{t: t, fail: map[string]int{}}
	choices := []any{
		map[string]any{"id": "selPlanned", "name": "Planned", "color": "blueLight2"},
		map[string]any{"id": "selActive", "name": "Active", "color": "greenLight2"},
		map[string]any{"id": "selDone", "name": "Done", "color": "grayLight2"},
	}
	f.tables = map[string][]map[string]any{
		baseOps: {
			{
				"id": tblProj, "name": "Projects", "description": "Every client project.\nOne row per engagement.", "primaryFieldId": fldProjName,
				"fields": []any{
					fld(fldProjName, "Name", "singleLineText", "Project name", nil),
					fld(fldProjStatus, "Status", "singleSelect", "", map[string]any{"choices": choices}),
					fld(fldProjTasks, "Tasks", "multipleRecordLinks", "", map[string]any{"linkedTableId": tblTasks, "isReversed": false, "prefersSingleRecordLink": false, "inverseLinkFieldId": fldTaskProj}),
					fld(fldProjHours, "Hours", "rollup", "Sum of task estimates", map[string]any{"recordLinkFieldId": fldProjTasks, "fieldIdInLinkedTable": fldTaskEst, "isValid": true, "referencedFieldIds": []any{}, "result": map[string]any{"type": "number", "options": map[string]any{"precision": 0}}}),
					fld(fldProjOwner, "Owner", "singleCollaborator", "", map[string]any{}),
					fld(fldProjDone, "Is done", "formula", "", map[string]any{"formula": "IF({" + fldProjStatus + "}='Done', 1, 0)", "isValid": true, "referencedFieldIds": []any{fldProjStatus}, "result": map[string]any{"type": "number"}}),
					fld(fldProjClient, "Client", "multipleRecordLinks", "", map[string]any{"linkedTableId": tblCli, "isReversed": false, "prefersSingleRecordLink": true, "inverseLinkFieldId": fldCliProj}),
				},
				"views": []any{
					map[string]any{"id": id("viw", "PGrid"), "name": "Grid view", "type": "grid"},
					map[string]any{"id": id("viw", "PForm"), "name": "Intake form", "type": "form"},
				},
			},
			{
				"id": tblTasks, "name": "Tasks", "primaryFieldId": fldTaskTitle,
				"fields": []any{
					fld(fldTaskTitle, "Title", "singleLineText", "", nil),
					fld(fldTaskEst, "Estimate", "number", "Hours", map[string]any{"precision": 1}),
					fld(fldTaskProj, "Project", "multipleRecordLinks", "", map[string]any{"linkedTableId": tblProj, "isReversed": false, "prefersSingleRecordLink": true, "inverseLinkFieldId": fldProjTasks}),
					fld(fldTaskPStat, "Project status", "multipleLookupValues", "", map[string]any{"recordLinkFieldId": fldTaskProj, "fieldIdInLinkedTable": fldProjStatus, "isValid": true, "result": map[string]any{"type": "singleSelect"}}),
				},
				"views": []any{map[string]any{"id": id("viw", "TGrid"), "name": "All tasks", "type": "grid"}},
			},
			{
				"id": tblCli, "name": "Clients", "primaryFieldId": fldCliName,
				"fields": []any{
					fld(fldCliName, "Name", "singleLineText", "", nil),
					fld(fldCliProj, "Projects", "multipleRecordLinks", "", map[string]any{"linkedTableId": tblProj, "isReversed": false, "prefersSingleRecordLink": false, "inverseLinkFieldId": fldProjClient}),
				},
				"views": []any{},
			},
			{
				"id": tblVend, "name": "Vendors", "primaryFieldId": fldVendName,
				"fields": []any{
					fld(fldVendName, "Name", "singleLineText", "", nil),
					fld(fldVendSync, "Sync source", "externalSyncSource", "", map[string]any{"choices": []any{map[string]any{"id": "selSrc", "name": "Procurement base"}}}),
				},
				"views": []any{},
			},
		},
		baseCRM: {
			{
				"id": tblAcct, "name": "Accounts", "primaryFieldId": fldAcctName,
				"fields": []any{fld(fldAcctName, "Account", "singleLineText", "", nil)},
				"views":  []any{map[string]any{"id": id("viw", "AKanban"), "name": "Pipeline", "type": "kanban"}},
			},
		},
	}
	f.records = map[string][]map[string]any{
		baseOps + "/" + tblProj: {
			{"id": id("rec", "P1"), "createdTime": "2026-01-01T00:00:00.000Z", "fields": map[string]any{
				fldProjName: "Website rebuild", fldProjStatus: "Active", fldProjTasks: []any{id("rec", "T1")}, fldProjHours: 12,
				fldProjOwner: map[string]any{"id": "usrAda", "email": trapEmail, "name": "Ada Lovelace"}, fldProjDone: 0,
			}},
			{"id": id("rec", "P2"), "createdTime": "2026-01-02T00:00:00.000Z", "fields": map[string]any{
				fldProjName: "Phone: " + trapPhone,
			}},
		},
	}
	f.srv = httptest.NewServer(http.HandlerFunc(f.serve))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fake) source() *Source {
	return &Source{baseURL: f.srv.URL, unpaced: true}
}

func (f *fake) table(base, tid string) map[string]any {
	for _, t := range f.tables[base] {
		if t["id"] == tid {
			return t
		}
	}
	return nil
}

func (f *fake) writes() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.requests {
		if r.Method != http.MethodGet {
			n++
		}
	}
	return n
}

// recordReads counts requests to the records endpoint, the only one that returns record values.
func (f *fake) recordReads() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, r := range f.requests {
		if !strings.HasPrefix(r.Path, "/v0/meta/") {
			n++
		}
	}
	return n
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fake) serve(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	rec := recorded{Method: r.Method, Path: r.URL.Path, Query: r.URL.RawQuery, Auth: r.Header.Get("Authorization")}
	if r.Body != nil {
		raw, _ := io.ReadAll(r.Body)
		if len(raw) > 0 {
			_ = json.Unmarshal(raw, &rec.Body)
		}
	}
	f.requests = append(f.requests, rec)
	if rec.Auth != "Bearer "+testToken {
		writeJSON(w, http.StatusUnauthorized, map[string]any{"error": map[string]any{"type": "AUTHENTICATION_REQUIRED", "message": "Authentication required"}})
		return
	}
	if s, ok := f.fail[r.URL.Path]; ok {
		writeJSON(w, s, map[string]any{"error": map[string]any{"type": "INVALID_PERMISSIONS_OR_MODEL_NOT_FOUND", "message": "Invalid permissions, or the requested model was not found."}})
		return
	}
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/v0/meta/bases":
		if r.URL.Query().Get("offset") == "itr2" {
			writeJSON(w, 200, map[string]any{"bases": []any{map[string]any{"id": baseCRM, "name": "Sales CRM", "permissionLevel": "read"}}})
			return
		}
		writeJSON(w, 200, map[string]any{"bases": []any{map[string]any{"id": baseOps, "name": "Operations", "permissionLevel": "create"}}, "offset": "itr2"})
	case r.Method == http.MethodGet && len(parts) == 5 && parts[1] == "meta" && parts[4] == "tables":
		tables, ok := f.tables[parts[3]]
		if !ok {
			writeJSON(w, 404, map[string]any{"error": "NOT_FOUND"})
			return
		}
		writeJSON(w, 200, map[string]any{"tables": tables})
	case r.Method == http.MethodPatch && len(parts) == 6 && parts[4] == "tables":
		t := f.table(parts[3], parts[5])
		if t == nil {
			writeJSON(w, 404, map[string]any{"error": "NOT_FOUND"})
			return
		}
		t["description"] = rec.Body["description"]
		writeJSON(w, 200, t)
	case r.Method == http.MethodPatch && len(parts) == 8 && parts[6] == "fields":
		t := f.table(parts[3], parts[5])
		if t == nil {
			writeJSON(w, 404, map[string]any{"error": "NOT_FOUND"})
			return
		}
		for _, x := range t["fields"].([]any) {
			fm := x.(map[string]any)
			if fm["id"] == parts[7] {
				fm["description"] = rec.Body["description"]
				writeJSON(w, 200, fm)
				return
			}
		}
		writeJSON(w, 404, map[string]any{"error": "NOT_FOUND"})
	case r.Method == http.MethodGet && len(parts) == 3 && parts[0] == "v0":
		writeJSON(w, 200, map[string]any{"records": f.records[parts[1]+"/"+parts[2]]})
	default:
		writeJSON(w, 404, map[string]any{"error": "NOT_FOUND"})
	}
}
