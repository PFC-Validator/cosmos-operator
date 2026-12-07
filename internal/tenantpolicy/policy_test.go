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

const (
	localPeer    = "0123456789abcdef0123456789abcdef01234567@val-b-p2p-0.pledgeway-network.svc.cluster.local:26656"
	externalPeer = "89abcdef0123456789abcdef0123456789abcdef@node.example.org:26656"
)

func testPolicy() Policy {
	return Policy{
		Namespace: "pledgeway-network",
		ResourceNames: map[string]struct{}{
			"val-a": {}, "val-b": {}, "val-c": {},
		},
		Replicas:           1,
		ServiceAccountName: "tenant-cosmos-node",
		StorageClassName:   "ssd-thin-retain",
		StorageMode:        StorageModeEmpty,
		ChainID:            "phoenix-rehearsal-1",
		Network:            "pledgeway-phoenix",
		Binary:             "terrad",
		HomeDir:            ".terra",
		GenesisURL:         "http://pledgeway-genesis.pfc-system.svc.cluster.local/genesis.json",
		AllowedImages: map[string]struct{}{
			"ghcr.io/pfc-validator/terrad:v2.22.3" + digest: {},
			"ghcr.io/pfc-validator/terrad:v3.0.0" + digest:  {},
		},
		AllowedPeers: map[string]struct{}{
			localPeer:    {},
			externalPeer: {},
		},
		MaxStorage: resource.MustParse("250Gi"),
	}
}

func validCR() *cosmosv1.CosmosFullNode {
	retain := cosmosv1.RetentionPolicyRetain
	zero := int32(0)
	genesisURL := "http://pledgeway-genesis.pfc-system.svc.cluster.local/genesis.json"
	return &cosmosv1.CosmosFullNode{
		ObjectMeta: metav1.ObjectMeta{Name: "val-a", Namespace: "pledgeway-network"},
		Spec: cosmosv1.FullNodeSpec{
			Replicas:           1,
			Type:               cosmosv1.FullNode,
			RetentionPolicy:    &retain,
			ServiceAccountName: "tenant-cosmos-node",
			PodTemplate: cosmosv1.PodSpec{
				Image: "ghcr.io/pfc-validator/terrad:v2.22.3" + digest,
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
				ChainID:    "phoenix-rehearsal-1",
				Network:    "pledgeway-phoenix",
				Binary:     "terrad",
				HomeDir:    ".terra",
				GenesisURL: &genesisURL,
				Versions: []cosmosv1.ChainVersion{{
					UpgradeHeight: 0,
					Image:         "ghcr.io/pfc-validator/terrad:v2.22.3" + digest,
				}, {
					UpgradeHeight: 24080000,
					Image:         "ghcr.io/pfc-validator/terrad:v3.0.0" + digest,
				}},
			},
			Service: cosmosv1.ServiceSpec{MaxP2PExternalAddresses: &zero},
			VolumeClaimTemplate: cosmosv1.PersistentVolumeClaimSpec{
				StorageClassName: "ssd-thin-retain",
				Resources: corev1.ResourceRequirements{Requests: corev1.ResourceList{
					corev1.ResourceStorage: resource.MustParse("200Gi"),
				}},
				AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
			},
		},
	}
}

func TestPolicyAcceptsRestrictedRehearsal(t *testing.T) {
	require.NoError(t, testPolicy().Validate(validCR()))
}

func TestPolicyAcceptsTaggedDigestReference(t *testing.T) {
	crd := validCR()
	crd.Spec.PodTemplate.Image = "ghcr.io/pfc-validator/terrad:v3.0.0" + digest
	require.NoError(t, testPolicy().Validate(crd))

	crd.Spec.PodTemplate.Image = "ghcr.io/pfc-validator/terrad-evil:v3.1.0" + digest
	require.ErrorContains(t, testPolicy().Validate(crd), `is not in the platform allowlist`)
}

func TestPolicyAcceptsApprovedPVCClone(t *testing.T) {
	policy := testPolicy()
	policy.StorageMode = StorageModePVCClone
	policy.SourcePVCName = "phoenix-source"
	apiGroup := ""
	crd := validCR()
	crd.Spec.VolumeClaimTemplate.DataSource = &corev1.TypedLocalObjectReference{
		APIGroup: &apiGroup,
		Kind:     "PersistentVolumeClaim",
		Name:     "phoenix-source",
	}
	require.NoError(t, policy.Validate(crd))

	crd.Spec.VolumeClaimTemplate.DataSource.Name = "production-data"
	require.ErrorContains(t, policy.Validate(crd), "must be a core PersistentVolumeClaim reference to the approved source PVC")
}

func TestPolicyAcceptsOnlyPlatformApprovedPeers(t *testing.T) {
	crd := validCR()
	crd.Spec.ChainSpec.Comet.PersistentPeers = localPeer + "," + externalPeer
	require.NoError(t, testPolicy().Validate(crd))

	crd.Spec.ChainSpec.Comet.PersistentPeers = "fedcba9876543210fedcba9876543210fedcba98@unapproved.example.org:26656"
	require.ErrorContains(t, testPolicy().Validate(crd), "contains non-allowlisted peer")
}

func TestFromEnvFailsClosed(t *testing.T) {
	values := map[string]string{
		"OPERATOR_NAMESPACE":              "pledgeway-network",
		"TENANT_RESOURCE_NAMES":           "val-a,val-b,val-c",
		"TENANT_REPLICAS":                 "1",
		"TENANT_SERVICE_ACCOUNT":          "tenant-cosmos-node",
		"TENANT_STORAGE_CLASS":            "ssd-thin-retain",
		"TENANT_STORAGE_MODE":             "empty",
		"TENANT_SOURCE_PVC":               "",
		"TENANT_CHAIN_ID":                 "phoenix-rehearsal-1",
		"TENANT_NETWORK":                  "pledgeway-phoenix",
		"TENANT_BINARY":                   "terrad",
		"TENANT_HOME_DIR":                 ".terra",
		"TENANT_GENESIS_URL":              "http://pledgeway-genesis.pfc-system.svc.cluster.local/genesis.json",
		"TENANT_ALLOWED_IMAGES":           "ghcr.io/pfc-validator/terrad:v2.22.3" + digest,
		"TENANT_ALLOWED_PERSISTENT_PEERS": localPeer + "," + externalPeer,
		"TENANT_MAX_STORAGE":              "250Gi",
	}
	for key, value := range values {
		t.Setenv(key, value)
	}
	policy, err := FromEnv()
	require.NoError(t, err)
	require.Equal(t, "phoenix-rehearsal-1", policy.ChainID)
	require.Equal(t, int32(1), policy.Replicas)
	require.Contains(t, policy.ResourceNames, "val-c")
	require.Contains(t, policy.AllowedPeers, externalPeer)

	t.Setenv("TENANT_REPLICAS", "0")
	_, err = FromEnv()
	require.EqualError(t, err, "TENANT_REPLICAS must be a positive integer")
}

func TestFromEnvRequiresSourceOnlyForPVCClone(t *testing.T) {
	for key, value := range map[string]string{
		"OPERATOR_NAMESPACE": "pledgeway-network", "TENANT_RESOURCE_NAMES": "val-a,val-b",
		"TENANT_REPLICAS": "1", "TENANT_SERVICE_ACCOUNT": "tenant-cosmos-node",
		"TENANT_STORAGE_CLASS": "ssd-thin-retain", "TENANT_STORAGE_MODE": "pvc-clone",
		"TENANT_CHAIN_ID": "phoenix-rehearsal-1", "TENANT_NETWORK": "pledgeway-phoenix",
		"TENANT_BINARY": "terrad", "TENANT_HOME_DIR": ".terra",
		"TENANT_GENESIS_URL":    "http://pledgeway-genesis.pfc-system.svc.cluster.local/genesis.json",
		"TENANT_ALLOWED_IMAGES": "ghcr.io/pfc-validator/terrad:v2.22.3" + digest,
		"TENANT_MAX_STORAGE":    "250Gi",
	} {
		t.Setenv(key, value)
	}
	_, err := FromEnv()
	require.EqualError(t, err, `TENANT_SOURCE_PVC is required when TENANT_STORAGE_MODE is "pvc-clone"`)
}

func TestPolicyRejectsEscapeHatches(t *testing.T) {
	tests := map[string]func(*cosmosv1.CosmosFullNode){
		"wrong namespace":     func(crd *cosmosv1.CosmosFullNode) { crd.Namespace = "production" },
		"wrong resource name": func(crd *cosmosv1.CosmosFullNode) { crd.Name = "val-d" },
		"wrong replica count": func(crd *cosmosv1.CosmosFullNode) { crd.Spec.Replicas = 2 },
		"wrong network":       func(crd *cosmosv1.CosmosFullNode) { crd.Spec.ChainSpec.Network = "production" },
		"metadata labels":     func(crd *cosmosv1.CosmosFullNode) { crd.Labels = map[string]string{"app.kubernetes.io/name": "spoof"} },
		"metadata annotations": func(crd *cosmosv1.CosmosFullNode) {
			crd.Annotations = map[string]string{"cosmos.bryanlabs.net/external-address-host": "evil"}
		},
		"sentry":                 func(crd *cosmosv1.CosmosFullNode) { crd.Spec.Type = cosmosv1.Sentry },
		"tenant service account": func(crd *cosmosv1.CosmosFullNode) { crd.Spec.ServiceAccountName = "admin" },
		"mutable tag":            func(crd *cosmosv1.CosmosFullNode) { crd.Spec.PodTemplate.Image = "ghcr.io/pfc-validator/terrad:latest" },
		"unapproved image": func(crd *cosmosv1.CosmosFullNode) {
			crd.Spec.PodTemplate.Image = "ghcr.io/pfc-validator/terrad:v9.9.9" + digest
		},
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
		"unapproved genesis": func(crd *cosmosv1.CosmosFullNode) {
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
		"data source in empty mode": func(crd *cosmosv1.CosmosFullNode) {
			apiGroup := ""
			crd.Spec.VolumeClaimTemplate.DataSource = &corev1.TypedLocalObjectReference{APIGroup: &apiGroup, Kind: "PersistentVolumeClaim", Name: "production-data"}
		},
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
