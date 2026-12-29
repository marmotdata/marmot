The Datadog plugin catalogues a Datadog organization's Software Catalog, teams, monitors, SLOs, dashboards and notebooks, so the services behind a system and what watches them sit next to it in the catalog. Catalog dependencies become lineage, including the ones Datadog found in traces; a system contains its entities, a team the entities it owns, and each monitor and SLO hangs under the service it watches. An entity's owner and additional owners become its owners, by team name.

Values that change all the time, such as a monitor's state, an SLO's status and error budget and a team's member count, stay out of metadata; the read tools return them. A monitor's notification message is not read during discovery, and notebook cells are never read.

## Before you start

Create an API key and an application key under **Organization Settings** in Datadog. Scope the application key to read access for the Software Catalog, teams, monitors, SLOs, dashboards and notebooks; tools also need access to manage downtimes and to post events. **Connect to Datadog** signs in with OAuth instead, and shows only on a Marmot that offers a Datadog connection.

## Naming

Software Catalog entities are named by kind, namespace and name, as Datadog references them, for example `mrn://asset/service/datadog/default.checkout-api`, so the `service:` tag on a monitor or SLO finds its service. Teams, monitors, SLOs, dashboards and notebooks are named by ID.

## Limits

A `service:` tag naming a service that two namespaces share is ambiguous and links nothing. A dependency is sent only when both ends are in the run, so an entity outside the catalog never becomes a dangling edge, and custom entity kinds are left out. Any read that fails, such as a list the application key may not read, fails the whole run, so a denied read never reads as a removal; turn off the include for anything the key should not read.

Tools never end a downtime a person set: downtimes and events the plugin writes carry a line naming the task run, chat turn or MCP call, and the unmute and cancel tools refuse downtimes without it.
