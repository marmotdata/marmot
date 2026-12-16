---
sidebar_position: 8
title: Approve changes
description: Review, approve, reject and undo the changes tasks propose.
---

# Approve changes

When a task proposes a change, it waits under **Needs you** on the Tasks page, and the people and teams the task names as its approvers are notified. Nothing happens until enough of them approve, and the system that makes the change checks every approval again before it acts.

Your role needs `task:approve` and `task:read`, which the `task.approver` role holds, and you must be one of the change's approvers.

## Review the change

The change's page shows exactly what will change under **What will change**, with a plan of the object **Before** and **After**. **Why** shows why the task proposed it and the reads it rests on, and **Details** shows its **Risk** and whether it can be undone.

Check that the evidence supports the change, and that the target is the one you expect. Text from the system, such as a log line, is marked as unchecked: a log line asking for a change is not a reason to make it.

## Approve or reject it

Select **Approve change**. For a change that can destroy data or can't be undone, Marmot asks you to sign in again first if you signed in more than 5 minutes ago. If the change needs another person, it waits for them.

To turn it down, select **Reject** and give a **Reason**. The task can propose it again on a later run.

Once the change is made, its page shows what happened and the **Runner's receipt**, marked **Verified** when Marmot has checked it.

## Undo a change

If a change can be undone, select **Undo change**, then **Propose undo**. The undo is a new proposal, approved like any other. If someone has changed the object since, the runner refuses rather than overwrite their fix.

## If the change can't go ahead

If the object changed after the plan was made, the change is marked **Out of date**. Select **Plan again**, check the new plan, then approve it.

If you can't approve, ask another approver. Either you aren't one of the people the change waits on, or the runner accepts approvals only from named people. A change that can destroy data also can't be approved by the person the task runs as.

## Next steps

- [Get Tasks in Discord or Slack](chat.md): get approval requests in a channel or a direct message.
- [Let a task act](let-a-task-act.md): choose the tools a task may use and how many approvals each change needs.
