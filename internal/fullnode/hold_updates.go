package fullnode

import (
	"strconv"

	cosmosv1 "github.com/bryanlabs/cosmos-operator/api/v1"
	"github.com/bryanlabs/cosmos-operator/internal/kube"
	corev1 "k8s.io/api/core/v1"
)

// holdUpdatesAnnotation keeps a CosmosFullNode's running pods in place when only the pod template changed, such as a
// new operator or infra-toolkit image. Its value is a boolean.
//
// A held pod picks up the pending change the next time it is recreated for any other reason. A new chain image still
// rolls, because a node left on the old binary halts at the upgrade height.
const holdUpdatesAnnotation = "cosmos.bryanlabs.net/hold-updates"

// updatesHeld returns the parsed annotation, or false when it is absent or malformed.
func updatesHeld(crd *cosmosv1.CosmosFullNode) bool {
	// Tenants cannot defer platform-owned changes, including security fixes.
	if cosmosv1.ManagedFullNodeKind() == cosmosv1.TenantCosmosFullNodeKind {
		return false
	}
	held, err := strconv.ParseBool(crd.Annotations[holdUpdatesAnnotation])
	return err == nil && held
}

// chainImageUpdates returns the updates that change a main pod's chain image, plus the additional pods that belong to
// those main pods.
func chainImageUpdates(crd *cosmosv1.CosmosFullNode, existing []corev1.Pod, updates []*corev1.Pod) []*corev1.Pod {
	live := make(map[string]*corev1.Pod, len(existing))
	for i := range existing {
		live[existing[i].Name] = &existing[i]
	}

	upgrading := make(map[string]bool)
	for _, update := range updates {
		if _, isAdditional := update.Labels[kube.BelongsToLabel]; isAdditional {
			continue
		}
		if len(update.Spec.Containers) == 0 {
			continue
		}
		if pod := live[update.Name]; pod != nil && len(pod.Spec.Containers) > 0 && pod.Spec.Containers[0].Image != update.Spec.Containers[0].Image {
			upgrading[update.Name] = true
		}
	}

	var keep []*corev1.Pod
	for _, update := range updates {
		name := update.Name
		if mainPod, isAdditional := update.Labels[kube.BelongsToLabel]; isAdditional {
			name = mainPod
			if !upgrading[name] && companionBehind(crd, live[name], live[update.Name], update) {
				keep = append(keep, update)
				continue
			}
		}
		if upgrading[name] {
			keep = append(keep, update)
		}
	}
	return keep
}

// A main pod can already have been recreated when a companion deletion fails.
// Retry only image changes prescribed by the active chain version. Editing an
// additional pod template alone must still respect the hold.
func companionBehind(crd *cosmosv1.CosmosFullNode, main, live, want *corev1.Pod) bool {
	if main == nil || main.DeletionTimestamp != nil || len(main.Spec.Containers) == 0 || live == nil || live.DeletionTimestamp != nil {
		return false
	}
	height, ok := crd.Status.Height[main.Name]
	if !ok {
		return false
	}
	versions := crd.Spec.ChainSpec.Versions
	for i := len(versions) - 1; i >= 0; i-- {
		v := &versions[i]
		if height < v.UpgradeHeight {
			continue
		}
		if v.Image != main.Spec.Containers[0].Image {
			return false
		}
		expected := live.DeepCopy()
		setVersionedImages(expected, v)
		return versionDrift(live.Spec.Containers, expected.Spec.Containers, want.Spec.Containers) ||
			versionDrift(live.Spec.InitContainers, expected.Spec.InitContainers, want.Spec.InitContainers)
	}
	return false
}

func versionDrift(live, expected, want []corev1.Container) bool {
	for i, c := range expected {
		if live[i].Image == c.Image {
			continue
		}
		for _, target := range want {
			if target.Name == c.Name && target.Image == c.Image {
				return true
			}
		}
	}
	return false
}
