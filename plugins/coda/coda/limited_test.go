package coda

import (
	"context"
	"net/http"
	"strings"
	"testing"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

const (
	handbook = "mrn://asset/doc/coda/doca1"
	sales    = "mrn://asset/doc/coda/docb2"
)

func plain(extra map[string]any) pluginsdk.RawConfig {
	c := pluginsdk.RawConfig{"token": testToken}
	for k, v := range extra {
		c[k] = v
	}
	return c
}

// texts tells of each text whether it is marked as open. One that isn't says why.
func texts(t *testing.T, r *pluginsdk.DiscoveryResult) map[string]bool {
	t.Helper()
	out := map[string]bool{}
	for _, d := range r.Documentation {
		out[d.MRN] = false
	}
	for _, s := range r.Statistics {
		if s.MetricName == "marmot.text.open" {
			require.Contains(t, out, s.AssetMRN)
			out[s.AssetMRN] = true
		}
	}
	for _, a := range r.Assets {
		if opened, ok := out[*a.MRN]; ok {
			reason, closed := a.Metadata["text_closed_reason"]
			assert.Equal(t, opened, !closed, *a.MRN)
			if closed {
				assert.Contains(t, reason, "include_limited")
			}
		}
	}
	return out
}

func TestDocsOnlySomeMaySeeAreLeftOut(t *testing.T) {
	for name, tc := range map[string]struct {
		shared []map[string]any
		gone   bool
	}{
		"with nobody":              {[]map[string]any{}, true},
		"with a person":            {withPaula, true},
		"with a group":             {[]map[string]any{grant("write", map[string]any{"type": "group", "groupId": "grp-1", "groupName": "Finance"})}, true},
		"with another workspace":   {[]map[string]any{grant("write", map[string]any{"type": "workspace", "workspaceId": "ws-Other"})}, true},
		"with another company":     {[]map[string]any{grant("readonly", map[string]any{"type": "domain", "domain": "partner.example"})}, true},
		"with none of anyone":      {[]map[string]any{grant("none", map[string]any{"type": "anyone"})}, true},
		"with something new":       {[]map[string]any{grant("write", map[string]any{"type": "planet"})}, true},
		"with its workspace":       {withWorkspace, false},
		"with the owner's company": {[]map[string]any{grant("comment", map[string]any{"type": "domain", "domain": "Private.example"})}, false},
		"with anyone":              {[]map[string]any{grant("readonly", map[string]any{"type": "anyone"})}, false},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFake(t)
			f.pageSize = 1
			f.shared = map[string][]map[string]any{"docB2": tc.shared}
			res := discover(t, f, plain(nil))
			got := byMRN(res)
			assert.Contains(t, got, handbook)
			assert.Equal(t, !tc.gone, got[sales].MRN != nil)
			for m, opened := range texts(t, res) {
				assert.Contains(t, got, m)
				assert.True(t, opened, m)
			}
			if tc.gone {
				assert.NotContains(t, f.paths(), "GET /apis/v1/docs/docB2/pages", "nothing in it is read")
				assert.NotContains(t, f.paths(), "GET /apis/v1/docs/docB2/tables")
			}
			assert.Contains(t, byMRN(discover(t, f, plain(map[string]any{"include_limited": true}))), sales)
		})
	}
}

func TestTheTextsOfADocCodaDoesNotTellAboutStayClosed(t *testing.T) {
	f := newFake(t)
	f.fail["GET /apis/v1/docs/docB2/acl/permissions"] = http.StatusForbidden
	res := discover(t, f, plain(nil))
	assert.Contains(t, byMRN(res), sales)
	seen := map[bool]int{}
	for m, opened := range texts(t, res) {
		seen[opened]++
		assert.Equal(t, !strings.Contains(m, "docb2"), opened, m)
	}
	assert.Positive(t, seen[true])
	assert.Positive(t, seen[false])

	f.fail["GET /apis/v1/docs/docA1/acl/permissions"] = http.StatusForbidden
	for m, opened := range texts(t, discover(t, f, plain(nil))) {
		assert.False(t, opened, m)
	}
	res = discover(t, f, plain(map[string]any{"include_limited": true}))
	assert.Len(t, byMRN(res), 12)
	for m, opened := range texts(t, res) {
		assert.True(t, opened, m)
	}

	f.fail["GET /apis/v1/docs/docA1/acl/permissions"] = http.StatusInternalServerError
	_, err := f.source().Discover(t.Context(), plain(nil))
	require.Error(t, err, "an outage is no limit")
}

func TestToolsTriggerAndPreviewAnswerForALimitedDocAsForNone(t *testing.T) {
	f := newFake(t)
	f.shared = map[string][]map[string]any{"docA1": withPaula}
	s := f.source()
	config := toolConfig("docA1", "docNone")
	config["enable_preview"] = true
	touch := func(doc string) map[string]error {
		_, tool := s.PlanTool(t.Context(), config, req(toolAddRow, map[string]any{"doc_id": doc, "table_id": "grid-Projects", "cells": "Name=x"}, ""))
		watch := s.Watch(t.Context(), config, triggerRowAdded, map[string]any{"tables": []string{doc + "/grid-Projects"}}, nil)
		_, _, preview := s.FetchSampleData(t.Context(), config, &pluginsdk.Asset{Type: tableType, Metadata: map[string]any{"doc_id": doc, "table_id": "grid-Projects"}})
		return map[string]error{"tool": tool, "trigger": watch, "preview": preview}
	}
	absent := touch("docNone")
	for what, err := range touch("docA1") {
		assert.Equal(t, "NotFound", codeOf(err), what)
		assert.Equal(t, "NotFound", codeOf(absent[what]), what)
	}
	assert.NotContains(t, f.paths(), "GET /apis/v1/docs/docA1/tables/grid-Projects/rows")

	f.fail["GET /apis/v1/docs/docA1/acl/permissions"] = http.StatusForbidden
	_, err := s.PlanTool(t.Context(), config, req(toolAddRow, map[string]any{"doc_id": "docA1", "table_id": "grid-Projects", "cells": "Name=x"}, ""))
	assert.NoError(t, err, "a token that is not told goes on working as it did")
	f.fail = map[string]int{}
	config["include_limited"] = true
	_, err = s.PlanTool(t.Context(), config, req(toolAddRow, map[string]any{"doc_id": "docA1", "table_id": "grid-Projects", "cells": "Name=x"}, ""))
	assert.NoError(t, err)
}

func TestADocLimitedWhileWatchedStopsFiring(t *testing.T) {
	f := newFake(t)
	config, err := loadConfig(plain(nil))
	require.NoError(t, err)
	s := f.source()
	w, err := newRowWatch(config, map[string]any{"tables": []string{"docA1/grid-Projects"}}, func(pluginsdk.TriggerEvent) error {
		t.Error("a row of a limited doc fired")
		return nil
	}, s.clock)
	require.NoError(t, err)
	w.c = newClient(context.Background(), f.srv.URL+"/apis/v1", testToken, "test")
	require.NoError(t, w.pollOnce(t.Context()))
	f.shared = map[string][]map[string]any{"docA1": withPaula}
	f.rows["docA1/grid-Projects"] = append(f.rows["docA1/grid-Projects"], map[string]any{"id": "i-New", "name": "Launch", "createdAt": "2999-03-01T00:01:00Z", "updatedAt": "2999-03-01T00:01:00Z"})
	assert.Equal(t, "NotFound", codeOf(w.pollOnce(t.Context())))
}
