package fullnode

import (
	"testing"

	cosmosv1 "github.com/bryanlabs/cosmos-operator/api/v1"
	"github.com/bryanlabs/cosmos-operator/internal/diff"
	"github.com/bryanlabs/cosmos-operator/internal/kube"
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

func TestHeldCompanionRetry(t *testing.T) {
	c := defaultCRD()
	c.Name = "hub"
	c.Namespace = "test"
	c.Spec.Replicas = 1
	c.Annotations = map[string]string{holdUpdatesAnnotation: "true"}
	c.Spec.ChainSpec.Versions = []cosmosv1.ChainVersion{{Image: "old"}, {UpgradeHeight: 100, Image: "new", Containers: map[string]string{"metrics": "metrics:v2"}}}
	c.Spec.AdditionalVersionedPods = []cosmosv1.AdditionalPodSpec{{Name: "metrics", PodSpec: corev1.PodSpec{Containers: []corev1.Container{{Name: "metrics", Image: "metrics:v1"}}}}}
	old, err := BuildPods(&c, nil)
	require.NoError(t, err)
	before := diff.New(nil, old).Creates()
	c.Status.Height = map[string]uint64{"hub-0": 101}
	next, err := BuildPods(&c, nil)
	require.NoError(t, err)
	var mixed []*corev1.Pod
	for _, p := range before {
		if p.Labels[kube.BelongsToLabel] != "" {
			mixed = append(mixed, p)
		}
	}
	for _, p := range diff.New(nil, next).Creates() {
		if p.Name == "hub-0" {
			mixed = append(mixed, p)
		}
	}
	require.Len(t, mixed, 2)
	require.Equal(t, "metrics:v1", mixed[0].Spec.Containers[0].Image)
	require.Equal(t, "metrics:v1", c.Spec.AdditionalVersionedPods[0].PodSpec.Containers[0].Image)
	require.Len(t, diff.New(mixed, next).Updates(), 1)
	m := newMockPodClient(mixed)
	requeue, err := NewPodControl(m, nil).Reconcile(t.Context(), nopReporter, &c, nil, map[string]*cosmosv1.SyncInfoPodStatus{"hub-0": {InSync: ptr(true)}})
	require.NoError(t, err)
	require.Equal(t, 1, m.DeleteCount)
	require.False(t, requeue)
}
