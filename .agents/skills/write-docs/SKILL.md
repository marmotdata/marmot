---
name: write-docs
description: Use when writing, restructuring or reviewing a user docs page in web/docs/docs. Covers choosing the page type, the template for each type, the components to use, method switchers, screenshots, code examples, the sidebar and what to leave out.
---

# Write a docs page

Readers arrive from search or a link, scan for the part they need and leave, and more of them are agents reading
on someone's behalf. Every page, and every section, makes sense on its own. The rules are R-DOC-* and R-WRITE-*
in `RULES.md`; `make verify-prose` checks the ones a tool can.

## 1. Choose the page type (R-DOC-4)

| Type | Answers | Title |
|---|---|---|
| Concept | What is this, how does it work, when should I use it? | A noun phrase: "Serving queries" |
| How-to | How do I do this one task? | An imperative: "Serve queries from your network" |
| Reference | What exactly are the options? | A noun phrase: "Serving configuration reference" |
| Tutorial | Can I learn this by doing it once? | An imperative goal: "Catalog your first Postgres database" |

A feature whose trust model or mechanism takes more than a couple of paragraphs gets a concept page and a how-to.
Anything smaller, such as a plugin or a CLI command, is one page: a one-line purpose, setup steps, then a
"Configuration" section of reference tables. A separate reference page only when the options outgrow a table.

## 2. Use the template

Sections appear in this order and are left out when empty.

- **Landing page** (a section's `index.md`): one paragraph on what the section covers, then cards to its pages
  in sidebar order.
- **How-to**: a one-line purpose, "Before you start" (states the reader can check, such as "Marmot is served
  over HTTPS"), the task as `<Steps>` or headed sections, "Check that it worked", a "Troubleshooting" table of
  what you see and what to do, "Next steps".
- **Concept**: an opening paragraph with the facts that matter most, "How it works" (a diagram or numbered
  list), a section per idea, "Limitations", "Next steps". No steps and no tabs.
- **Reference**: a one-line purpose, then tables by group. No narrative.
- **Guide** (one task across systems): "Before you start", a two-sentence "How it works" linking the concept
  page, `<Steps>` with a method switcher wherever there is more than one way, "Check that it worked",
  "Troubleshooting", "Next steps".

Open with what the thing does or what the page gets done (R-WRITE-11). For anything that crosses a network
boundary, say the direction of every connection in the opening paragraph. Link the pages of one feature to each
other in the first paragraph and in "Next steps".

## 3. Components

| Content | Use |
|---|---|
| A sequence of steps that each need explanation, code or tabs | `<Steps>` and `<Step title="...">` from `@site/src/components/Steps`, imperative titles |
| Filling in one form, one line per step | A numbered list |
| The same step in the UI, CLI or Terraform | `<Tabs groupId="method" queryString>` from `@theme/Tabs`, tabs in that order, UI first and `default`; only tabs for methods that exist (R-DOC-6) |
| Alternatives that are not tools (per-backend config) | `<Tabs items={...}>` with `<TabPanel>`, only when a reader needs exactly one |
| Data loss or a security risk | `<TipBox variant="warning" title="...">`, at most one per section; anything else is a sentence (R-DOC-7) |
| A screenshot | `<ThemedImg lightSrc darkSrc alt size>` (R-DOC-8) |
| Options, flags, ports, errors | A Markdown table of at most 4 columns |
| A mechanism | An inline SVG in `<figure className="doc-diagram" role="img" aria-label="...">` whose label describes the mechanism in sentences, or a numbered list |

In a method switcher the sentence before the tabs is method-neutral, the UI tab is numbered steps with the exact
labels in bold, and anything true for every method sits outside the tabs. No API tab unless the API is the only
way. A tool is a prerequisite only when it is the only way to do the task, and the first paragraph says so.

## 4. Steps, code and screenshots

- One action per step: the action first, then the result. Mark optional steps "Optional:". More than about 10
  steps means the task should be split.
- Name UI labels exactly, in bold (**Save**), with the permission in code the first time (`assets:manage`).
- Introduce every code block with a sentence ending in a colon. No `$` prompt, output in its own block, one task
  per block and lines under about 80 characters (R-DOC-9).
- Secrets come from the environment (`${PG_PASSWORD}`); placeholders are `<lower-kebab-case>` and are explained
  the first time; self-hosted examples use `https://marmot.example.com`.
- A UI task shows its screen right after the steps (or inside the UI tab), filled with the page's own example
  values and introduced by a sentence ending in a colon.
- Keep a rhythm: no more than about three short paragraphs or one list in a row without a screenshot, code, a
  table or steps. No summary block at the top that repeats the sections.

## 5. Sidebar and URLs

Add a new page to `web/docs/sidebars.ts` under the section for the person who does the job, with a short
sentence-case label. Move pages in the sidebar, not on disk; when a page must move or go, keep its old URL with a
`slug` or a redirect in `docusaurus.config.ts` (R-DOC-10).

## 6. Leave out

- What the UI already shows, steps that repeat a button's own label, and defaults visible in the form.
- Capabilities the product does not offer today, plans and "coming soon" (R-DOC-11, R-WRITE-13).
- Edge cases that do not change what the reader does next; put them in troubleshooting if they matter.
- Lines that narrate the page or restate a heading, and captions describing what a screenshot plainly shows.
- A closing section that repeats the page ("What you built", "Summary"); end with "Next steps" (R-WRITE-25).
- Niche tools in examples: use a widely used one or say it generically ("when a deployment fails", not
  "when a Flux release fails") (R-WRITE-28).
- Project jargon ("pilot team", "stakeholders", "adoption"): say "one team", "the people who use it" (R-WRITE-24).
- Hedges and announcing phrases ("note that", "keep in mind", "actually", "very") and wordy forms ("in order
  to", "be able to") (R-WRITE-23, R-WRITE-26).
- A second clause that restates the first, and a "why" the reader didn't need. One fact per sentence.
- Marketing.

Write it straight to the point: lead each sentence with the action or the fact, prefer the shortest word that
is exact, and cut any sentence the reader could lose without missing something they do or decide.

## 7. Check

1. Run `make verify-prose VALE_LEVEL=warning` and fix the warnings on the pages you touched.
2. Read the section's pages in sidebar order: each should continue from the previous one, and its "Next steps"
   should name the page the reader most likely wants next.
