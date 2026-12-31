package fullnode

import (
	"strings"
	"testing"

	cosmosv1 "github.com/bryanlabs/cosmos-operator/api/v1"
	"github.com/bryanlabs/cosmos-operator/internal/compat"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

func TestSplitRollout(t *testing.T) {
	c := defaultCRD()
	c.Spec.Replicas = 2
	c.Spec.InjectedImages = &cosmosv1.InjectedImagesSpec{Operator: ptr("legacy:v1")}
	c.Spec.ChainSpec.Versions = []cosmosv1.ChainVersion{{UpgradeHeight: 1, Image: "node:v2"}}
	image := "example.org/helper@sha256:" + strings.Repeat("a", 64)
	t.Setenv("OPERATOR_KIND", "")
	t.Setenv("SPLIT_HELPER_IMAGE", image)
	t.Setenv("SPLIT_HELPER_TARGET", "")
	legacy, err := BuildPods(&c, nil)
	require.NoError(t, err)
	role := BuildRoles(&c)[0].Object()
	t.Setenv("SPLIT_HELPER_TARGET", "test/osmosis")
	unchanged, err := BuildPods(&c, nil)
	require.NoError(t, err)
	for i := range legacy {
		require.Equal(t, legacy[i].Object(), unchanged[i].Object())
	}

	c.Annotations = map[string]string{compat.Canary: "osmosis-1"}
	canary, err := BuildPods(&c, nil)
	require.NoError(t, err)
	require.Equal(t, "legacy:v1", *c.Spec.InjectedImages.Operator)
	require.Equal(t, legacy[0].Object(), canary[0].Object())
	require.Equal(t, role, BuildRoles(&c)[0].Object())
	// On larger fleets, add one exact name at a time, keeping the first canary stable.
	c.Spec.Replicas = 3
	c.Annotations[compat.Canary] = "osmosis-1,osmosis-2"
	pair, err := BuildPods(&c, nil)
	require.NoError(t, err)
	require.Equal(t, legacy[0].Object(), pair[0].Object())
	require.Equal(t, canary[1].Object(), pair[1].Object())
	require.Len(t, pair[2].Object().Spec.Containers, 4)
	require.Equal(t, role, BuildRoles(&c)[0].Object())
	c.Annotations[compat.Canary] = "osmosis-10,*,osmosis-2"
	exact, err := BuildPods(&c, nil)
	require.NoError(t, err)
	require.Equal(t, legacy[0].Object(), exact[0].Object())
	require.Equal(t, legacy[1].Object(), exact[1].Object())
	require.Equal(t, pair[2].Object(), exact[2].Object())
	c.Spec.Replicas = 2
	delete(c.Annotations, compat.Canary)
	c.Spec.InjectedImages.Operator = &image
	all, err := BuildPods(&c, nil)
	require.NoError(t, err)
	require.Equal(t, canary[1].Object(), all[1].Object())
	for i, p := range all {
		spec := p.Object().Spec
		require.Equal(t, ptr(false), spec.AutomountServiceAccountToken)
		require.Equal(t, PVCName(legacy[i].Object()), PVCName(p.Object()))
		require.Len(t, spec.Containers, 4)
		require.Equal(t, image, spec.Containers[1].Image)
		for _, list := range [][]corev1.Container{spec.InitContainers, spec.Containers} {
			reader, updater := list[len(list)-2], list[len(list)-1]
			require.Equal(t, "read", reader.Command[2])
			require.Equal(t, "update", updater.Command[2])
			require.Equal(t, image, reader.Image)
			require.Equal(t, image, updater.Image)
			require.Len(t, updater.VolumeMounts, 2)
			require.Equal(t, volHeight, updater.VolumeMounts[0].Name)
			require.True(t, updater.VolumeMounts[0].ReadOnly)
			require.Contains(t, updater.VolumeMounts, tenantAPIVolumeMount())
			for _, other := range list[:len(list)-1] {
				for _, mount := range other.VolumeMounts {
					require.NotEqual(t, volTenantAPI, mount.Name)
				}
			}
		}
	}
	rules := BuildRoles(&c)[0].Object().Rules
	require.Len(t, rules, 3)
	require.Equal(t, []string{"osmosis"}, rules[0].ResourceNames)
	require.Equal(t, []string{"osmosis"}, rules[1].ResourceNames)
	require.Equal(t, []string{"osmosis-0", "osmosis-1"}, rules[2].ResourceNames)
	require.Equal(t, []string{"get"}, rules[2].Verbs)

	c.Status.SelfHealing.PVCAutoScale = map[string]*cosmosv1.PVCAutoScaleStatus{"claim": {RequestedSize: resource.MustParse("800Gi")}}
	size := pvcResources(&c, "claim", nil, resource.MustParse("120Gi"), c.Spec.VolumeClaimTemplate.Resources)
	require.True(t, size.Requests.Storage().Equal(resource.MustParse("120Gi")))
	t.Setenv("SPLIT_HELPER_TARGET", "elsewhere/osmosis")
	require.False(t, compat.Split(&c))
	require.Equal(t, role, BuildRoles(&c)[0].Object())
	other, err := BuildPods(&c, nil)
	require.NoError(t, err)
	require.Len(t, other[0].Object().Spec.Containers, 3)
	t.Setenv("SPLIT_HELPER_TARGET", "test/osmosis")
	t.Setenv("OPERATOR_KIND", cosmosv1.TenantCosmosFullNodeKind)
	require.False(t, compat.Split(&c))
	t.Setenv("OPERATOR_KIND", "")
	t.Setenv("SPLIT_HELPER_IMAGE", "legacy:v1")
	c.Spec.InjectedImages.Operator = ptr("legacy:v1")
	require.False(t, compat.Split(&c))
}
