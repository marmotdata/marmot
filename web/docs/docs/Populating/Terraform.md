---
sidebar_position: 4
toc_max_heading_level: 4
---

The Marmot Terraform provider manages Marmot as code: assets, lineage, glossary terms, data products and pipelines, declared next to the infrastructure they describe.

## Getting started

### Provider configuration

To use the Marmot Terraform provider, add it to your Terraform configuration:

```hcl
terraform {
  required_providers {
    marmot = {
      source = "marmotdata/marmot"
    }
  }
}

provider "marmot" {
  host    = "http://localhost:8080" # or the MARMOT_HOST environment variable
  api_key = var.marmot_api_key      # or the MARMOT_API_KEY environment variable
}
```

### Authentication

The provider authenticates with a Marmot API key, set through the `api_key`
attribute or the `MARMOT_API_KEY` environment variable. A bearer `token` (or `MARMOT_TOKEN`) is also
supported, and when no credential is provided the provider falls back to the Marmot
CLI credentials from `marmot login`.

To keep the secret entirely out of state, inject it using a Terraform [ephemeral resource](https://developer.hashicorp.com/terraform/language/resources/ephemeral) (Terraform >= 1.10). 

For example, with Google Secret Manager:

```hcl
ephemeral "google_secret_manager_secret_version" "marmot_api_key" {
  secret  = "marmot-api-key"
  version = "latest"
}

provider "marmot" {
  host    = "https://your-marmot-host.com"
  api_key = ephemeral.google_secret_manager_secret_version.marmot_api_key.secret_data
}
```

The same pattern works with any provider that exposes secrets as an ephemeral resource, such as AWS Secrets Manager or HashiCorp Vault.

## Resources

The Marmot provider offers these primary resources:

### Assets

Register the datasets, services and other resources in your platform as assets:

```hcl
resource "marmot_asset" "customer_orders" {
  name     = "customer-orders"
  type     = "Database"
  services = ["PostgreSQL"]
  tags     = ["orders", "customer", "customer-orders"]
}
```

Reference a resource's own attributes instead of hardcoding names and IDs. The asset updates in the same `terraform apply` as the resource it describes, so its metadata never drifts from what's actually deployed.

#### Google Cloud

Register a BigQuery table alongside its definition:

```hcl
resource "google_bigquery_dataset" "analytics" {
  dataset_id = "analytics"
  location   = "US"
}

resource "google_bigquery_table" "orders" {
  dataset_id = google_bigquery_dataset.analytics.dataset_id
  table_id   = "orders"
}

resource "marmot_asset" "orders" {
  name     = google_bigquery_table.orders.table_id
  type     = "Table"
  services = ["BigQuery"]
  tags     = ["orders", "analytics"]

  metadata = {
    project  = google_bigquery_table.orders.project
    dataset  = google_bigquery_dataset.analytics.dataset_id
    location = google_bigquery_dataset.analytics.location
  }
}
```

#### AWS

Register a DynamoDB table the same way:

```hcl
resource "aws_dynamodb_table" "orders" {
  name         = "orders"
  billing_mode = "PAY_PER_REQUEST"
  hash_key     = "order_id"

  attribute {
    name = "order_id"
    type = "S"
  }
}

resource "marmot_asset" "orders" {
  name     = aws_dynamodb_table.orders.name
  type     = "Table"
  services = ["DynamoDB"]
  tags     = ["orders", "analytics"]

  metadata = {
    arn          = aws_dynamodb_table.orders.arn
    hash_key     = aws_dynamodb_table.orders.hash_key
    billing_mode = aws_dynamodb_table.orders.billing_mode
  }
}
```

#### Azure

Register an Azure Table Storage table the same way:

```hcl
resource "azurerm_storage_account" "analytics" {
  name                     = "analyticsdata"
  resource_group_name      = "analytics"
  location                 = "East US"
  account_tier             = "Standard"
  account_replication_type = "LRS"
}

resource "azurerm_storage_table" "orders" {
  name                 = "orders"
  storage_account_name = azurerm_storage_account.analytics.name
}

resource "marmot_asset" "orders" {
  name     = azurerm_storage_table.orders.name
  type     = "Table"
  services = ["Azure Table Storage"]
  tags     = ["orders", "analytics"]

  metadata = {
    storage_account = azurerm_storage_account.analytics.name
    location        = azurerm_storage_account.analytics.location
  }
}
```

#### Choose the asset's MRN

Marmot builds each asset's [MRN](../MRNs/index.md) from `type`, the first of `services`, `zone` and `name`. Set `zone` to keep apart two systems of the same technology, or set `mrn` to give the asset the identity a plugin would, so the two describe one asset:

```hcl
resource "marmot_asset" "orders_eu" {
  name     = "orders"
  type     = "Table"
  services = ["PostgreSQL"]
  mrn      = "mrn://asset/table/postgresql@prod-eu/analytics.public.orders"
}
```

`mrn` accepts the kinded form or the older form without a kind, and switching between the two isn't a change. If an asset already has the MRN, the apply fails with that asset's ID and MRN. Import it with `terraform import marmot_asset.orders_eu <asset-id>`, or set `mrn` or `zone` to create a separate asset.

See the [`marmot_asset` documentation](https://registry.terraform.io/providers/marmotdata/marmot/latest/docs/resources/asset) for all available configuration options.

### Lineage

Describe how data flows between assets to build a lineage graph:

```hcl
resource "marmot_asset" "order_processor" {
  name     = "order-processor"
  type     = "Service"
  services = ["Kubernetes"]
}

resource "marmot_lineage" "orders_to_processor" {
  source = marmot_asset.customer_orders.mrn
  target = marmot_asset.order_processor.mrn
}
```

`source` and `target` also take an MRN written as a string, such as `mrn://asset/table/postgresql/analytics.public.orders`. An MRN in the older form without a kind names the same asset, so it doesn't show as a diff.

See the [`marmot_lineage` documentation](https://registry.terraform.io/providers/marmotdata/marmot/latest/docs/resources/lineage) for all available configuration options.

### Zone bindings

Pin the host a provider is reached at to a [zone](../MRNs/zones.md#pin-a-binding), so lineage from a Kafka Connect sink or an OpenLineage event that only names the host lands on that zone's assets:

```hcl
resource "marmot_zone_binding" "orders_eu" {
  provider_name = "postgresql"
  host          = "pg-eu:5432"
  zone          = "prod-eu"
}
```

Import an existing binding with `terraform import marmot_zone_binding.orders_eu postgresql/pg-eu:5432`. See the [`marmot_zone_binding` documentation](https://registry.terraform.io/providers/marmotdata/marmot/latest/docs/resources/zone_binding).

### Glossary terms

Define shared business terminology and organize it hierarchically:

```hcl
resource "marmot_glossary_term" "active_customer" {
  name       = "Active Customer"
  definition = "A customer with at least one order in the last 90 days."
  metadata = {
    domain = "sales"
  }
}
```

See the [`marmot_glossary_term` documentation](https://registry.terraform.io/providers/marmotdata/marmot/latest/docs/resources/glossary_term) for all available configuration options.

### Teams

Manage the teams that own catalog entities:

```hcl
resource "marmot_team" "analytics" {
  name        = "analytics"
  description = "Owns the reporting datasets"
}
```

See the [`marmot_team` documentation](https://registry.terraform.io/providers/marmotdata/marmot/latest/docs/resources/team) for all available configuration options.

### Users

Manage user accounts. The password is set through the write-only `password_wo` attribute (Terraform >= 1.11), so it never lands in state:

```hcl
ephemeral "random_password" "alice" {
  length = 24
}

resource "marmot_user" "alice" {
  name                = "Alice Nguyen"
  username            = "alice"
  password_wo         = ephemeral.random_password.alice.result
  password_wo_version = "1"
  role_names          = ["admin"]
}
```

Change `password_wo_version` to push a new password on a later apply.

See the [`marmot_user` documentation](https://registry.terraform.io/providers/marmotdata/marmot/latest/docs/resources/user) for all available configuration options.

### Data products

Group related assets into a data product. Teams and users own it through `owner_team_ids` and `owner_user_ids`:

```hcl
resource "marmot_data_product" "orders" {
  name        = "orders"
  description = "Order events and the tables derived from them"
  tags        = ["orders"]

  owner_team_ids = [marmot_team.analytics.id]
}
```

Assets join a data product directly with `marmot_data_product_asset`:

```hcl
resource "marmot_data_product_asset" "orders_customer" {
  data_product_id = marmot_data_product.orders.id
  asset_id        = marmot_asset.customer_orders.id
}
```

Or dynamically with `marmot_data_product_rule`, which matches assets by a search query or a metadata pattern:

```hcl
resource "marmot_data_product_rule" "order_datasets" {
  data_product_id = marmot_data_product.orders.id

  name             = "order-datasets"
  type             = "query"
  query_expression = "tag:orders"
}
```

See the [`marmot_data_product`](https://registry.terraform.io/providers/marmotdata/marmot/latest/docs/resources/data_product), [`marmot_data_product_asset`](https://registry.terraform.io/providers/marmotdata/marmot/latest/docs/resources/data_product_asset), and [`marmot_data_product_rule`](https://registry.terraform.io/providers/marmotdata/marmot/latest/docs/resources/data_product_rule) documentation for all available configuration options.

### Pipelines

A pipeline is a plugin pointed at a source on a schedule. Declaring it in Terraform keeps it next to the infrastructure it catalogs:

```hcl
resource "marmot_pipeline" "orders" {
  name      = "orders"
  plugin_id = "postgresql"

  config = jsonencode({
    host     = "db.internal"
    user     = "marmot_reader"
    password = var.marketplace_db_password
  })

  cron_expression = "0 * * * *"
}
```

[Pipelines](Pipelines.md) covers schedules, runs and credentials. On Marmot Cloud a pipeline authenticates to Google Cloud, AWS or Azure as itself, or reads the credential from your secret manager at run time; see [pipelines on Marmot Cloud](../Cloud/pipelines.md).

### Service accounts and access

Machine principals, their API keys and per-resource access grants are all resources too, so an agent's reach into the catalog is a diff in a pull request rather than a setting somebody changed in the UI:

```hcl
resource "marmot_service_account" "copilot" {
  name        = "catalog-copilot"
  description = "Answers questions in #data-help. Owned by the platform team."
}

resource "marmot_asset_iam_member" "copilot_reads_orders" {
  asset_id = marmot_asset.orders.id
  role     = "asset.viewer"
  member   = "serviceAccount:${marmot_service_account.copilot.id}"
}
```

The `*_iam_member`, `*_iam_binding` and `*_iam_policy` resources only work on Marmot Cloud. [Access control](../Cloud/access-control.md) explains the model, and [Grant and check access](../Cloud/grant-access.md) shows the Terraform resources for each scope.

## Learn more

Every resource is documented on the Terraform Registry, along with guides for the paths worth following:

- [Getting started](https://registry.terraform.io/providers/marmotdata/marmot/latest/docs/guides/getting-started): provider setup, first resources, and what belongs in Terraform rather than in a pipeline
- [Access control](https://registry.terraform.io/providers/marmotdata/marmot/latest/docs/guides/access-control): the IAM model, and when to use a member, a binding or a policy
- [Keyless pipelines](https://registry.terraform.io/providers/marmotdata/marmot/latest/docs/guides/keyless-pipelines): pipelines that authenticate to Google Cloud, AWS or Azure as themselves
- [Secret stores](https://registry.terraform.io/providers/marmotdata/marmot/latest/docs/guides/secret-stores): sources that need a password, read from your vault at run time
- [Service accounts and CI](https://registry.terraform.io/providers/marmotdata/marmot/latest/docs/guides/service-accounts): running this configuration from CI without leaking a key

- Full documentation for [the Marmot provider on the Terraform Registry](https://registry.terraform.io/providers/marmotdata/marmot/latest/docs)
- A [full example](https://github.com/marmotdata/terraform-provider-marmot/tree/main/examples/full) in the provider repository
