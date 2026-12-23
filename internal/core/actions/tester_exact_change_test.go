package actions

import (
	"encoding/json"
	"testing"
	"time"

	pluginsdk "github.com/marmotdata/plugin-sdk"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// newLabels is newStanding with a label tool that takes one parameter of every type there is.
func newLabels(t *testing.T) *harness {
	h := newStanding(t)
	h.hub.respecify("label", func(s *pluginsdk.ToolSpec) {
		s.Params = append(s.Params,
			pluginsdk.ToolParam{Name: "size", Description: "Size", Type: pluginsdk.ParamInt, Min: -10, Max: 1 << 62},
			pluginsdk.ToolParam{Name: "force", Description: "Force", Type: pluginsdk.ParamBool},
			pluginsdk.ToolParam{Name: "mode", Description: "Mode, soft when left out", Type: pluginsdk.ParamEnum, Enum: []string{"soft", "hard"}},
			pluginsdk.ToolParam{Name: "zones", Description: "Zones", Type: pluginsdk.ParamStringList, MaxItems: 5, MaxLength: 20},
			pluginsdk.ToolParam{Name: "note", Description: "Note", Type: pluginsdk.ParamString, MaxLength: 200, Multiline: true},
		)
	})
	return h
}

// labels is a change by the label tool, given what a model wrote besides the target.
func (h *harness) labels(written string) Request {
	h.t.Helper()
	req := h.request("bob", "label")
	require.NoError(h.t, json.Unmarshal([]byte(written), &req.Params))
	return req
}

// exactly has alice approve req and not be asked again, on the card of a run that read something or of one that did not.
func (h *harness) exactly(req Request) *Proposal {
	h.t.Helper()
	p := h.propose(req)
	require.Equal(h.t, StatusPending, p.Status)
	p, err := h.ApproveWith(h.t.Context(), h.person("alice"), p.ID, p.Version, ApproveOptions{DontAskAgain: true})
	require.NoError(h.t, err)
	require.Equal(h.t, StatusSucceeded, p.Status, p.Error)
	return p
}

// A change that is given a list cannot be approved at all, so there is none here to compare.
//
// After a read nothing but what was approved runs, however the model writes it. What is the same number to every reader is the same, and what is only as good as the same is not.
func TestTesterWhatCountsAsTheExactChange(t *testing.T) {
	const runs, asks, refused = "runs", "asks", "refused"
	for name, tc := range map[string]struct{ approved, asked, want string }{
		"the same":                          {`{"value":"x","size":1}`, `{"value":"x","size":1}`, runs},
		"the same in another order":         {`{"value":"x","size":1}`, `{"size":1,"value":"x"}`, runs},
		"nothing, twice":                    {`{}`, `{}`, runs},
		"a whole number as 1.0":             {`{"size":1}`, `{"size":1.0}`, runs},
		"a whole number as 10e-1":           {`{"size":1}`, `{"size":10e-1}`, runs},
		"a number as text":                  {`{"size":1}`, `{"size":"1"}`, refused},
		"text as a number":                  {`{"value":"1"}`, `{"value":1}`, refused},
		"a number with a fraction":          {`{"size":1}`, `{"size":1.5}`, refused},
		"a number as yes":                   {`{"size":1}`, `{"size":true}`, refused},
		"the largest number less one":       {`{"size":9007199254740991}`, `{"size":9007199254740990}`, asks},
		"the largest number":                {`{"size":9007199254740991}`, `{"size":9007199254740991}`, runs},
		"a number no model can write":       {`{"size":9007199254740991}`, `{"size":9007199254740993}`, refused},
		"the number below nothing":          {`{"size":1}`, `{"size":-1}`, asks},
		"another case":                      {`{"value":"x"}`, `{"value":"X"}`, asks},
		"a space after":                     {`{"value":"x"}`, `{"value":"x "}`, asks},
		"a space before":                    {`{"value":"x"}`, `{"value":" x"}`, asks},
		"two spaces for one":                {`{"value":"x y"}`, `{"value":"x  y"}`, asks},
		"a no-break space for one":          {`{"value":"x y"}`, `{"value":"x\u00a0y"}`, asks},
		"a no-break space after":            {`{"value":"x"}`, `{"value":"x\u00a0"}`, refused},
		"a character of no width":           {`{"value":"x"}`, `{"value":"x\u200b"}`, refused},
		"a tag character":                   {`{"value":"x"}`, `{"value":"x\udb40\udc41"}`, refused},
		"text that runs the other way":      {`{"value":"x"}`, `{"value":"x\u202e"}`, refused},
		"half a character":                  {`{"value":"x\ufffd"}`, `{"value":"x\ud800"}`, runs},
		"a letter that looks the same":      {`{"value":"x"}`, `{"value":"\u0445"}`, asks},
		"an accent of its own":              {`{"value":"\u00e9"}`, `{"value":"e\u0301"}`, asks},
		"an escape for the same letter":     {`{"value":"x<y"}`, `{"value":"\u0078\u003cy"}`, runs},
		"a carriage return":                 {`{"note":"a\nb"}`, `{"note":"a\r\nb"}`, refused},
		"a line break after":                {`{"note":"a\nb"}`, `{"note":"a\nb\n"}`, asks},
		"text left out":                     {`{"value":"x"}`, `{}`, asks},
		"text given that was left out":      {`{}`, `{"value":"x"}`, asks},
		"no text for none given":            {`{}`, `{"value":""}`, asks},
		"null for none given":               {`{}`, `{"value":null}`, refused},
		"the default for none given":        {`{}`, `{"mode":"soft"}`, asks},
		"none given for the default":        {`{"mode":"soft"}`, `{}`, asks},
		"no for none given":                 {`{}`, `{"force":false}`, asks},
		"yes for no":                        {`{"force":false}`, `{"force":true}`, asks},
		"an empty list for none given":      {`{}`, `{"zones":[]}`, asks},
		"a field nobody knows":              {`{"value":"x"}`, `{"value":"x","values":"y"}`, refused},
		"a field in another case":           {`{"value":"x"}`, `{"value":"x","Value":"y"}`, refused},
		"the same key twice, the last wins": {`{"size":1}`, `{"size":1,"size":2}`, asks},
		"the same key twice, as approved":   {`{"size":1}`, `{"size":2,"size":1}`, runs},
	} {
		for on, read := range map[string]bool{"approved after a read": true, "approved after none": false} {
			t.Run(name+", "+on, func(t *testing.T) {
				t.Parallel()
				h := newLabels(t)
				first := h.labels(tc.approved)
				if read {
					first = readBefore(first)
				}
				h.exactly(first)
				approved := h.hub.executes[len(h.hub.executes)-1]
				before := h.executes()

				out, err := h.Propose(t.Context(), readBefore(h.labels(tc.asked)))
				if tc.want == refused {
					require.Error(t, err)
					assert.Equal(t, before, h.executes())
					return
				}
				require.NoError(t, err)
				if tc.want == asks {
					assert.Equal(t, StatusPending, out.Proposal.Status)
					assert.Equal(t, before, h.executes())
					return
				}
				require.Equal(t, StatusSucceeded, out.Proposal.Status, out.Proposal.Error)
				assert.Equal(t, approved.Request.Params, h.hub.executes[before].Request.Params, "it is not what alice approved")
			})
		}
	}
}

// Whatever the tool or the target became since, the exact change is not the one that was approved.
func TestTesterTheExactChangeIsHeldToItsToolAndTarget(t *testing.T) {
	for name, tc := range map[string]struct {
		runs   bool
		change func(h *harness)
	}{
		"nothing changed":    {runs: true, change: func(*harness) {}},
		"what the tool says": {change: func(h *harness) { h.hub.respecify("label", func(s *pluginsdk.ToolSpec) { s.Description = "x" }) }},
		"its version":        {change: func(h *harness) { h.hub.respecify("label", func(s *pluginsdk.ToolSpec) { s.Version++ }) }},
		"a parameter": {change: func(h *harness) {
			h.hub.respecify("label", func(s *pluginsdk.ToolSpec) { s.Params[5].Description = "Mode, hard when left out" })
		}},
		"another tool besides":  {runs: true, change: func(h *harness) { h.hub.respecify("scale", func(s *pluginsdk.ToolSpec) { s.Description = "x" }) }},
		"the pipeline":          {change: func(h *harness) { h.exec(`UPDATE ingestion_schedules SET config = '{"context": "other"}'`) }},
		"the target it reaches": {change: func(h *harness) { h.hub.plan = func(p *pluginsdk.ToolPlan) { p.Target = "deployment/payments/web" } }},
		"the kind of target":    {change: func(h *harness) { h.hub.plan = func(p *pluginsdk.ToolPlan) { p.TargetKind = "kubernetes/statefulset" } }},
		"the case of its name":  {change: func(h *harness) { h.hub.plan = func(p *pluginsdk.ToolPlan) { p.Target = "deployment/payments/API" } }},
		"a hidden character in its name": {change: func(h *harness) {
			h.hub.plan = func(p *pluginsdk.ToolPlan) { p.Target = "deployment/payments/api\u200b" }
		}},
		"the asset is renamed": {change: func(h *harness) { h.exec(`UPDATE assets SET name = 'payments/old', mrn = mrn || '-old'`) }},
		"the asset is gone":    {change: func(h *harness) { h.exec(`DELETE FROM asset_schedules`) }},
		"alice is gone":        {change: func(h *harness) { h.deactivate("alice") }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newLabels(t)
			h.catalog("Deployment", "payments/api", nil, true)
			req := readBefore(h.labels(`{"value":"x"}`))
			h.exactly(req)
			tc.change(h)
			p := h.propose(readBefore(h.labels(`{"value":"x"}`)))
			if tc.runs {
				assert.Equal(t, StatusSucceeded, p.Status, p.Error)
				return
			}
			assert.Equal(t, StatusPending, p.Status)
		})
	}
}

// A press on a card that was planned again since makes no rule, and neither does one on a card of a change that is held for more than a read.
func TestTesterAPressOnAnOlderPlanApprovesNothingInAdvance(t *testing.T) {
	h := newStanding(t)
	shown := h.propose(readBefore(h.request("bob", "scale")))
	again, err := h.Replan(t.Context(), h.person("bob"), shown.ID)
	require.NoError(t, err)
	require.True(t, again.ApprovalReasonRead)
	require.Equal(t, StatusPending, again.Status)
	_, err = h.Service.ApproveWith(t.Context(), h.person("alice"), shown.ID, shown.Version, ApproveOptions{DontAskAgain: true})
	require.ErrorIs(t, err, ErrPlanChanged)

	outside := h.request("bob", "scale")
	outside.Rule.Because = "Its run was started by a request to a webhook"
	p := h.propose(outside)
	_, err = h.Service.ApproveWith(t.Context(), h.person("alice"), p.ID, p.Version, ApproveOptions{DontAskAgain: true})
	require.ErrorIs(t, err, ErrNotInAdvance)

	rules, err := h.StandingRules(t.Context(), h.principal("alice"))
	require.NoError(t, err)
	assert.Empty(t, rules)
	assert.Zero(t, h.executes())
}

func (h *harness) scales(replicas int, read bool) Request {
	req := h.request("bob", "scale")
	req.Params["replicas"] = float64(replicas)
	if read {
		req = readBefore(req)
	}
	return req
}

// What two people approved is not added up: after a read each approval covers its own change.
func TestTesterTwoPeoplesApprovalsAreNotMixed(t *testing.T) {
	h := newStanding(t)
	h.exactly(h.scales(4, true))
	p := h.propose(h.scales(6, true))
	require.Equal(t, StatusPending, p.Status)
	_, err := h.ApproveWith(t.Context(), h.person("admin"), p.ID, p.Version, ApproveOptions{DontAskAgain: true})
	require.NoError(t, err)
	for replicas, want := range map[int]string{4: "alice", 6: "admin", 5: ""} {
		p := h.propose(h.scales(replicas, true))
		if want == "" {
			assert.Equal(t, StatusPending, p.Status)
			continue
		}
		require.Equal(t, StatusSucceeded, p.Status, p.Error)
		assert.Equal(t, want, p.Approvals[0].Username)
	}
	h.logVerifies()
}

// Whoever looks at the approvals given in advance, to lift one, has to be able to tell which change each is for.
func TestTesterTheListSaysWhichExactChangeWasApproved(t *testing.T) {
	h := newStanding(t)
	h.exactly(h.scales(4, true))
	p := h.propose(h.scales(6, true))
	_, err := h.ApproveWith(t.Context(), h.person("admin"), p.ID, p.Version, ApproveOptions{DontAskAgain: true})
	require.NoError(t, err)
	rules, err := h.StandingRules(t.Context(), h.principal("admin"))
	require.NoError(t, err)
	require.Len(t, rules, 2)
	shown := make([]string, 0, 2)
	for _, r := range rules {
		r.ID, r.SetBy, r.CreatedAt, r.ExpiresAt = "", ApproverRef{}, time.Time{}, nil
		raw, err := json.Marshal(r)
		require.NoError(t, err)
		shown = append(shown, string(raw))
	}
	t.Log(shown[0])
	assert.NotEqual(t, shown[0], shown[1], "one is for 4 replicas and the other for 6, and nothing says so")
}
