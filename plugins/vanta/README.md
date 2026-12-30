The Vanta plugin catalogues your Vanta compliance program as governance context: the frameworks in your program, such as SOC 2 or ISO 27001, their controls, the automated tests that check those controls, your policies, your vendors and the integrations Vanta reads from. Each framework contains its controls, each test references the controls it is mapped to and depends on the integrations it reads, and a vendor contains its engagements. A framework's progress is recorded as statistics, a control's implementation notes and a test's failure and remediation text become documentation, and a policy links to its approved version in Vanta.

## Before you start

Create a Manage Vanta application: in Vanta, open **Settings**, then **Developer Console**, choose **Create** and pick **Manage Vanta** as the application type. Only Vanta admins can create one. Generate a client secret and give the plugin the client ID and secret. The plugin asks for the read-only scope `vanta-api.all:read` and nothing else.

Vanta Gov (FedRAMP) customers turn on `gov` so the plugin signs in at `api.vanta-gov.com`. Customers in the EU and Australia use the default, as Vanta serves every other region from `api.vanta.com`.

## People data

The plugin keeps only the display name of each control's and test's owner, and you can turn that off. Email addresses are never read. The plugin never calls Vanta's people, personnel, user, group, monitored computer, background check, vulnerability or document upload endpoints, so personnel records, device owners and evidence files stay out of the catalog. Vendors are read without their account managers, owners, contracts, sign-in details, notes or custom fields.

## Who may see the texts

Vanta's API does not say who may see a control or a test, and the application reads the whole program. Everyone who can view assets in Marmot sees what the plugin catalogues. Implementation details and remediation texts are stored, but search and assistants do not read them, and the asset's `text_closed_reason` says what opens them. If everyone may see all of them, turn on `include_limited`.

## Limits

Vanta allows 50 calls a minute, and linking tests to controls asks once for each control, so a large program takes several minutes; turn off `link_tests` to skip it. Vanta keeps one active token per application, and signing in again revokes the last one. Give the `test_failed` trigger its own application if it runs while a pipeline does. Any failed read fails the whole run, so a denied read never wipes metadata or reads as a removal.
