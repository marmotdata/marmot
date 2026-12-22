The Azure Service Bus plugin catalogs Service Bus namespaces and their queues, topics and subscriptions through the Azure Resource Manager REST API, with each subscription's rules. A topic FEEDS each of its subscriptions, a queue or subscription that auto-forwards FEEDS the queue or topic it forwards to, and dead-letter forwarding is drawn as a DLQ edge to its destination. Each run reads the resource groups in `resource_groups`, or the whole subscription when that is empty, and a request Azure refuses fails the run, so a partial read never removes what the catalog holds.

With a connection string in place of an Entra identity, the plugin reads a single namespace through its own management endpoint, which is also how it reads the Service Bus emulator. For the emulator, put its management port in the endpoint, for example `Endpoint=sb://localhost:5300;...;UseDevelopmentEmulator=true`. The emulator reports no dead-letter counts, so the dead-letter trigger has nothing to watch there.

## Required permissions

Give the app registration or managed identity the **Reader** role on the namespaces, their resource group or the subscription. Disabling and enabling queues and subscriptions also needs write access to them, such as **Contributor** on the namespace, and each one must be listed under **Queues and subscriptions** in the pipeline's **Tools** settings (`tools.entities`). A connection string needs a shared access policy with the Manage claim, which the management endpoint asks for even to read.

## Sign in with Marmot's identity

Choose **Marmot's identity** when adding the source to sign in without a client secret. Add a federated credential to the app registration or user-assigned managed identity; the form shows it with your pipeline's issuer, subject and audience filled in, and Marmot mints a short-lived token for each run.

## Naming

Namespace names are unique across Azure, so the namespace, in lower case, starts every MRN, and a subscription is named under its topic, for example `mrn://asset/subscription/azure-service-bus/sales-sb.orders.billing`. Set `zone` when you catalog the emulator next to a real namespace.

Forwarding stays inside a namespace, so every edge joins two assets of the same pipeline. A forward destination the namespace no longer holds is kept in the entity's metadata and drawn as no edge.
