The Google Analytics plugin catalogues Google Analytics 4 accounts and properties through the Analytics Admin API. Each property comes with its data streams, key events and audiences, and its custom dimensions and custom metrics make up its schema. Each account contains its properties, and each property contains its streams, key events and audiences. When a property exports to BigQuery, the plugin draws lineage from the property to the export dataset, so the dataset Marmot's BigQuery plugin catalogues shows where its data comes from. Linked Firebase projects and Google Ads accounts are recorded on the property.

## Before you start

1. Enable the Google Analytics Admin API in the Google Cloud project that holds the service account.
2. In Google Analytics, open **Admin > Account access management** for each account to catalogue and add the service account's email address with the **Viewer** role. Viewer on an account covers its properties.
3. Give the pipeline the service account's key, or leave the key out to use Application Default Credentials. The plugin asks only for the `analytics.readonly` scope.

To sign in without a key on Marmot Cloud or Enterprise, set up workload identity federation and set the service account to impersonate. Google Analytics grants access only to email addresses, so give the federated principal `roles/iam.serviceAccountTokenCreator` on a service account that has Viewer in Google Analytics.

## Naming

Google Analytics exports a property to a dataset called `analytics_` followed by the property ID, in the Google Cloud project the BigQuery link names. The link gives that project by number, while the BigQuery plugin names datasets by project ID. Add each export project to the pipeline's BigQuery project IDs as number and ID, for example `987654321012: analytics-exports`. You can find the number on the project's dashboard in the Google Cloud console. If the BigQuery pipeline has a zone, set the same zone as the BigQuery zone. A link to a project that is not listed still appears on the property but draws no lineage.

## Limits

Audiences and BigQuery links come from the Admin API's v1alpha version, the only one that has them. If Google changes or withdraws them there, turn those options off to keep the rest of the pipeline running.

The plugin never runs reports and never reads users, user access or the people who created a link. It does not read Measurement Protocol secrets, and it does not request an audience's filter conditions, which can hold the values they match.
