---
title: Query audit
description: See every data query run through Marmot, who ran it, what it read and why any were refused, and export the log.
---

import { ThemedImg } from '@site/src/components/ThemedImg';

# Query audit

**Query audit** lists every [data query](data-queries.md) sent to one of your sources through Marmot, allowed or refused: who ran it, from which client, against which source, how many rows came back and the outcome. Reading everyone's queries needs `access:view`; without it you see only your own, under **History** in Query.

## Review queries

1. Open **Query audit** under **Operate**.
2. Choose a time range, then search by caller, table or SQL, or filter by caller and outcome.
3. Expand a query to see its statement, why it was refused or failed and when it ran.

A query you had no access for shows the permission it needed:

<ThemedImg
  lightSrc="/img/query-audit-light.png"
  darkSrc="/img/query-audit-dark.png"
  alt="Query audit listing queries by people and the support-triage-agent service account, with a refused query from tomas.ruiz expanded to show its statement and that it needed the assets:query permission"
/>

A query the source couldn't plan, such as one that names a table it doesn't have, is listed as refused with the source's own error. It never ran, so no rows were read.

From an expanded query, **Open in editor** copies the statement into Query, **Run again** reruns it as you and **View details** shows the full record, including the tables it read and what the catalog said about them when it ran.

## What's recorded

Each query keeps:

- the statement and the source it ran against;
- who ran it: a person, or a service account and the agent acting through it;
- the client: the Query editor, Ask Marmot, the API, the CLI or MCP;
- the tables it read, and their owners and personal data columns as the catalog had them;
- the outcome, the row count and whether the result was cut off at the row limit.

The rows themselves are never recorded. Neither is a query for a source that doesn't exist or doesn't answer queries, because it reaches no source.

## Export

**Export CSV** downloads the queries in the chosen time range, for a review or to keep elsewhere.

## Next steps

- [Data queries](data-queries.md): how queries are checked and which sources answer them.
- [Users and access](Configure/access-control.md): grant `access:view` to the people who review queries.
