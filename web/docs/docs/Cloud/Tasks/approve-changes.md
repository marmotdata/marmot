---
sidebar_position: 8
title: Approve changes
description: Review, approve, reject and undo the changes tasks propose.
---

# Approve changes

When a task proposes a change, it waits for you on the Tasks page, and everyone who can approve it is notified. Nothing happens until enough people approve, and the runner checks every approval again before it acts.

You need `task.approver`, or to be an admin.

## Review the change

The change's page shows exactly what will change, with the runner's plan of the object before and after. It also shows why the task proposed it, with the evidence it gathered, and how risky the change is and whether it can be undone.

Check that the evidence supports the change, and that the target is the one you expect. Text from the system, such as a log line, is marked as unchecked: a log line asking for a change is not a reason to make it.

## Approve or reject it

Select Approve change. If you signed in more than 5 minutes ago, Marmot asks you to sign in again first. If the change needs a second person, it waits for them.

To turn it down, select Reject and give a reason. The task can propose it again on a later run.

Once the change is made, its page shows what happened and the runner's signed receipt.

## Undo a change

If a change can be undone, select Undo change, then Propose undo. The undo is a new proposal, approved like any other. If someone has changed the object since, the runner refuses rather than overwrite their fix.

## If the change can't go ahead

If the object changed after the plan was made, the change is marked Out of date. Select Plan again, check the new plan, then approve it.

If you can't approve, the runner may only accept named approvers, or the change is of the highest risk and the task runs as you. Ask another approver.

## Next steps

- [Get Tasks in Discord or Slack](chat.md): get approval requests in a channel or a direct message.
- [Let a task act](let-a-task-act.md): choose the tools a task may use and how many approvals each change needs.
