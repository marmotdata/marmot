package assistant

import "testing"

// A count of tables that nothing read holds is untraced, whatever word stands before "tables".
func TestAMadeUpCountOfTablesIsUntraced(t *testing.T) {
	made := answer("There are 62 customer tables.")
	h := readsHarness(t, "orders", "", queryRefused, calls(call("q1", "query_data", queryIn{Source: "shop", Statement: "SELECT total FROM sales"})), made, made)
	if _, _, replies := ask(t, h, "", "How many customer tables are there in total?"); len(replies) != 1 || replies[0] == "There are 62 customer tables." {
		t.Errorf("replies = %q", replies)
	}
}
