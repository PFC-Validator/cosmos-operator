package fullnode

import (
	"fmt"
	"time"

	cosmosv1 "github.com/bryanlabs/cosmos-operator/api/v1"
	corev1 "k8s.io/api/core/v1"
)

// maxBlockAgeAnnotation opts a CosmosFullNode into upgrade-aware readiness. Its value is a Go duration such as "60s".
//
// A node halted at an upgrade height still reports catching_up=false, so the default healthcheck keeps it ready
// while it serves a frozen height. With this annotation set:
//   - the healthcheck sidecar reports not ready once the latest block is older than the duration
//   - pods halted at an upgrade height are replaced together instead of one at a time under maxUnavailable
//
// PFC always publishes not-ready P2P addresses, independently of this setting.
const maxBlockAgeAnnotation = "cosmos.bryanlabs.net/max-block-age"

// maxBlockAge returns the parsed annotation, or zero when it is absent, malformed, or not positive.
func maxBlockAge(crd *cosmosv1.CosmosFullNode) time.Duration {
	v, ok := crd.Annotations[maxBlockAgeAnnotation]
	if !ok || cosmosv1.ManagedFullNodeKind() == cosmosv1.TenantCosmosFullNodeKind {
		return 0
	}
	d, err := time.ParseDuration(v)
	if err != nil || d <= 0 {
		return 0
	}
	return d
}

// healthCheckCmd is the healthcheck sidecar command, with the block age limit when the CRD opts in.
func healthCheckCmd(crd *cosmosv1.CosmosFullNode) []string {
	cmd := []string{"/manager", "healthcheck", "--rpc-host", fmt.Sprintf("http://localhost:%d", crd.Spec.ChainSpec.Comet.RPCPort())}
	if d := maxBlockAge(crd); d > 0 {
		cmd = append(cmd, "--max-block-age", d.String())
	}
	return cmd
}

// scheduledUpgrade identifies an image transition for the delay gate.
// Image history alone cannot establish a halt.
func scheduledUpgrade(crd *cosmosv1.CosmosFullNode, pod *corev1.Pod) bool {
	versions := crd.Spec.ChainSpec.Versions
	if len(versions) == 0 || len(pod.Spec.Containers) == 0 {
		return false
	}
	if o, ok := crd.Spec.InstanceOverrides[pod.Name]; ok && o.Image != "" {
		return false
	}
	height, ok := crd.Status.Height[pod.Name]
	if !ok {
		return false
	}

	current := -1
	for i, v := range versions {
		if height < v.UpgradeHeight {
			break
		}
		current = i
	}
	if current <= 0 {
		return false
	}

	image := pod.Spec.Containers[0].Image
	if image == versions[current].Image {
		return false
	}
	for _, v := range versions[:current] {
		if v.Image == image {
			return true
		}
	}
	return false
}

// The controller stores the height entering consensus. A halt at H leaves
// CometBFT at H-1. Require the same boundary from a recent RPC sample and
// measure block age at collection time so a frozen cache cannot prove a halt.
func stalledAtBoundary(crd *cosmosv1.CosmosFullNode, name string, info *cosmosv1.SyncInfoPodStatus, blockTime time.Time, limit time.Duration, now time.Time) bool {
	if info == nil || info.Error != nil || info.Height == nil || *info.Height == 0 || info.InSync == nil || !*info.InSync || blockTime.IsZero() || limit <= 0 {
		return false
	}
	// The status collector polls every five seconds.
	age := now.Sub(info.Timestamp.Time)
	if age < 0 || age > 15*time.Second || info.Timestamp.Sub(blockTime) <= limit {
		return false
	}
	height := crd.Status.Height[name]
	if height == 0 || *info.Height != height-1 {
		return false
	}
	for _, v := range crd.Spec.ChainSpec.Versions {
		if v.UpgradeHeight == height {
			return true
		}
	}
	return false
}
