package fullnode

import (
	"fmt"
	"strings"
	"testing"

	cosmosv1 "github.com/bryanlabs/cosmos-operator/api/v1"
	"github.com/bryanlabs/cosmos-operator/internal/diff"
	"github.com/bryanlabs/cosmos-operator/internal/kube"
	"github.com/bryanlabs/cosmos-operator/internal/test"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

func TestBuildPVCs(t *testing.T) {
	t.Parallel()

	t.Run("happy path", func(t *testing.T) {
		crd := defaultCRD()
		crd.Name = "juno"
		crd.Spec.Replicas = 3
		crd.Spec.VolumeClaimTemplate.StorageClassName = "test-storage-class"

		crd.Spec.InstanceOverrides = map[string]cosmosv1.InstanceOverridesSpec{
			"juno-0": {},
		}

		initial := BuildPVCs(&crd, map[int32]*dataSource{}, nil)
		for i, r := range initial {
			require.Equal(t, int64(i), r.Ordinal())
			require.NotEmpty(t, r.Revision())
		}

		initialPVCs := lo.Map(initial, func(r diff.Resource[*corev1.PersistentVolumeClaim], _ int) *corev1.PersistentVolumeClaim {
			return r.Object()
		})

		pvcs := lo.Map(BuildPVCs(&crd, map[int32]*dataSource{}, initialPVCs), func(r diff.Resource[*corev1.PersistentVolumeClaim], _ int) *corev1.PersistentVolumeClaim {
			return r.Object()
		})

		require.Len(t, pvcs, 3)

		gotNames := lo.Map(pvcs, func(pvc *corev1.PersistentVolumeClaim, _ int) string { return pvc.Name })
		require.Equal(t, []string{"pvc-juno-0", "pvc-juno-1", "pvc-juno-2"}, gotNames)

		for i, got := range pvcs {
			require.Equal(t, crd.Namespace, got.Namespace)
			require.Equal(t, "PersistentVolumeClaim", got.Kind)
			require.Equal(t, "v1", got.APIVersion)

			wantLabels := map[string]string{
				"app.kubernetes.io/created-by": "cosmos-operator",
				"app.kubernetes.io/component":  "CosmosFullNode",
				"app.kubernetes.io/name":       "juno",
				"app.kubernetes.io/instance":   fmt.Sprintf("juno-%d", i),
				"app.kubernetes.io/version":    "v1.2.3",
				"cosmos.strange.love/network":  "mainnet",
				"cosmos.strange.love/type":     "FullNode",
			}
			require.Equal(t, wantLabels, got.Labels)

			require.Len(t, got.Spec.AccessModes, 1)
			require.Equal(t, corev1.ReadWriteOnce, got.Spec.AccessModes[0])

			require.Equal(t, toVolumeResources(crd.Spec.VolumeClaimTemplate.Resources), got.Spec.Resources)
			require.Equal(t, "test-storage-class", *got.Spec.StorageClassName)
			require.Equal(t, corev1.PersistentVolumeFilesystem, *got.Spec.VolumeMode)
		}
	})

	t.Run("happy path with non 0 starting ordinal", func(t *testing.T) {
		crd := defaultCRD()
		crd.Name = "juno"
		crd.Spec.Replicas = 3
		crd.Spec.VolumeClaimTemplate.StorageClassName = "test-storage-class"
		crd.Spec.Ordinals.Start = 2

		crd.Spec.InstanceOverrides = map[string]cosmosv1.InstanceOverridesSpec{
			fmt.Sprintf("juno-%d", crd.Spec.Ordinals.Start): {},
		}

		initial := BuildPVCs(&crd, map[int32]*dataSource{}, nil)
		require.Equal(t, crd.Spec.Replicas, int32(len(initial)))
		for _, r := range initial {
			require.Equal(t, crd.Spec.Ordinals.Start, crd.Spec.Ordinals.Start)
			require.NotEmpty(t, r.Revision())
		}

		initialPVCs := lo.Map(initial, func(r diff.Resource[*corev1.PersistentVolumeClaim], _ int) *corev1.PersistentVolumeClaim {
			return r.Object()
		})

		pvcs := lo.Map(BuildPVCs(&crd, map[int32]*dataSource{}, initialPVCs), func(r diff.Resource[*corev1.PersistentVolumeClaim], _ int) *corev1.PersistentVolumeClaim {
			return r.Object()
		})

		require.Equal(t, crd.Spec.Replicas, int32(len(pvcs)))

		wantNames := make([]string, crd.Spec.Replicas)
		for i := range wantNames {
			wantNames[i] = fmt.Sprintf("pvc-juno-%d", crd.Spec.Ordinals.Start+int32(i))
		}

		gotNames := lo.Map(pvcs, func(pvc *corev1.PersistentVolumeClaim, _ int) string { return pvc.Name })
		require.Equal(t, wantNames, gotNames)

		for i, got := range pvcs {
			ordinal := crd.Spec.Ordinals.Start + int32(i)
			require.Equal(t, crd.Namespace, got.Namespace)
			require.Equal(t, "PersistentVolumeClaim", got.Kind)
			require.Equal(t, "v1", got.APIVersion)

			wantLabels := map[string]string{
				"app.kubernetes.io/created-by": "cosmos-operator",
				"app.kubernetes.io/component":  "CosmosFullNode",
				"app.kubernetes.io/name":       "juno",
				"app.kubernetes.io/instance":   fmt.Sprintf("juno-%d", ordinal),
				"app.kubernetes.io/version":    "v1.2.3",
				"cosmos.strange.love/network":  "mainnet",
				"cosmos.strange.love/type":     "FullNode",
			}
			require.Equal(t, wantLabels, got.Labels)

			require.Len(t, got.Spec.AccessModes, 1)
			require.Equal(t, corev1.ReadWriteOnce, got.Spec.AccessModes[0])

			require.Equal(t, toVolumeResources(crd.Spec.VolumeClaimTemplate.Resources), got.Spec.Resources)
			require.Equal(t, "test-storage-class", *got.Spec.StorageClassName)
			require.Equal(t, corev1.PersistentVolumeFilesystem, *got.Spec.VolumeMode)
		}
	})

	t.Run("advanced configuration", func(t *testing.T) {
		crd := defaultCRD()
		crd.Spec.Replicas = 1
		crd.Spec.VolumeClaimTemplate.Metadata = cosmosv1.Metadata{
			Labels:      map[string]string{"label": "value", "app.kubernetes.io/created-by": "should not see me"},
			Annotations: map[string]string{"annot": "value"},
		}
		crd.Spec.VolumeClaimTemplate.AccessModes = []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany}
		crd.Spec.VolumeClaimTemplate.VolumeMode = ptr(corev1.PersistentVolumeBlock)
		crd.Spec.VolumeClaimTemplate.DataSource = &corev1.TypedLocalObjectReference{
			Kind: "TestKind",
			Name: "source-name",
		}

		pvcs := BuildPVCs(&crd, map[int32]*dataSource{
			0: {
				ref: crd.Spec.VolumeClaimTemplate.DataSource,
			},
		}, nil)
		require.NotEmpty(t, pvcs)

		got := pvcs[0].Object()
		require.Equal(t, []corev1.PersistentVolumeAccessMode{corev1.ReadWriteMany}, got.Spec.AccessModes)
		require.Equal(t, corev1.PersistentVolumeBlock, *got.Spec.VolumeMode)

		require.Equal(t, "value", got.Annotations["annot"])

		require.Equal(t, "cosmos-operator", got.Labels[kube.ControllerLabel])
		require.Equal(t, "value", got.Labels["label"])

		require.Equal(t, crd.Spec.VolumeClaimTemplate.DataSource, got.Spec.DataSource)
	})

	t.Run("instance override", func(t *testing.T) {
		crd := defaultCRD()
		crd.Name = "cosmoshub"
		crd.Spec.Replicas = 3
		crd.Spec.InstanceOverrides = map[string]cosmosv1.InstanceOverridesSpec{
			"cosmoshub-0": {
				VolumeClaimTemplate: &cosmosv1.PersistentVolumeClaimSpec{
					StorageClassName: "override",
				},
			},
			"cosmoshub-1": {
				DisableStrategy: ptr(cosmosv1.DisableAll),
			},
			"cosmoshub-2": {
				DisableStrategy: ptr(cosmosv1.DisablePod),
			},
			"does-not-exist": {
				VolumeClaimTemplate: &cosmosv1.PersistentVolumeClaimSpec{
					StorageClassName: "should never see me",
				},
			},
		}

		pvcs := BuildPVCs(&crd, map[int32]*dataSource{}, nil)
		require.Equal(t, 2, len(pvcs))

		got1, got2 := pvcs[0].Object(), pvcs[1].Object()

		require.NotEqual(t, got1.Spec, got2.Spec)
		require.Equal(t, []string{"pvc-cosmoshub-0", "pvc-cosmoshub-2"}, []string{got1.Name, got2.Name})
		require.Equal(t, "override", *got1.Spec.StorageClassName)
	})

	t.Run("long names", func(t *testing.T) {
		crd := defaultCRD()
		crd.Spec.Replicas = 3
		crd.Name = strings.Repeat("Y", 300)

		pvcs := BuildPVCs(&crd, map[int32]*dataSource{}, nil)
		require.NotEmpty(t, pvcs)

		for _, got := range pvcs {
			test.RequireValidMetadata(t, got.Object())
		}
	})

	test.HasTypeLabel(t, func(crd cosmosv1.CosmosFullNode) []map[string]string {
		pvcs := BuildPVCs(&crd, map[int32]*dataSource{}, nil)
		labels := make([]map[string]string, 0)
		for _, pvc := range pvcs {
			labels = append(labels, pvc.Object().Labels)
		}
		return labels
	})
}

func TestBuildPVCResizePolicy(t *testing.T) {
	for _, tc := range []struct {
		name, capacity, increase, max, limit, requested, want string
		tenant                                                bool
	}{
		{name: "self heal disabled", capacity: "100G", requested: "110G", want: "100G"},
		{name: "autoscale disabled", capacity: "100G", increase: "off", requested: "110G", want: "100G"},
		{name: "tenant", tenant: true, capacity: "100G", increase: "10%", requested: "110G", want: "100G"},
		{name: "no bound claim", increase: "10G", requested: "110G", want: "100G"},
		{name: "nil status", capacity: "100G", increase: "10%", want: "100G"},
		{name: "stale requested increase", capacity: "100G", increase: "10%", requested: "200G", want: "100G"},
		{name: "invalid increase", capacity: "100G", increase: "invalid", requested: "110G", want: "100G"},
		{name: "growth with padding", capacity: "100G", increase: "10%", requested: "110G", want: "112.2G"},
		{name: "absolute increase", capacity: "110G", increase: "10G", requested: "120G", want: "122.4G"},
		{name: "capped growth", capacity: "100G", increase: "10%", max: "105G", requested: "105G", want: "105G"},
		{name: "cap includes padding", capacity: "100G", increase: "10%", max: "111G", requested: "110G", want: "111G"},
		{name: "storage limit", capacity: "100G", increase: "10%", limit: "107G", requested: "110G", want: "107G"},
		{name: "never shrink existing capacity", capacity: "125G", increase: "10%", max: "105G", requested: "105G", want: "125G"},
		{name: "preserve larger template", capacity: "90G", increase: "7G", requested: "97G", want: "100G"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.tenant {
				t.Setenv("OPERATOR_KIND", cosmosv1.TenantCosmosFullNodeKind)
			}
			crd := defaultCRD()
			crd.Spec.Replicas = 1
			crd.Spec.VolumeClaimTemplate.Resources.Requests[corev1.ResourceStorage] = resource.MustParse("100G")
			if tc.limit != "" {
				crd.Spec.VolumeClaimTemplate.Resources.Limits = corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(tc.limit)}
			}
			if tc.increase != "" {
				crd.Spec.SelfHeal = &cosmosv1.SelfHealSpec{}
				if tc.increase != "off" {
					cfg := &cosmosv1.PVCAutoScaleSpec{IncreaseQuantity: tc.increase, UsedSpacePercentage: 80}
					if tc.max != "" {
						cfg.MaxSize = resource.MustParse(tc.max)
					}
					crd.Spec.SelfHeal.PVCAutoScale = cfg
				}
			}
			var status *cosmosv1.PVCAutoScaleStatus
			if tc.requested != "" {
				status = &cosmosv1.PVCAutoScaleStatus{RequestedSize: resource.MustParse(tc.requested)}
			}
			name := pvcName(&crd, 0)
			crd.Status.SelfHealing.PVCAutoScale = map[string]*cosmosv1.PVCAutoScaleStatus{name: status}
			var claims []*corev1.PersistentVolumeClaim
			if tc.capacity != "" {
				claim := &corev1.PersistentVolumeClaim{}
				claim.Name = name
				claim.Status.Phase = corev1.ClaimBound
				claim.Status.Capacity = corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(tc.capacity)}
				claims = append(claims, claim)
			}
			pvcs := BuildPVCs(&crd, nil, claims)
			require.Len(t, pvcs, 1)
			got := pvcs[0].Object().Spec.Resources.Requests.Storage()
			require.Truef(t, got.Equal(resource.MustParse(tc.want)), "want %s, got %s", tc.want, got)
		})
	}
}
