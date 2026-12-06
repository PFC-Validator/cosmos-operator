package tenantpolicy

import (
	"testing"

	cosmosv1 "github.com/bryanlabs/cosmos-operator/api/v1"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const digest = "@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func testPolicy() Policy {
	return Policy{
		Namespace:                "pledgeway-rehearsal",
		ResourceName:             "phoenix-upgrade",
		ServiceAccountName:       "tenant-cosmos-node",
		StorageClassName:         "csi-cinder-high-speed",
		SourcePVCName:            "phoenix-source",
		ChainID:                  "phoenix-1",
		Binary:                   "terrad",
		HomeDir:                  ".terra",
		AllowedImageRepositories: map[string]struct{}{"ghcr.io/pfc-validator/terrad": {}},
		MaxStorage:               resource.MustParse("250Gi"),
	}
}

func validCR() *cosmosv1.CosmosFullNode {
	retain := cosmosv1.RetentionPolicyRetain
	zero := int32(0)
	apiGroup := ""
	return &cosmosv1.CosmosFullNode{
		ObjectMeta: metav1.ObjectMeta{Name: "phoenix-upgrade", Namespace: "pledgeway-rehearsal"},
		Spec: cosmosv1.FullNodeSpec{
			Replicas:           1,
			Type:               cosmosv1.FullNode,
			RetentionPolicy:    &retain,
			ServiceAccountName: "tenant-cosmos-node",
			PodTemplate: cosmosv1.PodSpec{
				Image: "ghcr.io/pfc-validator/terrad" + digest,
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{
						corev1.ResourceCPU:              resource.MustParse("500m"),
						corev1.ResourceMemory:           resource.MustParse("2Gi"),
						corev1.ResourceEphemeralStorage: resource.MustParse("1Gi"),
					},
					Limits: corev1.ResourceList{
						corev1.ResourceCPU:              resource.MustParse("2"),
						corev1.ResourceMemory:           resource.MustParse("4Gi"),
						corev1.ResourceEphemeralStorage: resource.MustParse("4Gi"),
					},
				},
			},
			ChainSpec: cosmosv1.ChainSpec{
				ChainID: "phoenix-1",
				Network: "rehearsal",
				Binary:  "terrad",
				HomeDir: ".terra",
				Versions: []cosmosv1.ChainVersion{{
					UpgradeHeight: 0,
					Image:         "ghcr.io/pfc-validator/terrad" + digest,
				}, {
					UpgradeHeight: 24080000,
					Image:         "ghcr.io/pfc-validator/terrad" + digest,
				}},
			},
			Service: cosmosv1.ServiceSpec{MaxP2PExternalAddresses: &zero},
			VolumeClaimTemplate: cosmosv1.PersistentVolumeClaimSpec{
				StorageClassName: "csi-cinder-high-speed",
				Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{
					corev1.ResourceStorage: resource.MustParse("200Gi"),
				}},
				AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
				DataSource: &corev1.TypedLocalObjectReference{
					APIGroup: &apiGroup,
					Kind:     "PersistentVolumeClaim",
					Name:     "phoenix-source",
				},
			},
		},
	}
}

func TestPolicyAcceptsRestrictedRehearsal(t *testing.T) {
	require.NoError(t, testPolicy().Validate(validCR()))
}

func TestPolicyAcceptsTaggedDigestReference(t *testing.T) {
	crd := validCR()
	crd.Spec.PodTemplate.Image = "ghcr.io/pfc-validator/terrad:v3.1.0" + digest
	require.NoError(t, testPolicy().Validate(crd))

	crd.Spec.PodTemplate.Image = "ghcr.io/pfc-validator/terrad-evil:v3.1.0" + digest
	require.ErrorContains(t, testPolicy().Validate(crd), `repository "ghcr.io/pfc-validator/terrad-evil" is not allowed`)
}

func TestFromEnvFailsClosed(t *testing.T) {
	values := map[string]string{
		"OPERATOR_NAMESPACE":                "pledgeway-rehearsal",
		"TENANT_RESOURCE_NAME":              "phoenix-upgrade",
		"TENANT_SERVICE_ACCOUNT":            "tenant-cosmos-node",
		"TENANT_STORAGE_CLASS":              "csi-cinder-high-speed",
		"TENANT_SOURCE_PVC":                 "phoenix-source",
		"TENANT_CHAIN_ID":                   "phoenix-1",
		"TENANT_BINARY":                     "terrad",
		"TENANT_HOME_DIR":                   ".terra",
		"TENANT_ALLOWED_IMAGE_REPOSITORIES": "ghcr.io/pfc-validator/terrad",
		"TENANT_MAX_STORAGE":                "250Gi",
	}
	for key, value := range values {
		t.Setenv(key, value)
	}
	policy, err := FromEnv()
	require.NoError(t, err)
	require.Equal(t, "phoenix-1", policy.ChainID)

	t.Setenv("TENANT_SOURCE_PVC", "")
	_, err = FromEnv()
	require.EqualError(t, err, "TENANT_SOURCE_PVC is required in tenant mode")
}

func TestPolicyRejectsEscapeHatches(t *testing.T) {
	tests := map[string]func(*cosmosv1.CosmosFullNode){
		"wrong namespace":        func(crd *cosmosv1.CosmosFullNode) { crd.Namespace = "production" },
		"multiple replicas":      func(crd *cosmosv1.CosmosFullNode) { crd.Spec.Replicas = 2 },
		"sentry":                 func(crd *cosmosv1.CosmosFullNode) { crd.Spec.Type = cosmosv1.Sentry },
		"tenant service account": func(crd *cosmosv1.CosmosFullNode) { crd.Spec.ServiceAccountName = "admin" },
		"mutable tag":            func(crd *cosmosv1.CosmosFullNode) { crd.Spec.PodTemplate.Image = "ghcr.io/pfc-validator/terrad:latest" },
		"unapproved repository":  func(crd *cosmosv1.CosmosFullNode) { crd.Spec.PodTemplate.Image = "evil.invalid/terrad" + digest },
		"host volume": func(crd *cosmosv1.CosmosFullNode) {
			crd.Spec.PodTemplate.Volumes = []corev1.Volume{{Name: "host", VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "/"}}}}
		},
		"sidecar": func(crd *cosmosv1.CosmosFullNode) {
			crd.Spec.PodTemplate.Containers = []corev1.Container{{Name: "escape", Image: "busybox"}}
		},
		"node selector": func(crd *cosmosv1.CosmosFullNode) {
			crd.Spec.PodTemplate.NodeSelector = map[string]string{"role": "control-plane"}
		},
		"toleration": func(crd *cosmosv1.CosmosFullNode) {
			crd.Spec.PodTemplate.Tolerations = []corev1.Toleration{{Operator: corev1.TolerationOpExists}}
		},
		"shell script": func(crd *cosmosv1.CosmosFullNode) {
			script := "cat /var/run/secrets/x"
			crd.Spec.ChainSpec.GenesisScript = &script
		},
		"external genesis": func(crd *cosmosv1.CosmosFullNode) {
			value := "https://example.invalid/genesis.json"
			crd.Spec.ChainSpec.GenesisURL = &value
		},
		"home path manipulation": func(crd *cosmosv1.CosmosFullNode) { crd.Spec.ChainSpec.HomeDir = "../../var/run" },
		"undefined base version": func(crd *cosmosv1.CosmosFullNode) { crd.Spec.ChainSpec.Versions[0].UpgradeHeight = 1 },
		"public peers": func(crd *cosmosv1.CosmosFullNode) {
			crd.Spec.ChainSpec.Comet.PersistentPeers = "id@public.example:26656"
		},
		"toml override": func(crd *cosmosv1.CosmosFullNode) { value := "[p2p]"; crd.Spec.ChainSpec.Comet.TomlOverrides = &value },
		"nodeport": func(crd *cosmosv1.CosmosFullNode) {
			value := corev1.ServiceTypeNodePort
			crd.Spec.Service.RPCTemplate.Type = &value
		},
		"too much storage": func(crd *cosmosv1.CosmosFullNode) {
			crd.Spec.VolumeClaimTemplate.Resources.Requests[corev1.ResourceStorage] = resource.MustParse("251Gi")
		},
		"wrong source PVC": func(crd *cosmosv1.CosmosFullNode) { crd.Spec.VolumeClaimTemplate.DataSource.Name = "production-data" },
		"automatic snapshot lookup": func(crd *cosmosv1.CosmosFullNode) {
			crd.Spec.VolumeClaimTemplate.AutoDataSource = &cosmosv1.AutoDataSource{}
		},
		"additional pod": func(crd *cosmosv1.CosmosFullNode) {
			crd.Spec.AdditionalVersionedPods = []cosmosv1.AdditionalPodSpec{{Name: "escape"}}
		},
		"instance override": func(crd *cosmosv1.CosmosFullNode) {
			crd.Spec.InstanceOverrides = map[string]cosmosv1.InstanceOverridesSpec{"x": {Image: "evil"}}
		},
	}

	for name, mutate := range tests {
		t.Run(name, func(t *testing.T) {
			crd := validCR()
			mutate(crd)
			require.Error(t, testPolicy().Validate(crd))
		})
	}
}
