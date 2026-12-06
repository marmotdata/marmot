The Markdown plugin catalogues a folder of Markdown files as [knowledge entries](https://marmotdata.io/docs/knowledge): policies, decisions, runbooks, incidents, guides, references, facts, brand voice, writing styles and design systems. Each file becomes one entry of its kind, with its title, summary, tags and write-up, and the owners, status, details, review date and links to the assets it governs that its frontmatter declares.

The folder can be:

- a local folder, or a single file such as `AGENTS.md`
- a folder in a Git repository, such as a handbook's `docs/`, cloned at a branch or tag
- an S3 prefix
- a [SilverBullet](https://silverbullet.md) space, read over its HTTP file API

Files stay the source of truth. Each run reads them again, updates the entries that changed and removes the entries whose files are gone.

## How a file becomes an entry

| Entry | Comes from |
| --- | --- |
| Kind and asset type | `kind` in the frontmatter, else the first matching `kind_mapping` rule, else `default_kind`. A file with none of these is skipped |
| Title | `title`, else the first level-one heading, else the file name |
| Summary | `summary` or `description`, else the first paragraph of prose (headings, lists, tables, quotes, code and comments are skipped), at most 500 characters |
| Write-up | The body after the frontmatter, without the heading used as the title |
| Status | `status`, else the kind's default: `accepted` for a decision, `active` for every other kind |
| Details | Keys named after the kind's details, at the top level or under `fields` |
| Owners | `owners` (or `owner`) |
| Tags | `tags`, plus the pipeline's `tags` |
| Links | `applies_to`, `documents` and `related_to` |
| Review and force dates | `review_by`, `effective_from` (or `in_force_from`) |
| Replaces | `supersedes` (or `replaces`) |
| Provider | `Markdown`, or `SilverBullet` for a SilverBullet space |

An entry's asset type is its kind's (`Runbook`, `Decision`, `Brand Voice` and so on), which is what makes Marmot treat it as knowledge rather than a plain asset: it appears on the Knowledge pages, in `search_knowledge` and under **Knowledge that applies here**.

:::note[What Marmot applies today]
Marmot's plugin interface carries an asset's name, type, description, tags, links and metadata, but not yet a knowledge entry's status, details, owners, links to other assets, dates or write-up. Until it does, the plugin checks those against the kind exactly as Marmot would and records them in the entry's metadata: owners under `owners`, as the GitHub plugin records CODEOWNERS, and the rest under `knowledge`, shaped like Marmot's own knowledge save request. The write-up is sent as plugin documentation. Entries show with no status until someone sets one in Marmot, and anything set there is kept across runs.
:::

A value Marmot would refuse, such as a date written as `next week`, a status the kind does not have or a reference without its `url`, is left out and listed under `knowledge.problems` in the metadata and in the run's log. The rest of the entry is still catalogued.

## Prerequisites

- **Local folder:** read access for whoever runs the plugin.
- **Git:** a repository URL the runner can clone. For a private repository, a [fine-grained personal access token](https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/managing-your-personal-access-tokens) with Contents: read, or an SSH key. See [File Sources](./Shared%20Configuration/File%20Sources.md).
- **S3:** `s3:GetObject` and `s3:ListBucket` on the prefix.
- **SilverBullet:** version 3, and an API token issued in the SilverBullet dashboard (or the server's `SB_AUTH_TOKEN`) with read access to the space, or write access if `propose_edit` is used. The token is read from `silverbullet.token`, or from `$SILVERBULLET_TOKEN` when that is unset. SilverBullet 2 serves the same file API and should work, but is untested.

## Configuration

### A local folder

```yaml
path: "/srv/handbook"
kind_mapping:
  - pattern: "runbooks/**"
    kind: "runbook"
  - pattern: "adr/**"
    kind: "decision"
  - pattern: "policies/**"
    kind: "policy"
tags:
  - "handbook"
```

### A folder in a Git repository

```yaml
path: "git::https://github.com/acme/platform.git//docs?ref=main"
git_source:
  token: "${GITHUB_TOKEN}"
collection: "platform-docs"
kind_mapping:
  - pattern: "runbooks/**"
    kind: "runbook"
exclude:
  - "drafts/**"
```

Entries from github.com link to the file on GitHub. For another host, set `link_base_url` to the address files are shown at, such as `https://gitlab.example.com/acme/platform/-/blob/main/docs`.

### A single file, such as AGENTS.md

Instructions written for coding agents have no frontmatter, so read them anyway and give them a kind:

```yaml
path: "git::https://github.com/acme/app.git//AGENTS.md?ref=main"
include_without_frontmatter: true
default_kind: "guide"
```

### SilverBullet

```yaml
silverbullet:
  url: "https://notes.example.com"
  token: "${SILVERBULLET_TOKEN}"
  folder: "Knowledge"
exclude:
  - "Library/**"
kind_mapping:
  - pattern: "Runbooks/**"
    kind: "runbook"
```

`folder` narrows the space to one folder, and paths in `include`, `exclude`, `kind_mapping` and the tools are relative to it. `Library/` holds SilverBullet's own libraries, so leave it out. Plain `http` is refused unless the host is this machine, since the token goes with every request; for a SilverBullet inside the same cluster, such as `http://silverbullet.notes.svc:3000`, set `allow_http: true`.

The plugin reads files through `GET /.fs` and `GET /.fs/<path>` with the `X-Sync-Mode` header, as SilverBullet's own clients do, and never follows a redirect, so the token cannot be sent to another host.

### Settings

| Setting | Default | Meaning |
| --- | --- | --- |
| `path` | | Folder or file: a local path, `s3://bucket/prefix` or `git::<url>//<path>?ref=<ref>` |
| `silverbullet.url`, `.token`, `.folder`, `.allow_http` | | Read a SilverBullet space instead of `path` |
| `collection` | The repository, bucket, folder or host name | Part of every entry's MRN, so two folders with the same paths stay apart |
| `include` | `["**/*.md"]` | Globs of files to read. `*` stays within a folder, `**` crosses folders |
| `exclude` | | Globs of files to skip |
| `kind_mapping` | | `pattern` and `kind` pairs; the first match wins |
| `default_kind` | | Kind of a file nothing else gives one. Empty skips it |
| `include_without_frontmatter` | `false` | Read files with no frontmatter too |
| `max_file_bytes` | 1 MiB | Larger files are skipped |
| `link_base_url` | GitHub or SilverBullet | Where people read the files |
| `tools.paths`, `tools.max_file_bytes` | none, 256 KiB | What `propose_edit` may change |

## Frontmatter

Frontmatter is YAML between a first line of `---` and the next `---` (or `...`), the form SilverBullet, Obsidian, Hugo and Jekyll share.

```markdown
---
kind: decision
status: accepted
title: Count MRR from paid invoices
summary: MRR is counted from paid recurring invoice lines.
owners: ["team:Billing", "alice@example.com"]
tags: [finance, metrics]
applies_to:
  - mrn://asset/table/bigquery/analytics.marts.fct_mrr
documents: [mrr-dashboard]
review_by: 2027-04-01
decided_at: 2026-04-02
deciders: [Billing, Data platform]
supersedes: adr/0001-count-mrr-from-subscriptions.md
---
## Context

Subscriptions overstated revenue...
```

| Key | Meaning |
| --- | --- |
| `kind` | `policy`, `decision`, `runbook`, `incident`, `guide`, `reference`, `fact`, `brand-voice`, `writing-style` or `design-system`. Case, spaces and underscores don't matter, so `Brand Voice` works. A kind Marmot doesn't have skips the file with a warning |
| `status` | One of the kind's statuses, by value or label: `draft`, `in_review`, `active`, `superseded`, `retired`; for a decision `proposed`, `accepted`, `rejected`, `superseded`, `deprecated`; an incident's `active` is also `Published` |
| `title`, `summary` | Override the heading and first paragraph |
| `owners` | People and teams who keep the entry true, such as `team:Billing` or `alice@example.com` |
| `tags` | A list or a single tag; a leading `#` is dropped |
| `applies_to`, `documents`, `related_to` | Assets the entry governs, explains or relates to: MRNs, or asset names. At most 100 links; match more with a rule in Marmot |
| `review_by`, `effective_from` | Dates written as `YYYY-MM-DD` |
| `supersedes` | The entry this one replaces: its path (with or without `.md`), its `id`, or an MRN. Both must be the same kind |
| `id` | A stable identity that replaces the path in the MRN, so the file can move freely |
| `renamed_from` | Paths the file had before, so a move keeps the same entry |
| `fields` | The kind's details, as an alternative to writing them at the top level |
| `marmot` | `false` leaves the file out |

Any other key, such as a SilverBullet attribute, is left alone.

### Details by kind

| Kind | Details |
| --- | --- |
| `policy` | `audience`, `approver`, `approved_at` (date), `exceptions_contact` |
| `decision` | `decided_at` (date, needed once accepted or rejected), `deciders` (list) |
| `runbook` | `triggers` (list), `escalation_contact` |
| `incident` | `started_at` (date, needed once published), `resolved_at` (date), `severity` (`sev1` to `sev4`), `incident_url`, `follow_ups` (rows of `action`, `owner`, `status`: `open`, `done` or `wont_do`, `url`) |
| `guide` | `audience` |
| `reference` | `url` (needed), `location` (`confluence`, `google-drive`, `notion`, `sharepoint`, `github`, `vendor`, `website` or `other`), `access` |
| `fact` | `question`, `as_of` (date), `sources` (rows of `url`, `label`) |
| `brand-voice` | `traits` (rows of `trait`, `not`), `samples` (rows of `audience`, `text`) |
| `writing-style` | `locale` (`en-GB`, `en-US`, `en-AU`, `en-CA` or `other`), `base_guide`, `terms` (rows of `term`, `guidance`: `preferred`, `avoid` or `caution`, `replacement`, `note`) |
| `design-system` | `sources` (needed; rows of `kind`, `url`, `label`), `version`, `platforms` (list), `themes` (list) |

Links must start with `http://` or `https://`. Text is at most 500 characters, a sample at most 20,000.

### Kind by folder

A file whose frontmatter has no `kind` takes the kind of the first `kind_mapping` rule its path matches, then `default_kind`. Patterns are relative to the folder: `runbooks/**` matches everything under `runbooks/`, `adr/*.md` only the files directly in `adr/`, and `**/README.md` a README at any depth. Files without frontmatter are skipped unless `include_without_frontmatter` is set, and then take their kind the same way.

## Identity, moves and renames

An entry's MRN is built from its kind, the provider, the collection and the file's path without its extension, for example `mrn://asset/runbook/markdown/handbook.runbooks.restart-kafka`. Paths are lower-cased and spaces become hyphens, so two files that differ only in case are one identity; the first by path is kept and the other skipped with a warning.

- **Changing a file's kind** keeps the entry: the plugin tells Marmot the MRN the file would have had under every other kind, and Marmot moves the existing entry, with its id, owners and anything set in Marmot, to the new MRN.
- **Moving or renaming a file** makes a new entry and removes the old one at the end of the run, unless the file says where it was: list its old paths under `renamed_from`, or give it an `id` before the move, and the entry moves with it.
- **Deleting a file** removes its entry at the end of the next run.

## What is never read

- Files in hidden folders, or with hidden names, such as `.git/`, `.obsidian/` or `.github/`.
- Files named like credentials, whatever `include` says: `.env` and `*.env`, `*.sops.*`, `*.pem`, `*.key`, `*.p12`, `*.age`, `*.gpg`, SSH keys, `.netrc`, `.npmrc`, `credentials`, `secrets.*`, Terraform state and variables, and kubeconfigs.
- Files holding SOPS, PGP or age ciphertext.
- Symbolic links, which could point out of the folder, and files that are not UTF-8 text or are larger than `max_file_bytes`.

Credentials with a recognisable shape are replaced with `REDACTED` before anything is parsed, so they are caught in frontmatter too: private keys, cloud and SaaS API keys and tokens (AWS, GitHub, GitLab, Slack, Google, Stripe, OpenAI and Anthropic), age secret keys, JWTs, bearer tokens, passwords in URLs, and values such as `api_key: Zx81kQ0pLm22` whose key names a secret and whose value mixes letters and digits. Prose such as "set the password in the vault" is left alone. The entry's metadata counts what was replaced under `redactions`. Redaction is a safety net, not a scanner: keep secrets out of the folder.

## Tools

Tools never run inside Marmot. They run on a [runner](https://marmotdata.io/docs/Configure/serving-plugins/): a `marmot ingest` process you run yourself, with the credentials, that connects out to Marmot. The runner's pipeline file holds the plugin's config, including `tools`, and its policy file lists which tools it serves and how many people must approve each.

| Tool | Does | Undone by |
| --- | --- | --- |
| `read_entry_source` | Returns up to 64 KiB of the file behind an entry, frontmatter included, with its `revision` (sha256 of the file), its link, whether `propose_edit` may change it and, for Git, its path in the repository. Credentials are shown as `REDACTED`. Reads only files discovery would read | Nothing to undo |
| `propose_edit` | SilverBullet only. Replaces up to three exact passages of an existing file and saves it. Refused if the file changed since the plan, or since `base_revision` when given | `propose_edit` with the passages swapped back, which restores the previous content byte for byte |

`read_entry_source` changes nothing and needs no approval, but the runner's policy must still name it. Files are written by anyone who can edit the folder, so its output is marked untrusted.

Each `propose_edit` edit replaces text that occurs exactly once in the file, as `old_1`/`new_1` up to `old_3`/`new_3`, each side at most 1 KiB. The plan shows the change as a unified diff, with credentials in its context lines redacted. The write itself is conditional: the plugin reads the file again just before writing and sends `If-Match` with the planned revision, so SilverBullet refuses it with `412` if anything changed in between. Older servers that ignore `If-Match` still get the fresh read. The undo is worked out while planning, and an edit that could not be undone within the tool's own limits is refused before it happens. An edit that would add a credential is refused, and so is one to a file outside `tools.paths`. The plugin never creates, renames or deletes a file.

```yaml
silverbullet:
  url: "https://notes.example.com"
  folder: "Knowledge"
tools:
  paths: ["Runbooks/**", "Facts/**"]
  max_file_bytes: 262144
```

An empty `tools.paths` allows no edits at all.

### Files in Git

The plugin never writes to Git, S3 or a local folder: `propose_edit` refuses them. Propose a change to a file in Git through the GitHub plugin's `open_pull_request` instead, so it is reviewed and merged like any other change. Each Git entry's metadata holds `repo_path`, the file's path from the root of the repository, and `read_entry_source` returns it too, ready to use as `path_1`.

### Runner policy

```yaml
approvals:
  trust: marmot
  max_age: 15m
sources:
  silverbullet-notes:
    query: false
    origins: ["task_run:*"]
    tools:
      read_entry_source: {}
      propose_edit:
        approvals: 1
```

The inverse of `propose_edit` is `propose_edit`, so this policy also lets an edit be undone, with the same approval.

## Triggers

The plugin has none. Entries change on the pipeline's schedule.
