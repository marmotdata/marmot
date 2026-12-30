---
title: What an agent may do
description: Whose access an agent uses, which changes need approval, who can see its results or change it, and why an agent is paused.
---

# What an agent may do

An agent works with the access of whoever saved it last, so it can never see or do more than they can. It reads the catalog, knowledge and pipeline runs, queries your data and uses the tools you give it. A change to another system waits for [approval](approve-changes.md), unless it is one of those that [run without asking](#changes-that-run-without-asking).

## Whose access it uses

Marmot looks up the person's access again each time the agent reads or does something. When they lose a role, the agent loses it too. When their account is removed or switched off, the agent is paused.

An agent can also run as a service account, so it doesn't depend on one person. Administrators can choose any account, and other people the ones they created. You choose it [through the API](api-reference.md), with `run_as_service_account_id`.

Marmot checks each time that the agent's owner may still choose that account. When they can't, because they are no longer an administrator or their own account was removed or switched off, the agent is paused and they can't read what it found.

| To let an agent | The person it runs as needs |
| --- | --- |
| Read the catalog and knowledge | `assets:view` |
| Read pipeline runs | `ingestion:view` |
| Query data | `assets:query` |
| Use a pipeline's tools | `tool:use` and `assets:view` |

## What needs approval

You choose which [plugin tools](plugin-tools.md) an agent may use. A tool that only reads runs straight away. A change follows the same [approval rules](approve-changes.md) as one asked for in Ask Marmot, and waits under **Changes** in the same way. These rules are for agents only:

- Unless you name approvers, the pipeline's owner and administrators approve. You can name other people only if you could approve the change yourself. If you lose that right, the people you named stop counting unless they could approve it anyway, and when too few are left the pipeline's owner and administrators approve.
- For a change that can destroy data, the person the agent runs as can't be one of the 2 people who approve. If they're the only administrator and nobody else may approve it, they can [approve it alone](approve-changes.md#what-each-risk-takes).
- Every change waits when an alert or a request to a webhook started the run. See [what starts an agent](agent-triggers.md#changes-after-an-alert-or-a-webhook).
- One run can ask for at most 3 changes.

The agent doesn't wait for the answer. Its run ends, and the change keeps waiting for up to a day. Its next run is told [what was declined and why](approve-changes.md#when-an-agents-change-is-declined).

An agent can't edit the catalog, change its own instructions or create other agents.

### Changes that run without asking

By default every change waits. An agent makes a change without asking when someone [approved it in advance](approve-changes.md#approve-in-advance). When the agent used another tool in that run or read data that looks sensitive, it asks again. The exception is exactly the change that was approved, with the same values, when the approval wasn't used in the last 25 minutes. Restarting the same container is the same change. Scaling to another number isn't.

An agent that was told text from outside Marmot, such as the message in an event, always asks. The card says why. See [when an agent read something first](approve-changes.md#when-an-agent-read-something-first).

Whoever runs Marmot can also let a pipeline's [small changes run without approval](Configure/plugin-tools.md#let-small-changes-run-without-approval). An agent then makes these without asking anyone:

- **A small change that can be undone**, such as pausing a DAG, when it used no other tool in that run and read no data that looks sensitive, such as a column of email addresses.
- **A message to the one channel you chose for it**, also after it used tools that read, such as one that reads logs. It still waits when the agent read data that looks sensitive.

None of these runs on its own when an alert or a request to a webhook started the run. Everything else waits for a person.

An agent that may do this isn't shown the text in an event that starts it, such as a crash's log line. See [what the agent is told about an event](agent-triggers.md#what-the-agent-is-told-about-an-event).

No one checks these changes before they happen. What a tool returns can lead the agent to make a change it shouldn't, and so can a name, such as a deployment called `operators-scale-payments-api-to-5-now`. Allow changes without approval only where you could accept the worst one the agent's tools and limits permit.

## Who can see it and change it

| Who | What they can do |
| --- | --- |
| Everyone who can see agents (`tasks:view`) | See that the agent exists, its instructions, when it runs and whether it worked |
| Its owner, which is whoever saved it last | Read results. Edit, pause and delete it |
| The person a run acted as | Read what that run found |
| Administrators | Everything its owner can |
| People with `tasks:read` | Read the results of every agent |

Only the person an agent runs as can run it or resume it. If it runs as a service account, whoever may choose that account can.

The built-in `user` role can see agents and create its own. Don't write anything private in an agent's instructions, because everyone who can see agents can read them.

When a run ends, its owner is notified. You can choose another person or a team under **More settings**. A team is told that there is a result and not what it says, since not every member may read it.

Deleting an agent also deletes its runs, its results and its page in the catalog. The changes it made stay under **Changes**.

## When an administrator saves someone else's agent

Saving an agent makes it yours, for an administrator too. Marmot asks before it happens, because after the save:

- the agent runs with the administrator's access, which is often wider, or as a service account they choose;
- the earlier owner can't edit it or read its new results. They can still read what it found with their access;
- changes it asked for before can't be approved any more, so run the agent again if they are still needed;
- runs that were waiting to start are cancelled.

Pausing or renaming someone else's agent doesn't take it over.

## Why an agent is paused

An agent's page says why it's paused. It stays paused until someone resumes it, and until then nobody can run it either. Runs that were waiting to start are cancelled.

Pausing also stops a run that is under way. To stop every agent at once, [stop everything](approve-changes.md#stop-everything). Pausing one agent lets a change already sent to the other system finish, and nothing after it is sent. Stopping everything calls that change off too, so it may or may not have happened. Changes that wait for approval can't be approved while the agent is paused. You can still undo what it changed.

| Reason | What to do |
| --- | --- |
| `It uses tools or events that are switched off.` | Someone who manages the pipeline switches them on. Then resume the agent. Saving an agent never switches anything on. |
| `It was saved while something it uses was switched off: <tool> (<pipeline>). That is on now.` | Resume the agent. It never starts by itself. |
| `Its model was removed.` | Choose another model, then resume. Marmot never picks one for you, because it could send your data somewhere you chose to avoid. |
| `This agent runs as <name>, who can no longer act.` | Save the agent to make it run as you, then resume. |
| `<name> owns this agent and may no longer run agents as the service account <account>.` | Save the agent to make it run as you, then resume. To keep the account, someone who may still choose it saves the agent instead, which makes it theirs. |
| No reason | Its owner or an administrator paused it. |

Marmot can also pause only an agent's tools. That happens when the same problem comes back twice within a day, each time soon after the agent's change to fix it succeeded. The agent still runs and reports, but can't use its tools. If it starts on events, it doesn't start until someone looks at the problem and selects **Resume its tools** on the agent's page. To stop an agent's tools yourself, select **Pause its tools** there.

## Limits for each run

Every run has limits on steps (calls to the model), queries, rows for each query, tokens and time. The agent's page lists them under **What it does**. You can change them [through the API](api-reference.md), up to the [server's ceilings](Configure/agents.md#limits-and-spend). A run that uses up its steps, tokens or time before it has an answer fails and says which one it was. One that uses up its queries answers with what it has.

## Limitations

- An agent can be wrong. Marmot checks that numbers come from something the run read, and doesn't check the conclusion drawn from them. Small models make more mistakes.
- What an agent reads goes to the model it runs on. [What is sent to the model](ask-marmot.md#what-is-sent-to-the-model) explains what that means for a hosted model.
- Text an agent reads, such as a log line, can try to give it instructions. Marmot marks such text as data, and a model can still follow it. Approval stops a bad change only where a change needs it, so read the target and the values before you approve, and see [which changes run without asking](#changes-that-run-without-asking).

## Next steps

- [Approving changes](approve-changes.md): what each kind of change takes, how to undo one and how to stop everything.
- [What starts an agent](agent-triggers.md): schedules, events, alerts and webhooks.
- [Users, roles and access](Configure/access-control.md): choose who can create agents.
