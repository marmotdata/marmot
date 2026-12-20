The Azure Event Hubs plugin catalogs Event Hubs namespaces and their event hubs, consumer groups and schema registry groups through the Azure Resource Manager REST API. An event hub with Capture turned on PRODUCES the Blob Storage or Data Lake Storage Gen2 container it writes to, and the schemas you name are catalogued with their Avro or JSON fields as columns. Each run reads the resource groups in `resource_groups`, or the whole subscription when that is empty, and a request Azure refuses fails the run, so a partial read never removes what the catalog holds.

With a connection string in place of an Entra identity, the plugin reads a single namespace over AMQP, which is also how it reads the Event Hubs emulator. That path cannot list event hubs, so it reads the ones named in `event_hubs`, with their partitions and creation time only: consumer groups, Capture and schemas need Azure Resource Manager.

## Required permissions

Give the app registration or managed identity the **Reader** role on the namespaces, their resource group or the subscription. Reading schemas needs **Schema Registry Reader** on the namespace, and the partition tool needs **Azure Event Hubs Data Receiver**. A connection string needs a shared access policy with the Listen claim.

## Sign in with Marmot's identity

Choose **Marmot's identity** when adding the source to sign in without a client secret. Add a federated credential to the app registration or user-assigned managed identity; the form shows it with your pipeline's issuer, subject and audience filled in, and Marmot mints a short-lived token for each run.

## Naming

Namespace names are unique across Azure, so the namespace, in lower case, starts every MRN, for example `mrn://asset/event-hub/azure-event-hubs/sales-eh.orders`. Set `zone` when you catalog the emulator next to a real namespace.

Capture lineage names the container the way the Azure Blob Storage plugin does. The edge carries the storage account's Blob endpoint as a hint, so Marmot puts it in the zone of the Azure Blob Storage pipeline that reads that account; map the account in `storage_account_zones` to name the zone outright.

The schema registry API cannot list the schemas in a group, so name each one in `schemas` as `<namespace>/<schema-group>/<schema>`; the plugin reads its latest version. Event hubs are not linked to the Kafka plugin's topics: a Kafka pipeline pointed at the namespace's Kafka endpoint, shown as `kafka_endpoint` on the namespace, catalogs the same event hubs as topics.
