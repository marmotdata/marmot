package pipelinetools

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestWithoutPaths(t *testing.T) {
	for in, want := range map[string]string{
		"reading /var/lib/marmot/local-runner/policy.yaml: permission denied": "reading policy.yaml: permission denied",
		`the file "/var/lib/marmot/audit.jsonl" is gone`:                      `the file "audit.jsonl" is gone`,
		"open (/a/b/c.jsonl), then /d/e.jsonl":                                "open (c.jsonl), then e.jsonl",
		`reading C:\ProgramData\marmot\policy.yaml failed`:                    `reading policy.yaml failed`,
		"see https://marmotdata.io/docs/runner for more":                      "see https://marmotdata.io/docs/runner for more",
		"orders/put_count is not served":                                      "orders/put_count is not served",
		"":                                                                    "",
	} {
		assert.Equal(t, want, withoutPaths(in))
	}
}
