---
title: Ask Marmot on Marmot Cloud
description: What differs when you use Ask Marmot on Marmot Cloud, including Tasks, suggestions, the usage allowance and who can use it.
---

import { ThemedImg } from '@site/src/components/ThemedImg';

# Ask Marmot on Marmot Cloud

[Ask Marmot](../ask-marmot.md) answers questions about your catalog and data, and makes changes once you approve them. On Marmot Cloud it also works with Tasks and suggests questions, and each instance has a usage allowance. [Ask Marmot](../ask-marmot.md) covers everything else: what it can answer, how changes and undo work, and who sees a conversation.

## Tasks

Ask Marmot can read your [Tasks](Tasks/index.md) and their results. It can also run, pause and resume a task, and each of these waits for your approval like any other change.

Ask Marmot runs only while you're there. For work without you, such as a nightly check, create a task.

## Suggestions and conversation settings

**Settings → Ask Marmot** holds the settings for the whole instance, and changing them needs `assistant:manage`:

<ThemedImg
  lightSrc="/img/cloud-settings-assistant-light.png"
  darkSrc="/img/cloud-settings-assistant-dark.png"
  alt="Settings, Ask Marmot, with conversations kept for 30 days, and Suggest questions and tasks turned on under Suggestions"
  size="panel"
/>

**Suggest questions and tasks** turns suggestions on or off. Suggestions are questions on **Home** and ready-made tasks picked for your instance's catalog. **Refresh suggestions** picks them again after the catalog changes.

## Usage allowance

Each instance has a daily and monthly allowance for Ask Marmot. When it runs out, Ask Marmot shows "Marmot has reached this instance's limit for now." until the allowance renews.

## Who can use it

Using Ask Marmot needs `assistant:use`, which the `admin` and `user` roles hold. To turn it off for some people, give them a custom role without it. On Marmot Cloud, roles can also cover one data product, asset or source, and Ask Marmot follows the same limits. See [access control](access-control.md).

## Next steps

- [Ask Marmot](../ask-marmot.md): what it can answer, how approval works and its limitations.
- [Tasks](Tasks/index.md): run work like this on a schedule or when an alert fires.
- [Query access](query-access.md): choose who can query which sources.
