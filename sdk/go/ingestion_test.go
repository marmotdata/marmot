package marmot

import (
	"testing"
)

// Counting is on until somebody switches it off, so leaving it alone and switching it off have to be sent differently.
func TestASwitchedOffCountIsSent(t *testing.T) {
	off := false
	for name, c := range map[string]struct{ untouched, off any }{
		"create": {CreateScheduleInput{}.request(), CreateScheduleInput{CheckTables: &off}.request()},
		"update": {UpdateScheduleInput{}.request(), UpdateScheduleInput{CheckTables: &off}.request()},
	} {
		if v, sent := sentFields(t, c.untouched)["check_tables"]; sent {
			t.Errorf("%s: sent as %s though nobody chose", name, v)
		}
		if v := string(sentFields(t, c.off)["check_tables"]); v != "false" {
			t.Errorf("%s: sent as %q", name, v)
		}
	}
}
