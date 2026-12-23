package assistant

import (
	"slices"
	"testing"
)

const salesResult = "# Query result: 3 row(s)\n\n| category | revenue_eur | orders |\n| --- | --- | --- |\n| boards | 12400.50 | 310 |\n| cables | 8720.25 | 95 |\n| cases | 3100.00 | 41 |\n"

// What a person may read as a figure is held to what was read, and what only looks like one is not.
func TestInvented(t *testing.T) {
	e := &evidence{}
	e.said("Compare our sales by category. We aimed for 25,000 euros.")
	e.queried(salesResult)
	e.looked(`{"assets":[{"name":"a","ok":"yes"},{"name":"b","ok":"no"},{"name":"c","ok":"no"},{"name":"d","ok":"no"},{"name":"e","ok":"no"}],"size_bytes":734003200,"updated_at":"2026-12-19T04:31:00Z","id":"0b7e6613-9c1a-4d52-8a10-77de1c2f9e88"}`)
	for _, c := range []struct {
		answer string
		want   []string
	}{
		// Read, however it is written
		{"Boards made **€12,400.50**, cables €8,720 and cases €3.1k.", nil},
		{"Boards made €12\u202f400,50, about 12 thousand euros.", nil},
		{"Boards made 12.400,50 €.", nil},
		{"Boards made 12 400 euros from 310 orders.", nil},
		{"All three made €24,220.75 from 446 orders, just under the 25,000 you aimed for.", nil},
		{"Boards are 51.2% of the total and, at €12,400.50, beat cables, at €8,720.25, by €3,680.25.", nil},
		{"Boards are 51.2\u202f% of the total, over the last\u00a030\u202fdays, from 1\u202fDecember\u202f2026.", nil},
		{"Boards sold over 300 orders, nearly 100 for cables.", nil},
		{"The export is 700 MB.", nil},
		{"There are five assets, and four are not ok.", nil},
		// Not figures
		{"As of 19 December 2026 and between 1 and 24 December, in 2026 and 2025-11, from 2026‑11‑01 to 2026‑12‑01, at 04:31.", nil},
		{"In the last 30 days, the top 5 categories, updated 12 days ago.", nil},
		{"Use Postgres version 16.2, v9, port 5432, localhost:8080, gpt-4 and orders_2024, see #431 and the 3rd step.", nil},
		{"1. Open Pipelines\n2. Pick step 7\n12. Save", nil},
		{"Run this:\n```sql\nSELECT * FROM orders LIMIT 500\n```\nor `LIMIT 250`.", nil},
		{"See [the run](/runs/88123) or https://example.com/a/9912.", nil},
		{"It has four columns: id, name, price and stock.", nil},
		{"| rank | category |\n| --- | --- |\n| 1 | boards |\n| 2 | cables |", nil},
		// Made up
		{"Boards made £12,340 and cables £8,725.", []string{"£12,340", "£8,725"}},
		{"Boards made €12\u202f340.", []string{"€12\u202f340"}},
		{"Boards had 312 orders.", []string{"312"}},
		{"Boards made `12345.67`.", []string{"12345.67"}},
		{"Boards are 58% of the total.", []string{"58%"}},
		{"We sold 1999 boards.", []string{"1999"}},
		{"There were forty-two refunds.", []string{"forty-two"}},
		{"Boards made about 14,000.", []string{"14,000"}},
		{"| category | revenue |\n| --- | --- |\n| boards | 12400.50 |\n| cables | 9150 |", []string{"9150"}},
	} {
		if got := e.invented(c.answer, true, nil); !slices.Equal(got, c.want) {
			t.Errorf("%q: invented = %q, want %q", c.answer, got, c.want)
		}
	}
}

// Away from the data, a small number is mostly a count of what is listed, so only money and large or exact figures are held to what was read.
func TestInventedAwayFromTheData(t *testing.T) {
	e := &evidence{}
	e.looked("Runs are kept for 90 days. The default port is 8080.")
	for _, c := range []struct {
		answer string
		want   []string
	}{
		{"Runs are kept for 90 days, about 3 months, on port 8080, and you can filter by 6 things.", nil},
		{"Revenue was €12,340.", []string{"€12,340"}},
		{"We had 48,211 visitors.", []string{"48,211"}},
		{"Churn was 4.2%.", []string{"4.2%"}},
	} {
		if got := e.invented(c.answer, false, nil); !slices.Equal(got, c.want) {
			t.Errorf("%q: invented = %q, want %q", c.answer, got, c.want)
		}
	}
}

func TestUnknownAddresses(t *testing.T) {
	e := &evidence{}
	e.looked("host: http://airflow.internal:8080/home")
	got := e.unknownAddresses("Open http://airflow.internal:8080/dags or http://localhost:8080/dags/orders, or http://marmot.test/runs. See https://marmotdata.io/docs/MCP/.\n```\ncurl https://other.test\n```", "http://marmot.test")
	if want := []string{"http://localhost:8080/dags/orders"}; !slices.Equal(got, want) {
		t.Errorf("unknown = %q, want %q", got, want)
	}
	e.looked("url: http://marmot.test/webhooks/w1")
	got = e.unknownAddresses("Go to http://marmot.test, http://marmot.test/settings/models, http://marmot.test/api/v1/mcp or http://marmot.test/webhooks/w1, not http://marmot.test/airflow/dags/orders_daily.", "http://marmot.test")
	if want := []string{"http://marmot.test/airflow/dags/orders_daily"}; !slices.Equal(got, want) {
		t.Errorf("unknown on Marmot's own address = %q, want %q", got, want)
	}
}

// A runbook that says to wait ten minutes holds the ten and the 10 of an answer.
func TestANumberReadInWordsIsRead(t *testing.T) {
	e := &evidence{}
	e.looked("> 2. Restart the charger from the control room and wait ten minutes.\n> 3. Then wait twenty-five more.")
	if got := e.invented("Restart it, wait ten minutes, then 25 more.", true, nil); len(got) > 0 {
		t.Errorf("invented %q", got)
	}
	if got := e.invented("Restart it and wait eleven minutes.", true, nil); len(got) != 1 {
		t.Errorf("invented %q", got)
	}
}
