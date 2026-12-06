The Azure Blob Storage plugin catalogues the containers in a storage account, with their public access level, lease state, custom metadata and, if you turn it on, a count of the blobs in each. It signs in with a connection string, an account key, or Marmot's identity.

## Required permissions

Assign the built-in **Storage Blob Data Reader** role on the storage account, or a custom role with:

- `Microsoft.Storage/storageAccounts/blobServices/containers/read`
- `Microsoft.Storage/storageAccounts/blobServices/containers/blobs/read` (only needed to count blobs)

## Sign in with Marmot's identity

Instead of an account key, the pipeline can sign in as an app registration or user-assigned managed identity. Add a federated identity credential to it with your Marmot instance as issuer, the pipeline's subject, `pipeline:<name>`, and audience `api://AzureADTokenExchange`, then grant it Storage Blob Data Reader on the account. The Connect step shows these steps with your pipeline's values filled in.

## Limits

Counting blobs lists every blob in each container, which can be slow on large containers.
