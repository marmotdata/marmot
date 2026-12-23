package assistant

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/google/uuid"

	"github.com/marmotdata/marmot/internal/core/dataquery"
	"github.com/marmotdata/marmot/internal/core/modelconn"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

// record is what the model is told of an answer of the API, and where it came from. What others wrote in a record of Marmot's is left out for a model that may not have it, before the text is made: redaction can join two fields once they are one text.
func (s *Service) record(ctx context.Context, conn modelconn.Connection, tr *transport, op *Operation, path string, res *apiResult) (string, sensitivity.Origin) {
	own, names, held := s.ownWords(ctx, op, res)
	if len(names) == 0 {
		return describeResult(res), s.apiOrigin(ctx, tr, op, path, res)
	}
	rest := s.apiOrigin(ctx, tr, op, path, own)
	all := together(ctx, rest, derived(held))
	if s.models.MayHave(ctx, conn.ID, withoutLookup.Classify(ctx, all)) {
		return describeResult(res), all
	}
	return describeResult(own) + fmt.Sprintf("\n%s: %s", LeftOut, strings.Join(names, ", ")), rest
}

// jobValues are what Marmot itself writes in the fields of a job's run that otherwise hold what an OpenLineage event said.
var jobValues = []string{"BATCH", "STREAMING"}

// ownWords is an answer without what others wrote in it, the fields that went and what they held. No names means that there is nothing to leave out.
func (s *Service) ownWords(ctx context.Context, op *Operation, res *apiResult) (own *apiResult, names []string, held sensitivity.Held) {
	if res == nil || res.Status >= 400 {
		return nil, nil, sensitivity.Held{}
	}
	var body any
	dec := json.NewDecoder(bytes.NewReader(res.Body))
	dec.UseNumber()
	if dec.Decode(&body) != nil {
		return nil, nil, sensitivity.Held{}
	}
	held = sensitivity.Held{Class: sensitivity.UntracedText, Why: "Read what others wrote in a record of Marmot's"}
	drop := func(o map[string]any, fields ...string) {
		for _, f := range fields {
			if !hasAny(o, []string{f}) {
				continue
			}
			delete(o, f)
			if !slices.Contains(names, f) {
				names = append(names, f)
			}
		}
	}
	switch {
	case strings.HasPrefix(op.Path, "/api/v1/query/history"):
		// A database can quote the value it failed on
		held = sensitivity.Held{Class: sensitivity.Sensitive, Why: "Read what sources said of queries"}
		eachObject(body, func(o map[string]any) bool {
			// signed is the receipt again with the error in it
			drop(o, "error", "signed")
			if r, ok := o["runner_receipt"].(map[string]any); ok && r["status"] != dataquery.ReceiptVerified && r["status"] != dataquery.ReceiptMissing {
				// One that did not verify is kept with whatever it claimed
				drop(o, "runner_receipt")
				o["runner_receipt"] = map[string]any{"status": r["status"]}
			}
			return true
		})
	case strings.HasPrefix(op.Path, "/api/v1/assets/run-history/"):
		eachObject(body, func(o map[string]any) bool {
			for _, f := range []string{"id", "run_id", "job_name", "job_namespace", "type", "error_message"} {
				v, _ := o[f].(string)
				if uuid.Validate(v) != nil && !slices.Contains(jobValues, v) {
					drop(o, f)
				}
			}
			return true
		})
	}
	if len(names) == 0 {
		return nil, nil, sensitivity.Held{}
	}
	raw, err := json.Marshal(body)
	if err != nil {
		// It was JSON a moment ago
		raw = []byte("{}")
	}
	slices.Sort(names)
	return &apiResult{Status: res.Status, Body: raw}, names, held
}
