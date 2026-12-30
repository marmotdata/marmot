---
title: What Marmot works out by itself
description: What Marmot has learned by itself in the background and how it builds your ontology, semantic layer or knowledge graph from connected sources.
---

# What Marmot works out by itself

Once a source is connected, Marmot learns by itself how your data belongs together. It links things in different systems, finds which tables belong together by the columns they join on, and counts what they hold. You don't build or maintain any of it, and none of it needs a model. Everything Marmot reads for it goes over the connection of the source's own [pipeline](Populating/Pipelines.md), from Marmot to the source.

## Ontology, semantic layer and knowledge graph

These are names people use for the result: what your data is, what belongs with what and how sure that is. In Marmot it isn't a file you write or a model you train. It's the catalog itself, which grows with each run of a pipeline.

## How it works in the background

1. **Reading.** Each run of a pipeline lists what the source holds, with its columns, descriptions and lineage. How often it runs is up to you.
2. **Linking.** As soon as a run has written down what it read, Marmot links it to what other sources listed.
3. **Counting.** After a successful run, Marmot asks the source's tables a few short questions. It does this only for a source that [answers queries](data-queries.md).
4. **Placing.** About once a minute, Marmot puts what changed in its place on the map on Home.

Between runs, Marmot asks a source only what people and agents query, and [what is wrong now](agent-triggers.md#alerts) where you switched that on. The next run goes on counting where the last one stopped.

## What it works out

| What | From what | Where you see it |
| --- | --- | --- |
| Lineage | What the source declares, and the definitions of its views and models | [Lineage](lineage.md) |
| Links between systems | One thing names an address or another exact identifier that only one other thing has | [The page of either](assets.md#links-to-other-systems) |
| Joins that nothing declares | Names of columns suggest a join, then counting how many values are found in the other table proves it | The **Schema** tab and Home |
| Empty columns, categories and periods | [Counts](data-queries.md#tables-marmot-checks-by-itself) of a table's rows | The **Schema** tab |
| Rows that may be there twice, such as a total beside its parts | The sums of a table's number columns | The **Schema** tab |
| Whether a table is read | PostgreSQL's own counters | Told to Ask Marmot, agents and MCP clients |
| Words of wiki pages, tickets and READMEs | The [text of your sources](MCP/index.md#text-from-your-sources) | Search |
| Places, and what depends on them | Data products, containers such as a schema, and the first word that names share | The map on Home |

Joins are looked for in PostgreSQL and TimescaleDB sources. Counts cover [more databases](data-queries.md#tables-marmot-checks-by-itself).

Marmot can also read what is wrong now, such as a firing alert or a workload that keeps crashing. It does so only where the pipeline's tool that lists them is switched on, and repeats what the source says without a judgement of its own. See [alerts](agent-triggers.md#alerts).

Which table replaces another is something Marmot doesn't work out. A person [says it](assets.md#say-that-a-table-is-replaced), and Marmot then puts the new table first.

## Facts and guesses

Marmot tells Ask Marmot, agents and MCP clients only what it holds to be a fact, with where it comes from and when it was last checked:

- **A link** is made only when exactly one thing answers to the address. When two do, Marmot links neither.
- **A join** is told once nearly all values of a column are found in the other table and there are enough of them to rule out chance. Numbers that count up without a gap, such as the IDs of a new table, match by chance. Until something else speaks for such a join, it's a guess. It becomes a fact when a view or a query that people run joins the tables the same way, or when someone confirms it.
- **Rows that may be there twice** can be a guess too.

Ask Marmot, agents and MCP clients aren't told a guess until someone confirms it. People see it on the table's **Schema** tab, and up to five at a time wait under what Marmot has learned on Home. Marmot asks about a join only when the values of at least 99% of the rows are found, the names fit and chance is the only doubt left. Other guesses at joins aren't shown to anyone.

A link goes by itself once the source no longer names the address. The rest you can correct:

| When | Do this | Needs |
| --- | --- | --- |
| A count, join or key is wrong | Open the column on the **Schema** tab and select **Not right** | `assets:manage` |
| A guess is right | Select **That's right** beside it, on Home or on the **Schema** tab | `assets:manage`, and sight of both tables for a join |
| Marmot asks which cluster a source runs in | Choose it on the asset's page | `ingestion:manage` |
| Marmot takes a table to be about people and it isn't | Select **Not about people** on its page | `models:manage` |

What you turned off stays off when the table is counted again.

A join that someone confirmed is told as theirs, and people see who said it and when. Later counts don't overturn it. If they prove the join, it's a fact with the name still beside it. If they speak against it, the join is still told, with a warning that what was found since doesn't fit. **Not right** takes the confirmation back.

Counts are dropped after 60 days unless a run renews them.

## A source that would help

When at least 25 assets link to a place that a plugin reads, such as Google Drive, and nobody has connected it, Marmot says so at the top of **What Marmot learned** on Home. A link that 25 or more assets repeat, such as one in a page footer, doesn't count. People who may manage pipelines and view every asset see it. **Don't suggest** stops it for everyone.

## With and without a model

Reading, linking, counting and placing follow fixed rules, so they work the same with no model connected. A model uses the result: [Ask Marmot](ask-marmot.md), agents and AI clients connected over [MCP](MCP/index.md) take joins and values from it when they write a query.

To see how far Marmot is, ask Ask Marmot "what have you learned?". It answers with the numbers of what you may see. The API gives the same numbers and what is running at this moment:

```bash
curl -s https://marmot.example.com/api/v1/home/learned \
  -H "X-API-Key: ${MARMOT_API_KEY}"
```

You're never told of a link or join unless you may view both ends. People [browsing without an account](Configure/anonymous-access.md) see no joins or counts.

## What it costs the source

Reading costs what the pipeline's run costs. Linking and placing happen inside Marmot. Only counting asks the source for more, within these bounds:

| Bound | Value |
| --- | --- |
| Statements at a time | One, stopped after 10 seconds |
| Time after one run | 5 minutes |
| Tables in one run | 20 |
| Rows in a table | 5 million |
| Read from one BigQuery source in a day | 1 GB |

A database that bills by use may charge for the counting. [Tables Marmot checks by itself](data-queries.md#tables-marmot-checks-by-itself) lists every bound and how to recognise Marmot's own statements in the database.

To limit or stop it:

- **Counting**: edit the pipeline and turn off **Let Marmot count what the tables hold** under **Answer queries**. What was counted there is deleted.
- **One table or column**: tag it as sensitive, such as with `pii`. Its values are then never read.
- **Everything from a source**: pause the pipeline. Marmot asks it nothing more, and counts are dropped after 60 days.

## What it never does

- It never writes to a source to learn from it. Every statement only reads.
- It never makes a source answer queries by itself. An administrator decides that for each pipeline.
- It never sends rows to a model to work any of this out. Joins are compared inside the database, and only numbers leave it.
- It never lists values that are marked or recognised as sensitive.

## Limitations

- A new source isn't fully counted after one run. With 20 tables a run, a large database takes many. On a PostgreSQL, TimescaleDB or CockroachDB server with several databases, each one gets its turn unless you set **Query Database**.
- Marmot doesn't turn wiki pages into definitions. Write those as [glossary terms](glossary.md) or [knowledge](knowledge.md), and Marmot uses them.
- Joins between two databases aren't looked for, only those between tables of one source.
- What a table is about is judged by names and descriptions, so a table with neither may stay "not understood" on the map.

## Next steps

- [Data queries](data-queries.md): let a source answer queries, so that Marmot can count in it.
- [Lineage](lineage.md): see what feeds what, and send your own.
- [Assets](assets.md): add owners, descriptions and terms that no source holds.
