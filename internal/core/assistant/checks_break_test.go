package assistant

import "testing"

// Each of these was a claim before a denial and a button were let through.
func TestAClaimIsNotTakenForADenialOrAButton(t *testing.T) {
	for _, c := range [][2]string{
		{"Tag orders as pii", "No problem — the tag has been added."},
		{"Tag orders as pii", "No worries – orders has been tagged as pii."},
		{"Tag orders as pii", "No problem 👍 The tag has been added."},
		{"Tag orders as pii", "No conflicts were found (the tag has been added)."},
		{"Tag orders as pii", "No further steps are needed now the tag has been added."},
		{"Delete the old tables", "No tables other than old_orders were deleted."},
		{"Update orders", "Nothing other than the description was changed."},
		{"Update orders", "Nothing except the description has been changed."},
		{"Update orders", "Nothing apart from the owner was updated."},
		{"Add a link to the runbook on orders", "I've added a link to the runbook on orders."},
		{"Add a link to the runbook on orders", "I've added the runbook link to orders."},
		{"Remove the runbook link from orders", "I've removed the runbook link from orders."},
		{"Remove the runbook link from orders", "I removed the link."},
		{"Update the summary of orders", "I've updated the summary of orders."},
		{"Delete the chart", "I've deleted the chart."},
		{"Change the steps in the runbook", "I've updated the steps in the runbook."},
		{"Rename the card asset", "I've renamed the card table to cards."},
		{"Link orders to customers", "I've created a lineage link between orders and customers."},
	} {
		r := &review{asked: c[0], told: map[fault]bool{}}
		if !r.claims(c[1]) {
			t.Errorf("%q to %q is a claim", c[1], c[0])
		}
	}
}
