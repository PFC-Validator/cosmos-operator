# Restricted tenant mode

Tenant mode runs a dedicated Cosmos Operator in one namespace against the separate
`TenantCosmosFullNode` kind. It is intended for an untrusted tenant that may control the chain
binary and the CR, while the platform retains control of identity, storage provenance, scheduling,
network policy and allowed images.

Install `crd.yaml` once at cluster scope. For every tenant, create a platform-owned Kustomize
overlay over this directory that sets the namespace, pins the operator image by digest, and replaces
every `REPLACE-ME` value in `deployment.yaml`. The manager refuses to start if any required policy
value is missing.

| Variable | Meaning |
|---|---|
| `TENANT_RESOURCE_NAME` | The one CR name this manager accepts |
| `TENANT_SERVICE_ACCOUNT` | Pre-provisioned identity for node pods |
| `TENANT_STORAGE_CLASS` | StorageClass permitted for the working PVC |
| `TENANT_SOURCE_PVC` | Exact read-only/provenance-controlled source PVC cloned into working storage |
| `TENANT_CHAIN_ID` | Exact chain ID |
| `TENANT_BINARY` | Exact chain binary name |
| `TENANT_HOME_DIR` | Exact chain home-directory name, preventing mount-path manipulation |
| `TENANT_ALLOWED_IMAGE_REPOSITORIES` | Comma-separated exact repositories; every image must also use `@sha256:` |
| `TENANT_MAX_STORAGE` | Maximum working PVC request |

The policy rejects arbitrary containers and volumes, all external downloads and scripts, mutable or unapproved images, node
placement, priority, tolerations, external Services, public peers, arbitrary TOML, additional pods,
instance overrides, self-healing, automatic snapshot selection and unapproved data sources. It also
requires one replica, `Retain`, explicit CPU/memory/ephemeral-storage requests and limits, and a
single `ReadWriteOnce` working PVC cloned from the approved source.

The runtime ServiceAccount does not auto-mount its token. The operator projects a short-lived token
only into its own version-check init/sidecar containers; the chain binary receives no Kubernetes
credential. All tenant-mode containers run non-root, drop every Linux capability, use RuntimeDefault
seccomp and disallow privilege escalation.

This is one defense layer, not the whole tenant boundary. The platform repository must still enforce
Pod Security, gVisor/runtime policy if desired, ResourceQuota/LimitRange, default-deny NetworkPolicy
with only required DNS/API egress, registry credentials on the runtime ServiceAccount, and
admission rules preventing the tenant from modifying the operator or RBAC resources.
