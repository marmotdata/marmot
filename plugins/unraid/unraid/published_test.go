package unraid

import (
	"io"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The tags whose schema every question is held to: the API of the first Unraid that has it built in, that of 7.2.9 and today's. Unraid publishes the schema under the GPL, so nothing of it is kept here.
var publishedTags = []string{"v4.25.3", "v4.37.7", "main"}

const publishedSchema = "https://raw.githubusercontent.com/unraid/api/%s/api/generated-schema.graphql"

var (
	typeForm    = regexp.MustCompile(`(?ms)^type (\w+)[^{\n]*\{(.*?)^\}`)
	commentForm = regexp.MustCompile(`(?s)""".*?"""`)
	fieldForm   = regexp.MustCompile(`(?m)^  (\w+)(?:\((?:[^()]|\([^)]*\))*\))?: ([\[\]!\w]+)`)
)

// types reads each type of a schema as its fields and their types.
func types(schema string) map[string]map[string]string {
	out := map[string]map[string]string{}
	for _, t := range typeForm.FindAllStringSubmatch(commentForm.ReplaceAllString(schema, ""), -1) {
		fields := map[string]string{}
		for _, f := range fieldForm.FindAllStringSubmatch(t[2], -1) {
			fields[f[1]] = strings.Trim(f[2], "[]!")
		}
		out[t[1]] = fields
	}
	return out
}

func lacks(schema map[string]map[string]string, on string, fields []field) []string {
	var out []string
	for _, f := range fields {
		next, ok := schema[on][f.name]
		if !ok {
			out = append(out, on+"."+f.name)
			continue
		}
		if _, object := schema[next]; object != (len(f.below) > 0) {
			out = append(out, on+"."+f.name+" is "+next)
		}
		out = append(out, lacks(schema, next, f.below)...)
	}
	return out
}

// TestPublishedSchema downloads the schemas Unraid publishes when MARMOT_UNRAID_PUBLISHED_API is set, and holds every question against them.
func TestPublishedSchema(t *testing.T) {
	if os.Getenv("MARMOT_UNRAID_PUBLISHED_API") == "" {
		t.Skip("set MARMOT_UNRAID_PUBLISHED_API=1 to compare with the schema Unraid publishes")
	}
	client := http.Client{Timeout: 2 * time.Minute}
	for _, tag := range publishedTags {
		t.Run(tag, func(t *testing.T) {
			res, err := client.Get(strings.Replace(publishedSchema, "%s", tag, 1))
			require.NoError(t, err)
			defer func() { _ = res.Body.Close() }()
			require.Equal(t, http.StatusOK, res.StatusCode)
			text, err := io.ReadAll(io.LimitReader(res.Body, 8<<20))
			require.NoError(t, err)
			schema := types(string(text))
			require.Contains(t, schema, "Query")
			for q := range questions {
				assert.Empty(t, lacks(schema, "Query", parse(q)), q)
			}
		})
	}
}

// TestQuestionsAskNothingSecret keeps out the fields that hold commands, secrets, people's notes or serial numbers, and everything that changes something.
func TestQuestionsAskNothingSecret(t *testing.T) {
	for q := range questions {
		assert.True(t, strings.HasPrefix(q, "query "), q)
		var walk func([]field)
		walk = func(fields []field) {
			for _, f := range fields {
				assert.NotContains(t, []string{"id", "command", "labels", "networkSettings", "hostConfig", "templatePath", "tailscaleStatus", "comment", "csrfToken", "regGuid", "flashGuid", "apikey", "uuid", "serial", "serialNum", "machineId", "logs", "logFile", "sizeRootFs", "sizeRw"}, f.name, q)
				walk(f.below)
			}
		}
		walk(parse(q))
	}
}
