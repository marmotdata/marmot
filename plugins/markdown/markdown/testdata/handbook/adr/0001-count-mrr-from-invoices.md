---
kind: Decision
status: Accepted
id: mrr-from-invoices
title: Count MRR from paid invoices
summary: MRR is counted from paid recurring invoice lines.
fields:
  decided_at: 2026-04-02
  deciders: [Billing, Data platform]
supersedes: adr/0000-count-mrr-from-subscriptions.md
documents: mrn://asset/table/bigquery/analytics.marts.fct_mrr
renamed_from: [decisions/mrr.md]
effective_from: "2026-05-01"
---
## Context

Subscriptions overstated revenue.
