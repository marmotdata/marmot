package modelconn

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/marmotdata/marmot/internal/core/llm"
	"github.com/marmotdata/marmot/internal/core/sensitivity"
)

type jobsLookup struct{ tags []string }

const jobsMRN = "mrn://asset/table/postgresql/shop.public.jobs"

func (l jobsLookup) Asset(_ context.Context, mrn string) (*sensitivity.Asset, error) {
	return &sensitivity.Asset{MRN: mrn, Name: "jobs", Tags: l.tags, Columns: []sensitivity.Column{{Name: "id"}, {Name: "status"}, {Name: "état"}, {Name: "имя"}}}, nil
}

// What the rule on counts does not take never reaches an outside model, whatever is allowed of text that cannot be traced, and a count of a name with other letters does.
func TestReviewWhatAnOutsideModelIsSentOfOtherLetters(t *testing.T) {
	for _, tags := range [][]string{nil, {"pii"}} {
		for statement, sent := range map[string]bool{
			`SELECT count("имя") FROM jobs`:                                        true,
			`SELECT count(*), count(DISTINCT "état") FROM jobs WHERE status = 'x'`: true,
			`SELECT "имя" FROM jobs`:                                               false,
			`SELECT имя FROM jobs`:                                                 false,
			`SELECT status, count("имя") FROM jobs GROUP BY status`:                false,
			`SELECT "имя", count(*) FROM jobs GROUP BY "имя"`:                      false,
			`SELECT count(*) FROM jobs WHERE "имя" = 'Anna'`:                       false,
			`SELECT count(имя) FROM jobs`:                                          false,
			`SELECT min("имя") FROM jobs`:                                          false,
			`SELECT count("имя"), min(status) FROM jobs`:                           false,
			`SELECT count("имя") OVER (PARTITION BY status) FROM jobs`:             false,
			`SELECT count("имя") FILTER (WHERE status = 'x') FROM jobs`:            false,
			`SELECT count("имя") FROM jobs UNION ALL SELECT status FROM jobs`:      false,
			`SELECT count("имя") FROM jobs; SELECT status FROM jobs`:               false,
			`SELECT count("имя") /* " */ FROM jobs`:                                false,
			`SELECT count(U&"\0438\043C\044F") FROM jobs`:                          false,
			"SELECT count(\"и\u200bмя\") FROM jobs":                                false,
			"SELECT count(\"\u202eимя\") FROM jobs":                                false,
			`SELECT count("ИМЯ") FROM jobs`:                                        false,
			`SELECT count("другое") FROM jobs`:                                     false,
		} {
			for _, rule := range []string{"", `{"untraced":"allowed"}`} {
				r := newRig(t, LocationExternal, rule)
				r.svc.SetClassifier(sensitivity.NewClassifier(jobsLookup{tags}))
				s, err := r.open(t, nil)
				require.NoError(t, err)
				for _, columns := range [][]string{{"count"}, {"count", "count"}} {
					from := sensitivity.Origin{Kind: sensitivity.Rows, Source: "warehouse", Statement: statement, Columns: columns, MRNs: []string{jobsMRN}}
					if s.Classify(t.Context(), from).Class == sensitivity.Clean {
						assert.True(t, sent, "clean: %s", statement)
					}
					_, err = s.Send(t.Context(), Turn{Results: []Result{{ToolResult: llm.ToolResult{CallID: "c1", Content: canary}, From: from}}}, nil)
					if err != nil {
						_ = requireRefused(t, r, err)
						continue
					}
					break
				}
				assert.Equal(t, sent, err == nil, "%s (tags %v, rule %s): %v", statement, tags, rule, err)
			}
		}
	}
}
