# AGENTS.md — cosmos-operator

A Kubernetes operator (kubebuilder / controller-runtime) that runs Cosmos SDK / CometBFT
blockchain nodes. **BryanLabs FORK of `strangelove-ventures/cosmos-operator`.** It automates the
full lifecycle of chain fullnodes: pods, per-pod config, peer/node-key collection, PVC snapshots,
storage auto-scaling, and self-healing.

## Where it's used
- Deployed as `cosmos-operator-controller-manager` in the `cosmos-operator-system` namespace
  (image `ghcr.io/bryanlabs/cosmos-operator:v0.25.1`).
- It manages the `CosmosFullNode` CRs that run the chain nodes in the `fullnodes` namespace
  (cosmoshub, provider/testnet, dydx, etc.). Those nodes are what `snapshot-processor` and the
  snapshots / explorer / upgrades services read from.

## What it manages (CRDs, group `cosmos.strange.love`, unchanged from upstream)
- **CosmosFullNode** (`v1`, `api/v1/`) — the flagship CRD. StatefulSet-like, but each pod gets its
  own PVC and per-pod config (peers, node key). Supports FullNode / Sentry / Seed types.
- **ScheduledVolumeSnapshot** (`v1alpha1`) — recurring VolumeSnapshot backups of a fullnode PVC;
  briefly deletes a pod to snapshot, so it needs `replicas >= 2`.
- **StatefulJob** (`v1alpha1`) — runs a Job on a schedule hydrated from a VolumeSnapshot (e.g.
  upload chain data to object storage).
- **SelfHeal** is a sub-spec of CosmosFullNode (not its own CRD): PVC auto-scaling and height-drift
  mitigation, run by `SelfHealingReconciler`.

## Restricted tenant mode (PFC fork)
- Set `OPERATOR_KIND=TenantCosmosFullNode` and `OPERATOR_NAMESPACE=<tenant namespace>` to run a
  dedicated manager for one tenant. The separate kind prevents the cluster-wide
  `CosmosFullNode` manager from reconciling tenant-authored resources.
- The manager cache and its Role are namespace-scoped. Tenant mode disables self-healing,
  StatefulJob, ScheduledVolumeSnapshot, leader election, and per-node RBAC creation.
- The tenant snapshot-restore init container can use the chain CPU request and limit during
  bootstrap when `TENANT_SNAPSHOT_RESTORE_USE_NODE_CPU=true`; the default remains unchanged for
  rollout compatibility.
- The tenant manager ignores `cosmos.bryanlabs.net/hold-updates` so tenants cannot defer platform
  pod updates. Standard and canary managers honor this opt-in for template-only changes while
  preserving chain image rollouts, upgrade delays, scaling and eviction recovery. Retry stale
  versioned companion images even after the main pod has been replaced.
- The platform provisions one node ServiceAccount, Role and RoleBinding per CR. Use
  `<TENANT_SERVICE_ACCOUNT>-<cr-name>` and exact Pod and CR names in the Role. See
  `config/tenant/README.md` before upgrading an existing shared account.
- A platform may optionally allow digest-verified snapshot restores from exact URL prefixes. Tenant
  scripts remain forbidden. External identity Secrets may carry a validated signing high-water state;
  the operator refuses same-H/R/S conflicts and never rolls back a newer on-volume state.
- Snapshot restores may use platform-allowlisted mirror URLs while retaining the canonical public
  URL as provenance. Mirrors are digest-gated and fail closed by default; origin fallback requires
  an explicit CR switch plus a platform-owned policy opt-in.
- A platform may optionally allow native CometBFT state sync from exact RPC origins. Tenant mode
  accepts only the five required `[statesync]` keys and continues to reject every other TOML table.
- All `TENANT_*` policy variables documented in `config/tenant/README.md` are required. The
  controller validates them before it creates or updates any child resource and publishes a
  rejected spec as `status.phase=Error` without retrying.
- Install `config/tenant/crd.yaml` once at platform scope. A platform-owned overlay may then use
  `config/tenant/` per namespace. Never grant the tenant write access to that Deployment, its
  ServiceAccounts, Roles, or RoleBindings.

## BryanLabs customizations (vs upstream)
Branch `codex/cosmos-operator-v0.25.1-manifest` (safety copy: `backup-bryanlabs-customizations`):
- **Module renamed** `strangelove-ventures/cosmos-operator` to `bryanlabs/cosmos-operator` (hard
  fork; all imports use the bryanlabs path, do not mix upstream paths).
- **Upgrade-aware readiness** is opt-in via `cosmos.bryanlabs.net/max-block-age` outside tenant mode.
  Require recent RPC evidence of a stale block at H−1 for reachable pods.
  Keep the upgrade delay before batch replacement and always publish unready P2P endpoints.
  See [upgrade-aware readiness](docs/upgrade-readiness.md).
- **Dynamic P2P/RPC ports** driven by `CometConfig.P2PPort()/RPCPort()` from the CR spec instead of
  hardcoded constants (lets non-standard chains like Thornode use 27147/27146).
- **Init images** default to `ghcr.io/pfc-validator/infra-toolkit` at `v0.2.4` (linux/amd64).
  Tenant mode also pins the OCI index digest. Verify both against GHCR on each upgrade.
- **Manager image pinned** to `ghcr.io/bryanlabs/cosmos-operator:v0.25.1` in
  `config/manager/kustomization.yaml`.
- Multi-version rollout via `--label-selector=cosmos-operator-version=<tag>` so several operator
  instances can watch disjoint CR sets (see `DEPLOYMENT_PLAN_v0.25.0.md`).
- **Restricted tenant mode** uses the separate `TenantCosmosFullNode` kind and a namespace-scoped
  manager. The platform fixes the capability envelope (name prefix, replica count, ServiceAccount,
  storage and approved genesis/image scopes); tenants manage nodes, versions and peers inside it.
  Keep the CR-count quota and namespace network boundary with every tenant deployment.

## Code map
- `api/v1/`, `api/v1alpha1/` — CRD type definitions.
- `controllers/` — the 4 reconcilers (cosmosfullnode, selfhealing, scheduledvolumesnapshot, statefuljob).
- `internal/fullnode/` — pod/configmap/PVC/service/RBAC builders, peer + node-key collectors, drift
  detection, PVC autoscaler, genesis/addrbook fetch.
- `internal/volsnapshot/`, `internal/statefuljob/`, `internal/cosmos/` (shared status cache),
  `internal/healthcheck/` (CometBFT RPC health), `internal/version/`.
- `config/` — CRD bases, manager Deployment, RBAC, samples. `docs/` — architecture + runbooks.

## Build & deploy
- Generated main node Pods disable token automount in all modes. For versioned nodes,
  `versioncheck read` accesses chain data and `versioncheck update` alone gets an API token.
  They share only the height volume. Coordinate any `spec.injectedImages.operator` pins
  and operator image repo overrides with the manager rollout so both commands are available.
- Keep Docker actions in the image publishing workflow pinned to commit SHAs.
- `Dockerfile` builds the manager with Go 1.27.4, CGO and the `pebbledb` tag, then copies it
  into a `scratch` image. The build sets `internal/version` via ldflags.
  `local.Dockerfile` uses the same Go version for the native-architecture build with RocksDB and PebbleDB.
  CI reads the Go version from `go.mod`.
- Image `ghcr.io/bryanlabs/cosmos-operator`. Build amd64 with `--builder worker1`
  (the shared BuildKit on worker-1; see the `image-build` skill).
- Both PFC release workflows run Go tests and envtest before calling
  `.github/workflows/publish-image.yaml`. Scan the local linux/amd64 archive with pinned Trivy
  before logging into GHCR. Fixable critical findings and scan failures block publication.
- Make targets: `make manifests generate test build`, `make docker-build` / `docker-push`,
  `make deploy IMG=...`, `make deploy-prerelease`.

## Gotchas
- Group versioned companion pods by their belongs-to main pod; upgrade delays must hold both together.
- Go module path is `bryanlabs`, not `strangelove`; keep imports consistent.
- CRD API group is still `cosmos.strange.love` (domain unchanged); in-cluster CRs use that group.
- Depends on `ghcr.io/pfc-validator/infra-toolkit` for init containers (maintain it alongside).
- RocksDB build needs CGO plus a matching toolchain (the Dockerfile handles it).
- Service updates and legacy adoption must preserve finalizers and retain the assigned load balancer class while the Service remains a LoadBalancer.
- ScheduledVolumeSnapshot will not evict a pod to snapshot unless `replicas >= 2`.
- Chain node images must be heighliner-compatible (uid:gid 1025:1025).

## Keep current
When you change CRDs, controllers, the fork's port/image customizations, or the build, update this
file in the same change.

## Upgrade watcher

- `cmd/upgrade-watch` runs outside the manager. See [the runbook](docs/upgrade-watch.md).
- Keep the manager and chain pods free of GitHub credentials. Only a reviewed release
  mapping may choose a source commit. Only an active plan may initiate a GitOps PR.
- Use plan height H unchanged. The controller and version checker already select the next block.
- The upgrade watcher selects a reviewed Heighliner catalog entry with `chain`; chain IDs and endpoints remain explicit per network.

## Reboot recovery

- Clean only the init scratch directory. Reject missing directories and symlinks.
- Reconcile one legacy pod at a time after successful repeated cleanup, a lost node
  process and repeated chain-init failures. Require the same chain image, init command
  and PVC, then delete only the owned pod with UID and resource-version preconditions.
  This recovery can run during a template hold. It never deletes the PVC.
- A cleanup-only revision change leaves healthy pods in place. Other changes still
  follow normal rollout rules. For tenant migrations, TENANT_PREVIOUS_OPERATOR_IMAGE
  can identify the prior pinned helper image for revision comparison only. Newly
  created helpers use the current image.
