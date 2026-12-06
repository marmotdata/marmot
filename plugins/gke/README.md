The GKE plugin runs the Kubernetes plugin's discovery against Google Kubernetes Engine clusters, signing in with Google Cloud IAM instead of a stored token, so the assets and lineage it produces are the same. You name the project, location and cluster; it looks up the endpoint and CA certificate itself.

## Required permissions

The identity Marmot uses needs two grants:

1. A Google Cloud IAM role that lets it reach the cluster, such as `roles/container.viewer`, which includes the `container.clusters.get` the plugin uses to find the cluster.
2. A read-only Kubernetes RBAC role bound to that identity:

```yaml
apiVersion: rbac.authorization.k8s.io/v1
kind: ClusterRole
metadata:
  name: marmot-discovery
rules:
  - apiGroups: [""]
    resources: ["namespaces", "services", "pods"]
    verbs: ["get", "list"]
  - apiGroups: ["apps"]
    resources: ["deployments", "statefulsets", "replicasets"]
    verbs: ["get", "list"]
  - apiGroups: ["batch"]
    resources: ["cronjobs", "jobs"]
    verbs: ["get", "list"]
```

Credentials come from Application Default Credentials (Workload Identity, a GCE or Cloud Run service account, or `GOOGLE_APPLICATION_CREDENTIALS`) unless you set a service account key.

## Sign in with Marmot's identity

Choose **Marmot's identity** when adding the source to sign in without a service account key. Create a Workload Identity Federation provider that trusts your Marmot instance, then grant the IAM role above to the pipeline's principal, or let it impersonate a service account that holds it, and bind that identity to the RBAC role. The form shows the steps with your pipeline's values filled in, and Marmot mints a short-lived token for each run.
