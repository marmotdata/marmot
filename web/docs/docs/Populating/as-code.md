---
title: Manage Marmot as code
description: Declare pipelines, teams, glossary terms, data products and service accounts in Terraform or Pulumi, review every change in a pull request and apply it from CI.
---

import { Steps, Step } from '@site/src/components/Steps';

# Manage Marmot as code

Keep the decisions people make about your catalog in a repository: which pipelines run, who owns what, what terms mean and which machines can call Marmot. Every change is then a pull request that someone reviews, CI shows the plan and merging applies it. This guide uses the [Terraform provider](Terraform.md); [Pulumi](Pulumi.md) uses the same provider and the same workflow.

## Before you start

- Marmot is served over HTTPS at an address your CI can reach, such as `https://marmot.example.com`.
- You can create a service account under **Settings → Service accounts** (`service_accounts:manage`) and a role under **Settings → Roles** (`roles:manage`).
- You have a Terraform state backend with access control, such as a cloud storage bucket, because state holds API keys and pipeline credentials.

## How it works

The provider talks to Marmot's API with an API key, so CI runs Terraform as a service account. The configuration becomes the source of truth for what it declares: a change made in the UI to a declared resource shows up as a diff on the next plan.

## What to declare

The provider manages these resources on open source Marmot:

| What | Resources |
| --- | --- |
| Pipelines | `marmot_pipeline` |
| Ownership | `marmot_team`, `marmot_user` |
| Glossary | `marmot_glossary_term` |
| Data products | `marmot_data_product`, `marmot_data_product_asset`, `marmot_data_product_rule` |
| Assets and lineage the plugins can't see | `marmot_asset`, `marmot_lineage`, `marmot_zone_binding` |
| Machine access | `marmot_service_account`, `marmot_service_account_api_key` |

The access resources (`*_iam_member`, `*_iam_binding` and `*_iam_policy`) and secret stores work only on Marmot Cloud. Roles aren't a provider resource, so create them in the UI and refer to them by ID. [Terraform](Terraform.md) has an example of each resource.

<Steps>
<Step title="Lay out the repository">

Split the configuration by what changes together, and keep each kind of decision in one file so a reviewer knows where to look:

```text
catalog/
  main.tf               provider and backend
  teams.tf              marmot_team, marmot_user
  glossary.tf           marmot_glossary_term
  service_accounts.tf   marmot_service_account
  products/
    revenue.tf          a data product, its assets and rules
  pipelines/
    warehouse.tf        marmot_pipeline
```

`main.tf` names the provider and the backend, and leaves the host and the key to the environment:

```hcl
terraform {
  required_version = ">= 1.11"

  required_providers {
    marmot = {
      source = "marmotdata/marmot"
    }
  }

  backend "gcs" {
    bucket = "warehouse-terraform-state"
    prefix = "catalog"
  }
}

provider "marmot" {}
```

Terraform 1.11 or later supports the ephemeral resources and write-only arguments that keep secrets out of state. Use whichever backend your other infrastructure uses.

</Step>
<Step title="Create a service account for CI">

CI has no `marmot login` session, so it needs a service account of its own. Give it a role with only what the repository manages, rather than `admin`:

| The repository declares | The role needs |
| --- | --- |
| Pipelines | `ingestion:manage` |
| Assets, lineage and data products | `assets:manage` |
| Glossary terms | `glossary:manage` |
| Teams | `teams:manage` |
| Users | `users:manage` |
| Service accounts and their keys | `service_accounts:manage` |

1. Under **Settings → Roles**, select **Create role** and give it the permissions from the table.
2. Under **Settings → Service accounts**, select **Create service account**, name it `catalog-terraform` and give it the role.
3. Open the account and create an API key with an expiry.

Or from the CLI:

```bash
marmot service-accounts create --name catalog-terraform \
  --description "Applies the catalog repository. Owned by Data Platform." \
  --roles <role-id>

marmot service-accounts apikeys create \
  --service-account <service-account-id> --name ci --expires-in-days 90
```

`<role-id>` is the ID of the role you created, and `<service-account-id>` is the ID the first command prints. Save the key in your CI's secret store as `MARMOT_API_KEY`; Marmot shows it only once. [Users, roles and access](../Configure/access-control.md#service-accounts) has more on service accounts.

</Step>
<Step title="Plan on pull requests and apply on merge">

This GitHub Actions workflow shows the plan on every pull request and applies it when the change reaches `main`. The provider reads `MARMOT_HOST` and `MARMOT_API_KEY` from the environment:

```yaml
name: catalog

on:
  pull_request:
  push:
    branches: [main]

permissions:
  contents: read

concurrency:
  group: catalog-terraform

jobs:
  terraform:
    runs-on: ubuntu-latest
    defaults:
      run:
        working-directory: catalog
    env:
      MARMOT_HOST: https://marmot.example.com
      MARMOT_API_KEY: ${{ secrets.MARMOT_API_KEY }}
    steps:
      - uses: actions/checkout@v4
      - uses: hashicorp/setup-terraform@v3
      - run: terraform init -input=false
      - if: github.event_name == 'pull_request'
        run: terraform plan -input=false
      - if: github.event_name == 'push'
        run: terraform apply -input=false -auto-approve
```

The `concurrency` group stops two applies from running at once. Add the credentials your state backend needs to the same job. Protect `main` so a change lands only after review, as merging is what applies it.

Pass pipeline credentials the same way, as variables set from CI secrets, so they never appear in the repository:

```hcl
variable "warehouse_db_password" {
  type      = string
  sensitive = true
}
```

Set it in the workflow's `env` as `TF_VAR_warehouse_db_password`. With Pulumi, run `pulumi preview` on pull requests and `pulumi up` on merge.

</Step>
<Step title="Import what people already made">

Teams, glossary terms, pipelines and data products made in the UI can move into the repository without being recreated. Write the resource, then import it by ID with an `import` block:

```hcl
import {
  to = marmot_team.analytics
  id = "<team-id>"
}

resource "marmot_team" "analytics" {
  name        = "analytics"
  description = "Owns the reporting datasets"
}
```

The CLI lists IDs with `marmot teams list`, `marmot glossary list`, `marmot users list`, `marmot service-accounts list` and `marmot assets list`. Run a plan and change the configuration until the plan is empty, then merge.

Some resources need more than an ID:

- A data product rule is imported as `<data-product-id>/<rule-id>`.
- A zone binding is imported as `<provider>/<host>`, such as `postgresql/pg-eu:5432`.
- The API never returns a pipeline's credential or a user's password, so set them from variables after the import.

</Step>
</Steps>

## Check that it worked

Open a pull request that changes one resource, such as a team's description. The workflow's plan shows only that change. After you merge it, the apply succeeds and **Settings → Teams** shows the new description. The next plan on `main` is empty.

## What to leave out

Declare decisions, and leave discovery and daily editing to the places built for them:

- **What plugins discover.** Schemas, columns and the lineage a plugin finds come from the source on every run. Declaring them would only go stale.
- **What people edit in the UI.** Asset documentation, descriptions and tags that people refine as they use the catalog belong in the UI. If you declare a resource, every edit in the UI to it shows up as drift and the next apply reverts it.
- **One-off changes.** Merging two assets or rerunning a pipeline is an action, not a state to keep.

## Troubleshooting

| What you see | What to do |
| --- | --- |
| `Unable to Configure Marmot Client` | `MARMOT_HOST` or `MARMOT_API_KEY` isn't set in the job's environment |
| `403` on apply, naming a permission | Add that permission to the service account's role |
| Every plan shows changes someone made in the UI | Move that field out of the configuration, or make the change in the repository |

## Next steps

- [Terraform](Terraform.md): provider configuration and an example of every resource.
- [Pipelines](Pipelines.md): schedules, runs and credentials.
- [Users, roles and access](../Configure/access-control.md): what each permission allows.
