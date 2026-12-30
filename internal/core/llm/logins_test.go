package llm

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// The web app is held to the same file in logins.test.ts.
func TestThePasswordOfAPastedConnectionIsTakenOut(t *testing.T) {
	raw, err := os.ReadFile("testdata/pasted_logins.json")
	require.NoError(t, err)
	var cases []struct{ Text, Sent string }
	require.NoError(t, json.Unmarshal(raw, &cases))
	require.NotEmpty(t, cases)
	for _, c := range cases {
		assert.Equal(t, c.Sent, WithoutPasswords(c.Text))
		assert.Equal(t, c.Sent, WithoutPasswords(c.Sent), "a second time changes nothing")
	}
}

func TestLongTextIsReadInTime(t *testing.T) {
	start := time.Now()
	for _, s := range []string{"mysql -p", "a:", "://", "host=x password=", "redis-cli "} {
		WithoutPasswords(strings.Repeat(s, 100_000/len(s)))
	}
	assert.Less(t, time.Since(start), 20*time.Second)
}
