package tasks

import "testing"

func TestAStandingRequestIsToldFromAQuestion(t *testing.T) {
	for _, yes := range []string{
		"Every weekday at 09:30 list the parcels that are late.",
		"Each Tuesday, compare the returns with the week before",
		"At 6pm every day, please send me yesterday's takings.",
		"On the first of every month add up what we paid suppliers.",
		"Can you email us the stock that is low every Friday?",
		"Tell me every morning how many parcels are late.",
		"Check the depot table every 15 minutes",
		"Work out the refunds owed each week at 5 p.m.",
		"I'd like you to count the open tickets at 9 every day.",
		"Whenever a parcel system calls our webhook, look up the parcel and say who sent it.",
		"When depot-gate calls our webhook, look up the lorry number it sends.",
		"If the parcels pipeline fails, explain why",
		"Let me know when the parcels pipeline fails.",
		"Alert me if a table is dropped.",
		"As soon as a new asset appears, tag it unreviewed.",
		"I want something I can press that pauses the parcels DAG.",
		"Give us a button that lists the late parcels",
		"We'd like to be able to press a button and see the late parcels",
		"The depot will send us a webhook with a parcel number. Look up who it is for.",
		"Our van app is going to call a webhook with a pickup number. Each time it does, work out which client it was for and what we billed.",
		"The weighbridge posts to our webhook with a plate. For every request, look up the lorry and say who owns it.",
		"The till system is about to start sending: it will send us a webhook per refund. When one arrives, please check whether the refund is over the limit.",
		"Our booking site will call your webhook with a booking id, and whenever it does find the hotel and tell me how many bags it has.",
		"The alarm panel sends an alert with a room name. Once that comes in, list the machines in the room.",
		"Our van app is going to call a webhook with a pickup number; each time it does, work out which client it was for.",
		"Sometimes the fleet sync stalls half way. Every time that happens, list the vans it missed.",
		"New hotels turn up in the bookings now and then. Whenever one does, write me a line about it.",
		"Each Tuesday at 7am I'd like last week's billing next to the week before's",
		"Every morning we want the list of late parcels",
		"We need a one-click way to see which parcels are late",
		"I would like a single-press report of late parcels",
		"Make me an agent that watches the depot table.",
		"We lose track of late parcels. Every day at 8, list them.",
	} {
		if !StandingRequest(yes) {
			t.Errorf("not taken for a standing request: %s", yes)
		}
	}
	for _, no := range []string{
		"How many orders do we get every Monday?",
		"When was the last run?",
		"What happens when a webhook calls?",
		"Tell me when the table was last updated.",
		"Tell me when the table was last updated and who changed it",
		"Tell me if the parcels pipeline failed.",
		"Tell me how many parcels we send every Monday",
		"Show me the parcels sent each day last month.",
		"Every day last week we lost parcels, tell me which",
		"Count the parcels per day since 1 March.",
		"Which pipelines run every hour?",
		"How do I run an agent every Monday at 8?",
		"What does the parcels agent do when a pipeline fails?",
		"If that fails, look in the orders table instead.",
		"When I say sales, use the orders table.",
		"Make it every Tuesday instead.",
		"Do that every Monday at 8",
		"Send me this every morning",
		"List the agents that run daily.",
		"Every Monday is busy.",
		"Every Monday I like to look at the parcels.",
		"Every Monday we need more vans.",
		"Each parcel has a depot, list the depots",
		"Where is the button that runs an agent?",
		"The depot will send us a webhook next year. How does that work?",
		"Some pickups have no weight. Whenever that happens, count it as zero.",
		"The scanner sometimes reads a bag twice. Each time it does, count them once.",
		"The depot sends a webhook for each parcel. Which parcels came in today?",
		"The depot sends us a webhook. When it does, what do you see?",
		"The van app calls a webhook. How do I check it works?",
		"The import failed. When it does, look in the orders table instead.",
		"Our supplier will send 40 boxes. Each time it does, we lose some.",
		"The depot will send us 300 parcels. List the ones that are late.",
		"The depot will send a webhook. Show me how to set it up.",
		"Is there a one-click way to see which parcels are late?",
		"Show me the daily totals for March",
		"Compare Mondays with Tuesdays",
		"",
	} {
		if StandingRequest(no) {
			t.Errorf("taken for a standing request: %s", no)
		}
	}
}
