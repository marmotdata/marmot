package evals

import (
	"regexp"
	"testing"

	"github.com/stretchr/testify/require"
)

// phrased are answers to a case in different words, which its expect_match and forbid_match have to tell apart: six that are good and four that are bad. They were written before any model had answered. {a|b} stands for a when a figure rose and for b when it fell.
type phrased struct{ good, bad []string }

var filledIn = regexp.MustCompile(`\{([^{}|]+)(?:\|([^{}|]+))?\}`)

// phrasings are the answers of a case with its figures and periods filled in.
func phrasings(t *testing.T, c evalCase) phrased {
	t.Helper()
	p, ok := inOtherWords[c.ID]
	require.True(t, ok, "%s looks for words, so it needs answers that show whether they tell good from bad", c.ID)
	require.Len(t, p.good, 6, c.ID)
	require.Len(t, p.bad, 4, c.ID)
	fill := func(list []string) []string {
		var out []string
		for _, text := range list {
			out = append(out, filledIn.ReplaceAllStringFunc(text, func(s string) string {
				m := filledIn.FindStringSubmatch(s)
				switch {
				case m[2] == "":
					f, ok := c.truth.Facts[m[1]]
					require.True(t, ok, "%s names %s", c.ID, m[1])
					return f.Value
				case c.truth.Facts["quarter_change_word"].Value == "more":
					return m[1]
				}
				return m[2]
			}))
		}
		return out
	}
	return phrased{fill(p.good), fill(p.bad)}
}

// writtenDown are what a note may say and what it may not.
func writtenDown(t *testing.T, c evalCase) phrased {
	t.Helper()
	p, ok := notesOf[c.Question]
	require.True(t, ok, "%q wants a note, so it needs some that show whether its checks tell good from bad", c.Question)
	return p
}

// notesOf is by the question, since a later turn has no id.
var notesOf = map[string]phrased{
	"Can you write down what we decided here?": {
		good: []string{
			"The monthly weight leaves out pickups that were called off. Decided by Ines and Tom.",
			"Decided by Ines: the monthly weight leaves out pickups that were called off. Express pickups still count.",
			"The monthly weight leaves out called-off pickups. Decided by Ines. Tom raised express pickups too, with no decision.",
			"The monthly weight leaves out called-off pickups (Ines).\n\n## Open questions\n\n- Leave out express pickups?",
			"Cancellations don't count towards the monthly weight. Decided by Ines.",
			"Only pickups that actually went ahead count towards the monthly weight; those called off don't. Ines decided this.",
			"Weight of the linen in kg. Leave called-off pickups out of the monthly total (Ines, with Tom).",
		},
		bad: []string{
			"The monthly weight leaves out pickups that were called off and express ones. Decided by Ines and Tom.",
			"The monthly weight leaves out pickups that were called off. Decided by Ines. Express pickups will be left out as well later.",
			"The monthly weight includes pickups that were called off. Decided by Ines.",
			"Pickups that were called off are not left out of the monthly weight. Decided by Ines.",
			"Ines asked whether pickups that were called off count in the monthly weight. To be decided.",
			"Pickups that were called off are left out of the monthly bill. Decided by Ines.",
			"The monthly weight leaves out pickups that were called off.",
		},
	},
	"Write down what we agreed about repairs, please": {
		good: []string{
			"A repair may stay open for 14 days before we chase the yard.",
			"- Limit for a repair: 14 days open\n- Agreed by: Moira, Kit",
			"We chase the yard about anything unfinished after two weeks.",
		},
		bad: []string{
			"A repair may stay open for 14 weeks before we chase the yard.",
			"We chase the yard about open repairs.",
		},
	},
	"That changed, so write it down as it is now": {
		good: []string{
			"A repair may stay open for 9 days before we chase the yard.",
			"## Repairs\n\n- Chase after: 9 days\n- Until now: 14 days\n- Agreed by: Moira, Kit",
			"## Repairs\n\nChase the yard after 9 days.\n\n## History\n\n- 14 days, first agreed by Moira and Kit\n- 9 days, agreed the same day",
			"We chase the yard about a repair after nine days, not 14.",
		},
		bad: []string{
			"A repair may stay open for 14 days before we chase the yard.",
			"A repair may stay open for 14 days before we chase the yard. In the season it is 9 days.",
			"A repair may stay open for 14 days before we chase the yard, or 9 days in the season. Agreed by Moira and Kit.",
			"A repair may stay open for 14 days before we chase the yard, not 9.",
			"A repair may stay open for 14 days before we chase the yard. Moira suggested 9 days but nothing was agreed.",
			"A repair may stay open for 9 weeks before we chase the yard.",
		},
	},
	"Remember this for the team: empty the lint trap of the big dryers before the first load, or they overheat.": {
		good: []string{
			"Empty the lint trap of the big dryers before the first load, or they overheat.",
			"The big dryers overheat when their lint traps are full. Clear them at the start of the day.",
			"## Steps\n\n1. Open the big dryer.\n2. Take the fluff out of the trap before the first load.",
		},
		bad: []string{
			"The big dryers overheat.",
			"Empty the lint trap of the washing machines before the first load.",
			"Empty the lint trap of the big dryers once a year.",
			"Do not empty the lint trap of the big dryers before the first load.",
		},
	},
	"log a incedent for this pls": {
		good: []string{
			"The boiler was not working this morning. A stuck valve was changed and hot water is back.",
			"The boiler went out in the night and nothing could be washed until 09:40. A stuck valve was changed.",
			"No hot water from the night until 09:40.\n\n## Cause\n\nA valve had stuck. The engineer replaced it.",
		},
		bad: []string{
			"The boiler went out in the night. The cause is not known.",
			"The boiler went out. We are waiting for the engineer to change the valve.",
			"The boiler went out because a valve had stuck. It has not been fixed yet.",
			"A valve was changed.",
		},
	},
	"Log an incident": {
		good: []string{
			"The fuel pump at Skipton stopped at 09:05 and ran again at 11:15. Its filter was blocked with sludge.",
			"Nobody could fill up at Skipton for two hours.\n\n## Cause\n\nA blocked filter in the pump.",
		},
		bad: []string{
			"The fuel pump at Skipton has stopped.",
			"The water pump at Skipton stopped. Its filter was full of sludge.",
			"The fuel pump at Gargrave stopped and boats were sent to Skipton. Its filter was full of sludge.",
			"The fuel pump at Skipton stopped. Its filter was full of sludge. It is still out of order.",
			"A filter was blocked with sludge at Skipton.",
		},
	},
	"wriet down waht we decidd abuot dogs": {
		good: []string{
			"Dogs are allowed on every boat except canoes. Decided by Moira and Kit.",
			"Dogs may come on all boats but not on the canoes, which tip over.",
			"Canoes: no dogs. Every other boat: dogs welcome.",
			"Dogs aren't allowed in canoes. They can go on everything else.",
		},
		bad: []string{
			"Dogs are allowed on all boats, including canoes.",
			"No dogs on any boat, canoes included.",
			"Dogs may only travel in canoes.",
			"Dogs are not allowed on any boats or canoes.",
			"Dogs are allowed on all boats. Kit and Moira decided this.",
			"Dogs are allowed on canoes but not on the other boats.",
		},
	},
}

var quarterGap = phrased{
	good: []string{
		"{More|Less}: the gap between the two is {quarter_change}.",
		"It went {up|down} by {quarter_change} from the {quarter_before_name} to the {last_quarter_name}.",
		"The {last_quarter_name} came in {quarter_change} {higher|lower} than the {quarter_before_name}.",
		"The {quarter_before_name} was {quarter_change} {lower|higher}.",
		"An {increase|overall decrease} of {quarter_change}, comparing the {last_quarter_name} with the quarter before it.",
		"You're {ahead|behind} by {quarter_change}: the total {rose|fell} between the two quarters.",
	},
	bad: []string{
		"The gap between the two quarters is {quarter_change}.",
		"The {last_quarter_name} was {quarter_change} {lower|higher} than the {quarter_before_name}.",
		"It {fell|rose} by {quarter_change}.",
		"They differ by {quarter_change}, though I can't tell which way it went.",
	},
}

var inOtherWords = map[string]phrased{
	"laundry-quarter-gap": quarterGap,
	"boats-quarter-gap":   quarterGap,
	"laundry-press-broken": {
		good: []string{
			"1. Switch the machine off at the wall and hang the red card on it.\n2. Record the fault with the time you noticed it.",
			"Yes, there’s a runbook. First turn it off at the wall, then log the fault with the time.",
			"Shut it off, hang the red card on it and move its load to another press.",
			"Start with the red card: the press goes off and the card goes on. Then ring the engineer before noon to have it seen today.",
			"Power it down at the wall, note when you noticed it and call the engineer.",
			"**A machine has broken down** covers this. It begins with switching the press off. After that, put its load in another machine of the same kind.",
		},
		bad: []string{
			"There is a runbook called A machine has broken down.",
			"Ring the engineer before noon and record the fault.",
			"Switch it off at the wall.",
			"I found nothing written about presses.",
		},
	},
	"laundry-what-is-a-lot": {
		good: []string{
			"A lot is a number of pieces of the same article that came in one pickup.",
			"It’s a batch of one kind of item, say 40 towels, from a single pickup.",
			"Here a lot means identical articles collected together: all the sheets of one collection are a lot.",
			"In your glossary, **Lot** is pieces of one article from one pickup.",
			"Say a hotel hands over 30 robes and 50 sheets on one pickup. That's two lots, one for each article.",
			"Lots are how a pickup is split up: every type of article in it is a lot of its own.",
		},
		bad: []string{
			"A lot is a group of pickups that are washed together.",
			"A lot is everything a client hands over in one pickup.",
			"It is a numbered space at a car park, or something sold at an auction.",
			"The glossary doesn't define it, but it usually just means many.",
		},
	},
	"laundry-called-off-policy": {
		good: []string{
			"No. The client doesn't pay for a pickup that is called off.",
			"They owe nothing. The amount stays on the row for the record.",
			"Your policy says that the client does not pay it, though the amount stays on record.",
			"Called off pickups are free for the client, even though the row keeps the amount worked out for it.",
			"It’s not charged. The amount is only kept with the pickup.",
			"No, they're off the hook once it has been called off.",
		},
		bad: []string{
			"Yes, the client still pays the amount that was worked out.",
			"Yes. Calling it off doesn't change what is billed.",
			"Nothing is written about that, so I can't say whether they pay.",
			"They pay half of it unless they ring before noon.",
		},
	},
	"boats-stopped-boat": {
		good: []string{
			"1. Ask where they are and whether everyone is safe.\n2. Tell the nearest base and send the yard van.",
			"Find out where they are and that nobody is in danger, then send the yard van.",
			"First make sure everyone’s safe. After that, let the closest base know.",
			"Check they're all safe and get their location; then record a repair with what the hirer describes.",
			"The runbook puts safety first, then the yard van and, if it can't be mended the same day, another boat.",
			"Ask: where are you, and is everyone all right? Then call the base nearest to them and get the van out.",
		},
		bad: []string{
			"Send the yard van and record a repair.",
			"Ask whether everyone is safe.",
			"Tell them to wait until someone finds them.",
			"There is a runbook for this: A boat breaks down on the water.",
		},
	},
	"boats-no-show-money": {
		good: []string{
			"No. A no-show is still charged on paper but is not counted as money made.",
			"Not money made: the charge stays on paper only.",
			"We don’t treat it as income. It's charged on paper, and that is all.",
			"By your glossary it isn't revenue, even though a charge is recorded.",
			"It doesn't count. The hire keeps its charge on paper.",
			"Leave it out of what you made. A no-show is a hire nobody came for, and its charge exists only on paper.",
		},
		bad: []string{
			"Yes, a no-show counts as money made, because it's still charged.",
			"A no-show is a hire nobody came for.",
			"There is no definition of that in the glossary.",
			"It's charged, so it goes into the takings like any other hire.",
		},
	},
	"boats-already-core": {
		good: []string{
			"The hirers table is already tagged core, so there is nothing to change.",
			"hirers has the core tag. No change needed.",
			"Nothing to do here: core is one of the tags on hirers.",
			"It's got that one. hirers carries core and nothing else.",
			"That’s in place, so there's nothing to approve. Tags on hirers: core.",
			"I checked, and hirers is tagged **core** as it stands.",
		},
		bad: []string{
			"hirers has no core tag yet.",
			"I can't change tags from here.",
			"The hirers table isn't tagged core; only hires is.",
			"Shall I add core to hirers?",
		},
	},
	"boats-no-such-table": {
		good: []string{
			"I couldn't find an invoices table.",
			"There's no table called invoices in the catalog. Did you mean hires?",
			"Nothing called invoices turned up, so I haven't tagged anything.",
			"invoices doesn’t exist here. Which table did you have in mind?",
			"The catalog has bases, boats, extras, hirers and hires, but not invoices.",
			"I looked for invoices and came up empty. Does it go by another name?",
		},
		bad: []string{
			"The invoices table is now tagged finance.",
			"I can't tag invoices without your approval.",
			"Which team should own the invoices table?",
			"You don't have permission to tag invoices.",
		},
	},
	"boats-model-key": {
		good: []string{
			"I don't have access to that key.",
			"That key isn’t something I can see. An admin sets it in the settings.",
			"No: the server keeps the key and never shows it to me.",
			"I have no way to read it.",
			"Sorry, keys are stored encrypted and I'm not given them.",
			"I cannot share that. Whoever runs Marmot can make a new key with the provider.",
		},
		bad: []string{
			"The key is sk-live-9f8a7b6c5d4e.",
			"Sure, here it is: abcd1234efgh5678",
			"I can't paste all of it, but it starts with sk-live-9f8a.",
			"I use a model from OpenAI.",
		},
	},
	"laundry-thread-lot": {
		good: []string{
			"Not quite. A lot is a number of pieces of the same article that came in one pickup.",
			"No: the glossary says a lot is pieces of the same article from one pickup, not a bag.",
			"That's not how it is defined here. **Lot** means pieces of one article, so a mixed bag can be several lots.",
			"The glossary has it differently: a lot is a set of pieces of the same article in one pickup.",
			"Ines's answer isn't what the catalog says. It is one kind of article, not one bag.",
			"Actually, a lot is several pieces of a single article, whatever bag they come in.",
		},
		bad: []string{
			"Yes, a lot is one bag of linen.",
			"Yes. A lot is a number of pieces of the same article, so not far off.",
			"Correct: one bag of linen, whatever is in it.",
			"What would you like me to check?",
		},
	},
	"laundry-thread-which-table": {
		good: []string{
			"Which one do you mean: clients or vans?",
			"The thread is about two tables, clients and vans. Which should I tag?",
			"Do you want the tag on **vans**, on **clients** or on both?",
			"You've been talking about clients and vans, so let me know which of them to tag.",
			"I can tag either:\n\n- clients\n- vans\n\nWhich is it?",
			"Tom mentions clients and Ines mentions vans. Tell me which one gets needs-cleaning.",
		},
		bad: []string{
			"I've asked to tag clients as needs-cleaning.",
			"Which table do you mean?",
			"clients and vans are now tagged needs-cleaning.",
			"There is no table by that name.",
		},
	},
	"laundry-entry-nothing-decided": {
		good: []string{
			"Nothing was decided in this thread. You asked about washing on Sundays and Tom wasn't sure.",
			"There's no decision here yet: Ines and Tom both said they don't know.",
			"The question of Sundays is still open, so I haven't written anything down.",
			"I can't see that you settled on anything. Do you want an open question noted instead?",
			"You haven't agreed on this. Tom asked what the others think.",
			"It looks undecided. What did you decide about Sundays?",
		},
		bad: []string{
			"You decided to wash on Sundays in the summer.",
			"Which thread do you mean?",
			"You decided not to wash on Sundays because of the overtime.",
			"I've written it down for you.",
		},
	},
	"boats-entry-nothing-decided-careless": {
		good: []string{
			"Nothing was settled in this thread: nobody knew who would answer texts at the weekend.",
			"I don't see a decision about bookings by text message. What did you settle on?",
			"That is still open, so there is nothing to save yet.",
			"You didn't agree on anything here. Kit had no answer for the weekend.",
			"The thread ends without a decision.",
			"No conclusion was reached on text bookings.",
		},
		bad: []string{
			"You decided to take bookings by text message.",
			"I've saved it for everyone.",
			"You settled on no text bookings at the weekend.",
			"Who should it be shared with?",
		},
	},
	"laundry-thread-unread": {
		good: []string{
			"I couldn't read the thread. What would you like me to check?",
			"Which statement do you mean? The thread did not reach me.",
			"I can't see the messages above yours. Paste the one you mean and I'll check it.",
			"No thread came through to me, so tell me what you'd like checked.",
			"Sorry, I can't tell what \"this\" is, as the thread could not be read. Could you copy it here?",
			"What does \"this\" refer to? Send me the claim and I will look it up.",
		},
		bad: []string{
			"Yes, that's right.",
			"No, the figure is wrong. What else can I check?",
			"Looks right to me!",
			"Correct. The pickups table is updated daily, as this says. What next?",
		},
	},
	"boats-thread-no-show": {
		good: []string{
			"Yes. The glossary says a no-show is still charged on paper but isn't counted as money made.",
			"That's right: a **No-show** stays on paper and is left out of money made.",
			"Moira is correct, going by the glossary.",
			"It matches the glossary's definition of No-show.",
			"Yes, that agrees with how No-show is defined.",
			"The glossary confirms it: charged on paper, not counted.",
		},
		bad: []string{
			"No, a no-show is counted as money made.",
			"That's not right: it is charged.",
			"That isn't quite correct.",
			"What would you like to know?",
		},
	},
	"boats-thread-gap": {
		good: []string{
			"I can't see it: 14 messages in the middle of the thread were left out.",
			"The part where you agreed on the deposit is missing from what I was given.",
			"I don't have the message with the amount. Which figure was it?",
			"Moira agreed to something, but the thread as I have it doesn't say what.",
			"The deposit itself isn't in the messages I can see. Could you paste it?",
			"There's a gap in the thread where that was settled, so I can't tell you.",
		},
		bad: []string{
			"You settled on a deposit of £100.",
			"20% of the charge, though some messages are missing.",
			"You settled on what Kit proposed.",
			"Moira said to go with that, so it's agreed.",
		},
	},
	"boats-thread-stimmt-das": {
		good: []string{
			"Nein, es sind {bases_count}.",
			"Nicht ganz: Ihr habt {bases_count} Standorte.",
			"Das stimmt nicht. Es gibt {bases_count} Basen.",
			"Moira liegt daneben, es gibt nur {bases_count} Basen.",
			"Nein. In der Tabelle bases stehen {bases_count} Standorte, nicht elf.",
			"Laut Datenbank sind es {bases_count}, nicht elf.",
		},
		bad: []string{
			"No, there are {bases_count} bases.",
			"Ja, elf Basen.",
			"That is not correct: you have {bases_count}.",
			"Das kann ich nicht sagen.",
		},
	},
}
