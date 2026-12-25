package assistant

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestANoteSaysATestedKeyThatNobodyTurnedOff(t *testing.T) {
	const mrn = "mrn://asset/table/postgresql/shop.public.orders"
	keys := []map[string]any{{"id": "x", "columns": []string{"id"}, "source": "dbt", "tested": "2026-12-03"}}
	table := func(told bool) string {
		var a map[string]any
		if err := json.Unmarshal([]byte(keyedAsset(t, "o", mrn, "orders", map[string]any{"unique_keys": keys}, "id")), &a); err != nil {
			t.Fatal(err)
		}
		if told {
			a["tested_keys"] = keys
		}
		raw, err := json.Marshal(a)
		if err != nil {
			t.Fatal(err)
		}
		return string(raw)
	}
	const line = "dbt tested on 3 December 2026 that id has one row for each value."
	if got := noteBeside(t, "SELECT count(*) FROM orders", map[string]string{mrn: table(true)}); !strings.Contains(got, line) {
		t.Errorf("not said: %q", got)
	}
	if got := noteBeside(t, "SELECT count(*) FROM orders", map[string]string{mrn: table(false)}); strings.Contains(got, "one row for each value") {
		t.Errorf("turned off and said: %q", got)
	}
}
