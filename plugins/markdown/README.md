The Markdown plugin turns each Markdown file in a folder into a [knowledge entry](https://marmotdata.io/docs/knowledge) of its kind (policy, decision, runbook, incident, guide, reference, fact, brand voice, writing style or design system), with the title, summary, tags, owners, status, details and asset links its frontmatter declares and the body as its write-up. The folder can be local, a single file such as `AGENTS.md`, a folder in a Git repository or an S3 prefix. Files stay the source of truth: each run updates changed entries and removes those whose files are gone. When a file is there but can't be read, its entry stays and the run says which file it was. Until that file can be read or is listed under `exclude`, Marmot also keeps the entries of deleted files. The plugin never writes to a file; propose a change to a file in Git with the GitHub plugin's `open_pull_request`, using the path in the entry's `repo_path` metadata.

Marmot's plugin interface does not yet carry a knowledge entry's status, details, owners, asset links, dates or write-up. Until it does, the plugin validates them as Marmot would and records them in the entry's metadata (owners under `owners`, the rest under `knowledge`), and sends the write-up as documentation. A value Marmot would refuse is left out and listed under `knowledge.problems` and in the run's log; the rest of the entry is still catalogued.

## Required access

- **Local folder:** read access for whoever runs the plugin.
- **Git:** a URL the runner can clone. For a private repository, a [fine-grained personal access token](https://docs.github.com/en/authentication/keeping-your-account-and-data-secure/managing-your-personal-access-tokens) with Contents: read, or an SSH key.
- **S3:** `s3:GetObject` and `s3:ListBucket` on the prefix. End the prefix with a slash, as without one the path names a single file. When the configuration has `s3_source`, set `source_type: s3` as well:

  ```yaml
  path: "s3://acme-handbook/docs/"
  source_type: s3
  s3_source:
    credentials:
      id: "AKIA..."
      secret: "..."
      region: "eu-west-1"
  ```

## Frontmatter

Frontmatter is YAML between a first line of `---` and the next `---`, the form Obsidian, Hugo and Jekyll share:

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
review_by: 2027-04-01
decided_at: 2026-04-02
deciders: [Billing, Data platform]
supersedes: adr/0001-count-mrr-from-subscriptions.md
---
```

- `kind` sets the entry's kind; without it the first matching `kind_mapping` rule or `default_kind` decides, and a file with none is skipped. Files without frontmatter are skipped unless `include_without_frontmatter` is set.
- `title` and `summary` default to the first level-one heading and the first paragraph.
- `status` is one of the kind's statuses, and defaults to `accepted` for a decision and `active` otherwise.
- `applies_to`, `documents` and `related_to` link to assets by MRN or name, at most 100.
- `review_by` and `effective_from` are `YYYY-MM-DD` dates; `supersedes` names the entry this one replaces.
- `id` gives the entry a stable identity so the file can move, and `renamed_from` lists its old paths. Otherwise moving a file makes a new entry.
- `marmot: false` leaves the file out.
- The kind's details go at the top level or under `fields`:

| Kind | Details |
| --- | --- |
| `policy` | `audience`, `approver`, `approved_at`, `exceptions_contact` |
| `decision` | `decided_at` (needed once accepted or rejected), `deciders` |
| `runbook` | `triggers`, `escalation_contact` |
| `incident` | `started_at` (needed once published), `resolved_at`, `severity` (`sev1` to `sev4`), `incident_url`, `follow_ups` |
| `guide` | `audience` |
| `reference` | `url` (needed), `location`, `access` |
| `fact` | `question`, `as_of`, `sources` |
| `brand-voice` | `traits`, `samples` |
| `writing-style` | `locale`, `base_guide`, `terms` |
| `design-system` | `sources` (needed), `version`, `platforms`, `themes` |

## What is never read

Hidden files and folders (such as `.git/` or `.obsidian/`), files named like credentials (`.env`, `*.pem`, `*.key`, SSH keys, Terraform state, kubeconfigs and similar) whatever `include` says, encrypted files (SOPS, PGP, age), symbolic links, and files that are not UTF-8 or are larger than `max_file_bytes`. Credentials with a recognisable shape are replaced with `REDACTED` before parsing, and the entry's metadata counts them under `redactions`. Redaction is a safety net, not a scanner: keep secrets out of the folder.
