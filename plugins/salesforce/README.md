The Salesforce plugin catalogues a Salesforce org's data model: its custom objects and a standard set (Account, Contact, Lead, Opportunity, Case and others) as tables, with their fields as columns. Lookup and master-detail fields become lineage from the object pointed to, so you can see what depends on Account before changing it. It can also catalogue published Knowledge articles as documents, and reports and dashboards with lineage from the objects each report type reads.

Discovery reads object and field definitions, the title, summary and body of published Knowledge articles when asked to, and report and dashboard definitions. It reads no customer records, and of the people in the org it keeps only the display name of each article's owner. Data queries, previews and tools read records when someone runs them, limited to what the signed-in user may see. The Case watcher reads the subject, priority, status and queue of matching Cases, never the customer's contact details or the Case description.

## Before you start

Create a connected app, or an external client app, in **Setup > App Manager** with OAuth enabled and the `api` scope.

- **JWT bearer**: tick **Use digital signatures** and upload the certificate of the key you give the plugin. Under **Manage > Policies**, set **Permitted Users** to admin-approved users and add a profile or permission set that includes the integration user.
- **Client credentials**: tick **Enable Client Credentials Flow** and set a **Run As** user under **Manage > Policies**. Set `login_url` to the org's My Domain address.

The integration user needs **API Enabled** and **View Setup and Configuration**, with read access to the objects to catalogue. Knowledge articles need **Knowledge User**, and reports and dashboards need access to their folders. Field-level security decides which fields the plugin sees. Everyone who can view assets in Marmot sees what the plugin catalogues, and it does not look at who may see a report or dashboard, so use an account that sees only what everyone may.

On a Marmot with a Salesforce connection, select **Connect to Salesforce** instead and sign in to the org.

## Who may see the texts

An article that is visible in the public knowledge base is for everyone, so search and assistants read its text. Salesforce does not say who may see any other article, as sharing rules and data categories decide that. Those are catalogued too, but search and assistants do not read their texts, and the article's `text_closed_reason` says what opens them. An asset with a closed text gets no description made from it. Use an account that sees only what everyone may, then turn on `include_limited`. If field-level security hides **Visible In Public Knowledge Base** from the user, no article counts as public. The body comes from the field in `knowledge_body_field`, or the first custom rich text field, so if that one is for internal notes, name another.

## Naming

An object is named by its API name, such as `mrn://asset/table/salesforce@acme/invoice__c`, and Knowledge articles, reports and dashboards by their IDs. Set `zone` to tell orgs apart, such as production and a sandbox. Queries are SOQL; a query that locks records or updates view statistics (`FOR UPDATE`, `FOR VIEW`, `FOR REFERENCE`, `UPDATE TRACKING`, `UPDATE VIEWSTAT`) is refused.

A report is linked to its objects only for standard report types named after one object and for custom object report types; a custom report type's objects are not linked.
