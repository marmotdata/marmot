The Azure Blob Storage plugin discovers containers from Azure Storage accounts. It captures container metadata including access levels, lease status, and custom metadata.

## Connection Examples

<Collapsible title="Connection String" icon="logos:microsoft-azure">

```yaml
connection_string: "${AZURE_STORAGE_CONNECTION_STRING}"
include_metadata: true
tags:
  - "azure"
  - "storage"
```

</Collapsible>

<Collapsible title="Account Name and Key" icon="mdi:key">

```yaml
account_name: "mystorageaccount"
account_key: "${AZURE_STORAGE_ACCOUNT_KEY}"
include_metadata: true
include_blob_count: false
filter:
  include:
    - "^data-.*"
  exclude:
    - ".*-temp$"
tags:
  - "azure"
```

</Collapsible>

## Required Permissions

The following Azure RBAC role is recommended:

- **Storage Blob Data Reader** - Read access to containers and blobs

Or use a custom role with these permissions:

- `Microsoft.Storage/storageAccounts/blobServices/containers/read`
- `Microsoft.Storage/storageAccounts/blobServices/containers/blobs/read`

## Keyless authentication

Wherever the Marmot server has a workload identity issuer, the pipeline can sign in with Marmot's identity instead of an account key. Choose **Marmot's identity** when adding the source: the form shows the issuer, subject and audience to trust, and the setup steps with them filled in. Add a federated identity credential to an app registration or user-assigned managed identity with your Marmot instance as issuer, the pipeline's subject, `pipeline:<name>` as reported by the pipeline API, and audience `api://AzureADTokenExchange`; grant that identity Storage Blob Data Reader on the account; set `account_name`, `tenant_id` and `client_id`. No key exists anywhere; Marmot mints a short-lived token for each run.
