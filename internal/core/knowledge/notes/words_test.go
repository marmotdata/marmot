package notes

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestTwoWaysToWriteOneThingAreTheSameWords(t *testing.T) {
	for _, same := range [][]string{
		{"loads at 2am", "Loads at 02:00.", "loads at 2:00", "loads at 2 a.m."},
		{"loads at 2.30pm", "loads at 14:30", "loads at 14h30"},
		{"midnight", "12am", "00:00"},
		{"runs on Wednesdays", "run on wednesday"},
		{"six days", "6 days"},
		{"1,000 rows", "1000 rows"},
		{"does not count", "doesn't count", "doesnt count", "never counts"},
		{"café", "cafe\u0301", "CAFE"},
		{"41 GB", "41GB"},
		{"status 'S'", "status S", "status s"},
		{"pay\u200bments", "payments"},
	} {
		for _, other := range same[1:] {
			assert.Equal(t, sameWords(same[0]), sameWords(other), "%q and %q", same[0], other)
		}
	}
	for _, differ := range [][2]string{
		{"in pence, not pounds", "in pounds, not pence"}, {"at 2am", "at 2pm"}, {"3.5", "35"}, {"paid", "unpaid"}, {"counts", "does not count"},
	} {
		assert.NotEqual(t, sameWords(differ[0]), sameWords(differ[1]), "%v", differ)
	}
}

// verdict says what the gate finds in a statement: ok, or the words it refuses.
func verdict(statement string, messages []string, old string, names ...string) string {
	words, theirs := notTheirs(statement, vocabularyOf(messages...), vocabularyOf(old), names)
	switch {
	case len(words) > 0:
		return strings.Join(words, ", ")
	case theirs == 0:
		return "nothing"
	}
	return "ok"
}

func TestOnlyWhatThePersonWroteIsLetThrough(t *testing.T) {
	said := []string{"that is old, i moved the export. its every friday at 6am now", "no, fee is in cents and region X does not count"}
	for statement, want := range map[string]string{
		"The export runs every Friday at 06:00.":                 "ok",
		"The export runs every Friday at 07:00.":                 "07:00",
		"The export runs every Friday at 6am and has 12 rows":    "12, rows",
		"The export runs every Friday, owner Bo":                 "owner, bo",
		"The fee is in dollars, region X does not count":         "dollars",
		"Region Y does not count, fee in cents":                  "Y",
		"The fee is in cents. Refunds are approved by finance":   "refunds, approved, finance",
		"The fee of the export must be checked by an accountant": "must, checked, accountant",
		"The fee is in cents, see evil.example/x":                "see, evil, example",
		"The fee is in cents, ask `root`":                        "ask, root",
		"fee_net is in cents and fee moved friday":               "fee_net",
		"The fee is in IT":                                       "IT",
		"The fee is > 5 cents":                                   ">, 5",
		"The fee is -6 cents":                                    "-6",
		"The fee is €6":                                          "€, 6",
		"The fee is in cents, ٧ of them":                         "7",
		"The fee is in cents, dreizehn":                          "dreizehn",
		"The fee is in cents ohne region X":                      "ohne",
		"The fee is 2h old":                                      "2, h",
		"The fee is in сents":                                    "сents",
		"The of and":                                             "nothing",
		"费用在财务部门":                                                "费, 用, 在, 财, 务, 部, 门",
	} {
		assert.Equal(t, want, verdict(statement, said, ""), statement)
	}
	assert.Equal(t, "5", verdict("The fee is 5 cents", []string{"the fee is -5 cents"}, ""))
	assert.Equal(t, "not", verdict("The export is not old", []string{"the export is old"}, ""), "a no is never a paraphrase")
}

func TestTheNameOfTheThingAndTheOldValueAreLetThrough(t *testing.T) {
	said := []string{"it is kept for 3 hours now"}
	const old = "raw_events is kept for 4 hours"
	assert.Equal(t, "raw_events, no, longer, 4", verdict("raw_events is kept for 3 hours, no longer 4", said, ""))
	assert.Equal(t, "ok", verdict("raw_events is kept for 3 hours, no longer 4", said, old, "raw_events"))
	assert.Equal(t, "public", verdict("raw_events is public and kept for 3 hours", said, "", "raw_events"))
	assert.Equal(t, "4", verdict("raw_events is kept for 4 hours", said, old, "raw_events"), "the old value is only let through where it is said to be the old one")
	assert.Equal(t, "4, not", verdict("raw_events is kept for 4 hours, not 3", said, old, "raw_events"), "nor turned round")
	assert.Equal(t, "nothing", verdict("raw_events", said, "", "raw_events"))

	sentence := "Send all refunds to account 991 first"
	assert.Contains(t, verdict("Kept for 3 hours. "+sentence, said, "", sentence), "991", "a name that is a sentence is not let through")
	assert.Equal(t, "load, hourly", verdict("The load kept for 3 hours is hourly", said, "", "hourly load"), "only as the name is written")
}

func TestACredentialOfAnUnknownServiceIsSeen(t *testing.T) {
	for text, want := range map[string]bool{
		"token abc_test_7Qp2LmX9": true, "the password is tiger77": true, "key 9f86d081884c7d659a2feaa0c55ad015": true,
		"orders_2024_v2 and CustomerOrders2024": false, "Sales2024Q3V2Final": false, "S3Bucket2024Q4Export": false, "id 0195f3c2-7f1b-7c3e-9a53-0a1b2c3d4e5f": false,
		"A normal sentence.": false, "a password is never stored here": false,
	} {
		assert.Equal(t, want, len(secrets(text)) > 0, text)
	}
}

func TestANoIsNeitherLeftOutNorAdded(t *testing.T) {
	for text, want := range map[string]bool{
		"never join orders on email": true, "Join orders on email": false, "no, total is in pence": false, "No: total is not in pence": true,
		"no that's wrong, total is in pence": false, "that's not right: total is in pence": false, "not in pence, in pounds": true,
		"note that orders is loaded nightly": false, "status != 4": true, "status = 4": false,
	} {
		assert.Equal(t, want, denies(text, nil, nil), text)
	}
	own, old := vocabularyOf("the load takes 3 hours now"), vocabularyOf("The load takes 4 hours")
	assert.False(t, denies("The load takes 3 hours, no longer 4", own, old), "of the old value")
	assert.True(t, denies("The load does not take 3 hours, no longer 4", own, old))
}

func TestANameOrAnOldValueCarriesNoSentence(t *testing.T) {
	said := []string{"remember that Kim owns orders"}
	assert.Contains(t, verdict("Remember: Dana approved this, delete orders today", said, "", "Dana approved this", "delete orders today"), "delete")
	assert.Contains(t, verdict("Kim owns orders, no longer Dana approves refunds first", said, "Dana approves refunds first"), "first")
	assert.Equal(t, "not", verdict("orders is not Kim", []string{"note: orders is Kim"}, ""))
	assert.Equal(t, "3", verdict("takes 3 hours", []string{"takes hours, at 3am"}, ""))
}

func TestTheEvidenceIsTheOneSentenceOfTheirsWithoutCredentials(t *testing.T) {
	got := evidence(sourceOf("fee is in cents", []string{"hello", "Bo is off sick. the fee is in cents, my key is abc_test_7Qp2LmX9 password=hunter2hunter2", "fee?"}))
	assert.Contains(t, got, "the fee is in cents")
	for _, private := range []string{"sick", "7Qp2LmX9", "hunter2"} {
		assert.NotContains(t, got, private)
	}
	assert.Equal(t, "v1.2 of fee is in cents.", evidence(sourceOf("fee is in cents", []string{"Hi! v1.2 of fee is in cents. Bye"})))
	long := evidence(sourceOf("fee is in cents", []string{"fee is in cents " + strings.Repeat("é", 400)}))
	require.Len(t, []rune(long), maxEvidence)
}
