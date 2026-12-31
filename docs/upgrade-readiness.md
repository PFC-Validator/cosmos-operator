# Upgrade-aware readiness

A stopped chain can report `catching_up=false` while serving a frozen height.
Add the following fields to a CosmosFullNode to take a stale node out of RPC
rotation and allow scheduled upgrades to replace halted replicas together.

```yaml
metadata:
  annotations:
    cosmos.bryanlabs.net/max-block-age: "60s"
spec:
  podTemplate:
    probes:
      strategy: InSync
```

Choose a duration longer than normal gaps between blocks. Use a healthcheck
sidecar image that supports `--max-block-age`, including when pinning an
operator image through `spec.injectedImages`. Enabling or changing the limit
changes the pod template. The check takes effect when the new pods start.

The sidecar returns HTTP 422 if the latest block exceeds the limit. Kubernetes
marks the pod unready after the configured probe failures. A network-wide halt
can therefore remove **all** ready RPC endpoints. P2P endpoints remain published.
The `Reachable` and `None` probe strategies skip the sidecar readiness probe.

## Scheduled replacements

The annotation also changes how the controller rolls out a new chain version.
This decision is independent of probe results and block age. The controller
uses each pod's recorded height to select the desired entry in
`spec.chain.versions`. If a pod still runs an earlier entry's image, the
controller treats it as halted. After any configured `upgradeDelaySeconds`,
it can replace all such pods in one pass, even if RPC is reachable and the
count exceeds `maxUnavailable`. This can restart every replica together.

An in-place patch to a running version and an explicit instance image override
do not qualify for this exception. A stale block alone never triggers deletion.
Removing the annotation restores ordinary rollout and readiness behavior.
The controller ignores invalid or non-positive durations and ignores this
annotation entirely in tenant mode.
