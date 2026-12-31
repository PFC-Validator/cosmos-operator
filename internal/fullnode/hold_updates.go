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
func chainImageUpdates(existing []corev1.Pod, updates []*corev1.Pod) []*corev1.Pod {
	images := make(map[string]string, len(existing))
	for _, pod := range existing {
		if len(pod.Spec.Containers) > 0 {
			images[pod.Name] = pod.Spec.Containers[0].Image
		}
	}

	upgrading := make(map[string]bool)
	for _, update := range updates {
		if _, isAdditional := update.Labels[kube.BelongsToLabel]; isAdditional {
			continue
		}
		if len(update.Spec.Containers) == 0 {
			continue
		}
		if images[update.Name] != update.Spec.Containers[0].Image {
			upgrading[update.Name] = true
		}
	}

	var keep []*corev1.Pod
	for _, update := range updates {
		name := update.Name
		if mainPod, isAdditional := update.Labels[kube.BelongsToLabel]; isAdditional {
			name = mainPod
		}
		if upgrading[name] {
			keep = append(keep, update)
		}
	}
	return keep
}
