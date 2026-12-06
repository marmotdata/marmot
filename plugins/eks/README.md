The EKS plugin runs the Kubernetes plugin's discovery against Amazon EKS clusters, signing in with AWS IAM instead of a stored token, so the assets and lineage it produces are the same. You give it the cluster name and region; it looks up the endpoint and CA certificate itself.

## Required permissions

The IAM identity Marmot uses needs `eks:DescribeCluster`, and an [EKS access entry](https://docs.aws.amazon.com/eks/latest/userguide/access-entries.html) on the cluster (or a mapping in the older `aws-auth` ConfigMap) that maps it to a Kubernetes group bound to a read-only role:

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

Credentials come from the standard AWS chain (IRSA, EKS Pod Identity, an instance profile or static keys) unless you set them.

## Sign in with Marmot's identity

Choose **Marmot's identity** when adding the source to sign in without access keys. Register your Marmot instance as an IAM OIDC identity provider and create a role the pipeline may assume with `sts:AssumeRoleWithWebIdentity`, then give that role the access entry above. The form shows the trust policy with your pipeline's values filled in, and Marmot mints a short-lived token for each run.
