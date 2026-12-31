package fullnode

import (
	"testing"

	cosmosv1 "github.com/bryanlabs/cosmos-operator/api/v1"
	"github.com/bryanlabs/cosmos-operator/internal/diff"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/util/intstr"
)

func TestHoldUpdates(t *testing.T) {
	for _, tt := range []struct {
		name, annotation, image string
		replicas                int32
		delay                   uint64
		deletes                 int
		requeue                 bool
	}{
		{"template change is held", "true", "image", 1, 0, 0, false},
		{"chain image change still rolls", "true", "new-image", 1, 0, 2, false},
		{"companion waits for upgrade delay", "true", "new-image", 1, 60, 0, true},
		{"companion follows rollout budget", "true", "new-image", 2, 0, 2, true},
		{"upgrade delay also holds companions without annotation", "false", "new-image", 1, 60, 0, true},
		{"false does not hold", "false", "image", 1, 0, 2, false},
		{"malformed does not hold", "yes please", "image", 1, 0, 2, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			crd := defaultCRD()
			crd.Name, crd.Namespace = "hub", "test"
			crd.Annotations = map[string]string{holdUpdatesAnnotation: tt.annotation}
			crd.Spec.Replicas = tt.replicas
			crd.Spec.RolloutStrategy.MaxUnavailable = ptr(intstr.FromInt(1))
			crd.Spec.ChainSpec = cosmosv1.ChainSpec{Versions: []cosmosv1.ChainVersion{{Image: "image"}}}
			crd.Spec.AdditionalVersionedPods = []cosmosv1.AdditionalPodSpec{{
				Name:    "metrics",
				PodSpec: corev1.PodSpec{Containers: []corev1.Container{{Name: "metrics", Image: "metrics:v1"}}},
			}}
			pods, err := BuildPods(&crd, nil)
			require.NoError(t, err)
			mClient := newMockPodClient(diff.New(nil, pods).Creates())
			syncInfo := map[string]*cosmosv1.SyncInfoPodStatus{
				"hub-0": {InSync: ptr(true), Height: ptr(uint64(100))},
				"hub-1": {InSync: ptr(true), Height: ptr(uint64(100))},
			}
			crd.Spec.PodTemplate.Resources = corev1.ResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("123m")},
			}
			crd.Spec.AdditionalVersionedPods[0].PodSpec.Containers[0].Image = "metrics:v2"
			crd.Spec.ChainSpec.Versions[0].Image = tt.image
			crd.Spec.ChainSpec.Versions[0].UpgradeDelaySeconds = tt.delay
			requeue, err := NewPodControl(mClient, nil).Reconcile(t.Context(), nopReporter, &crd, nil, syncInfo)
			require.NoError(t, err)
			require.Equal(t, tt.requeue, requeue)
			require.Equal(t, tt.deletes, mClient.DeleteCount)
		})
	}
}

func TestTenantCannotHoldUpdates(t *testing.T) {
	t.Setenv("OPERATOR_KIND", cosmosv1.TenantCosmosFullNodeKind)
	crd := defaultCRD()
	crd.Annotations = map[string]string{holdUpdatesAnnotation: "true"}
	require.False(t, updatesHeld(&crd))
}
