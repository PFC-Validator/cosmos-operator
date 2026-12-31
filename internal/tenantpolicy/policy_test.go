package tenantpolicy

import (
	"strings"
	"testing"

	cosmosv1 "github.com/bryanlabs/cosmos-operator/api/v1"
	"github.com/bryanlabs/cosmos-operator/internal/kube"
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
		Namespace:                  "pledgeway-network",
		ResourceNamePrefix:         "val-",
		Replicas:                   1,
		ServiceAccountName:         "tenant-cosmos-node",
		StorageClassName:           "ssd-thin-retain",
		StorageMode:                StorageModeEmpty,
		FluxKustomizationName:      "pledgeway-network-nodes",
		FluxKustomizationNamespace: "flux-system",
		GenesisURLPrefixes: []string{
			"http://pledgeway-genesis.pledgeway-network.svc.cluster.local/genesis/",
		},
		SnapshotURLPrefixes: []string{
			"http://pledgeway-checkpoints.pledgeway-checkpoints.svc.cluster.local/snapshots/",
		},
		SnapshotMirrorURLPrefixes: []string{
			"http://pledge-snapshot-cache.pledge-snapshot-cache.svc.cluster.local/sha256/",
		},
		StateSyncRPCOrigins: map[string]struct{}{
			"https://rpc.pledge.pfc.zone:443":   {},
			"https://rpc-2.pledge.pfc.zone:443": {},
		},
		AllowedImageRepositories: map[string]struct{}{
			"ghcr.io/pfc-developer/heighliner/terra": {},
		},
		MaxStorage: resource.MustParse("250Gi"),
	}
}

func validCR() *cosmosv1.CosmosFullNode {
	retain := cosmosv1.RetentionPolicyRetain
	zero := int32(0)
	genesisURL := "http://pledgeway-genesis.pledgeway-network.svc.cluster.local/genesis/pledgeway-rehearsal-1.json"
	return &cosmosv1.CosmosFullNode{
		ObjectMeta: metav1.ObjectMeta{Name: "val-a", Namespace: "pledgeway-network"},
		Spec: cosmosv1.FullNodeSpec{
			Replicas:           1,
			Type:               cosmosv1.FullNode,
			RetentionPolicy:    &retain,
			ServiceAccountName: "tenant-cosmos-node-val-a",
			PodTemplate: cosmosv1.PodSpec{
				Image: "ghcr.io/pfc-developer/heighliner/terra:v2.22.0-2" + digest,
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
					Image:         "ghcr.io/pfc-developer/heighliner/terra:v2.22.0-2" + digest,
				}, {
					UpgradeHeight: 24080000,
					Image:         "ghcr.io/pfc-developer/heighliner/terra:v3.0.0" + digest,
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

func TestPolicyPauseRequiresExplicitPlatformEnablementAndRetain(t *testing.T) {
	crd := validCR()
	crd.Spec.Replicas = 0
	require.ErrorContains(t, testPolicy().Validate(crd), "spec.replicas must be 1")

	policy := testPolicy()
	policy.AllowPause = true
	require.NoError(t, policy.Validate(crd))

	deletePolicy := cosmosv1.RetentionPolicyDelete
	crd.Spec.RetentionPolicy = &deletePolicy
	require.ErrorContains(t, policy.Validate(crd), "spec.volumeRetentionPolicy must be Retain")
}

func TestPolicyAllowsLegacyStorageOnlyWhilePaused(t *testing.T) {
	policy := testPolicy()
	policy.AllowPause = true
	policy.StorageClassName = "ssd-persistent-block-store-retain"
	policy.PausedStorageClasses = map[string]struct{}{"ssd-thin-retain": {}}

	crd := validCR()
	crd.Spec.Replicas = 0
	require.NoError(t, policy.Validate(crd))

	crd.Spec.Replicas = 1
	require.ErrorContains(t, policy.Validate(crd), `must be active class "ssd-persistent-block-store-retain"`)

	crd.Spec.Replicas = 0
	crd.Spec.VolumeClaimTemplate.StorageClassName = "unapproved-retain"
	require.ErrorContains(t, policy.Validate(crd), `must be active class "ssd-persistent-block-store-retain"`)
}

func TestPolicyAcceptsOnlyConfiguredFluxInventoryLabels(t *testing.T) {
	crd := validCR()
	crd.Labels = map[string]string{
		kube.FluxKustomizationNameLabel:      "pledgeway-network-nodes",
		kube.FluxKustomizationNamespaceLabel: "flux-system",
	}
	require.NoError(t, testPolicy().Validate(crd))

	crd.Labels[kube.FluxKustomizationNameLabel] = "another-tenant"
	require.ErrorContains(t, testPolicy().Validate(crd), `must be "pledgeway-network-nodes"`)

	crd.Labels[kube.FluxKustomizationNameLabel] = "pledgeway-network-nodes"
	crd.Labels["tenant.example/escape"] = "true"
	require.ErrorContains(t, testPolicy().Validate(crd), `metadata.labels["tenant.example/escape"] is forbidden`)
}

func TestPolicyAcceptsTaggedDigestReference(t *testing.T) {
	crd := validCR()
	crd.Spec.PodTemplate.Image = "ghcr.io/pfc-developer/heighliner/terra:v3.0.0" + digest
	require.NoError(t, testPolicy().Validate(crd))

	crd.Spec.PodTemplate.Image = "ghcr.io/pfc-developer/heighliner/terra-evil:v3.1.0" + digest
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

func TestPolicyAcceptsSyntacticallyValidTenantPeers(t *testing.T) {
	crd := validCR()
	crd.Spec.ChainSpec.Comet.PersistentPeers = localPeer + "," + externalPeer
	require.NoError(t, testPolicy().Validate(crd))

	crd.Spec.ChainSpec.Comet.PersistentPeers = "not-a-node-id@unapproved.example.org:26656"
	require.ErrorContains(t, testPolicy().Validate(crd), "contains invalid peer")
}

func TestPolicyAcceptsOnlyBoundedStateSyncOverrides(t *testing.T) {
	crd := validCR()
	valid := `[statesync]
enable = true
rpc_servers = "https://rpc.pledge.pfc.zone,https://rpc-2.pledge.pfc.zone"
trust_height = 24075980
trust_hash = "` + strings.Repeat("A", 64) + `"
trust_period = "168h"
`
	crd.Spec.ChainSpec.Comet.TomlOverrides = &valid
	require.NoError(t, testPolicy().Validate(crd))

	tests := map[string]string{
		"unapproved host": strings.Replace(valid, "rpc-2.pledge.pfc.zone", "metadata.internal", 1),
		"wrong scheme":    strings.Replace(valid, "https://rpc-2.pledge.pfc.zone", "http://rpc-2.pledge.pfc.zone:443", 1),
		"p2p override":    valid + "\n[p2p]\npex = false\n",
		"extra state key": strings.Replace(valid, "trust_period = \"168h\"", "trust_period = \"168h\"\ntemp_dir = \"/host\"", 1),
		"one rpc server":  strings.Replace(valid, "https://rpc.pledge.pfc.zone,", "", 1),
		"disabled":        strings.Replace(valid, "enable = true", "enable = false", 1),
		"zero height":     strings.Replace(valid, "trust_height = 24075980", "trust_height = 0", 1),
		"bad hash":        strings.Replace(valid, strings.Repeat("A", 64), "bad", 1),
	}
	for name, override := range tests {
		t.Run(name, func(t *testing.T) {
			candidate := validCR()
			candidate.Spec.ChainSpec.Comet.TomlOverrides = &override
			require.Error(t, testPolicy().Validate(candidate))
		})
	}

	policy := testPolicy()
	policy.StateSyncRPCOrigins = nil
	require.ErrorContains(t, policy.Validate(crd), "state sync is not enabled by the platform")
}

func TestFromEnvFailsClosed(t *testing.T) {
	values := map[string]string{
		"OPERATOR_NAMESPACE":                    "pledgeway-network",
		"TENANT_RESOURCE_NAME_PREFIX":           "val-",
		"TENANT_REPLICAS":                       "1",
		"TENANT_ALLOW_PAUSE":                    "true",
		"TENANT_SERVICE_ACCOUNT":                "tenant-cosmos-node",
		"TENANT_STORAGE_CLASS":                  "ssd-thin-retain",
		"TENANT_PAUSED_STORAGE_CLASSES":         "ssd-legacy-retain,ssd-old-retain",
		"TENANT_STORAGE_MODE":                   "empty",
		"TENANT_SOURCE_PVC":                     "",
		"TENANT_FLUX_KUSTOMIZATION_NAME":        "pledgeway-network-nodes",
		"TENANT_FLUX_KUSTOMIZATION_NAMESPACE":   "flux-system",
		"TENANT_GENESIS_URL_PREFIXES":           "http://pledgeway-genesis.pledgeway-network.svc.cluster.local/genesis/",
		"TENANT_SNAPSHOT_URL_PREFIXES":          "http://pledgeway-checkpoints.pledgeway-checkpoints.svc.cluster.local/snapshots/",
		"TENANT_SNAPSHOT_MIRROR_URL_PREFIXES":   "http://pledge-snapshot-cache.pledge-snapshot-cache.svc.cluster.local/sha256/",
		"TENANT_ALLOW_SNAPSHOT_ORIGIN_FALLBACK": "false",
		"TENANT_STATE_SYNC_RPC_ORIGINS":         "https://rpc.pledge.pfc.zone,https://rpc-2.pledge.pfc.zone",
		"TENANT_ALLOWED_IMAGE_REPOSITORIES":     "ghcr.io/pfc-developer/heighliner/terra",
		"TENANT_MAX_STORAGE":                    "250Gi",
	}
	for key, value := range values {
		t.Setenv(key, value)
	}
	policy, err := FromEnv()
	require.NoError(t, err)
	require.Equal(t, "val-", policy.ResourceNamePrefix)
	require.Equal(t, int32(1), policy.Replicas)
	require.True(t, policy.AllowPause)
	require.Contains(t, policy.PausedStorageClasses, "ssd-legacy-retain")
	require.Contains(t, policy.AllowedImageRepositories, "ghcr.io/pfc-developer/heighliner/terra")
	require.Equal(t, []string{"http://pledgeway-checkpoints.pledgeway-checkpoints.svc.cluster.local/snapshots/"}, policy.SnapshotURLPrefixes)
	require.Equal(t, []string{"http://pledge-snapshot-cache.pledge-snapshot-cache.svc.cluster.local/sha256/"}, policy.SnapshotMirrorURLPrefixes)
	require.False(t, policy.AllowSnapshotOriginFallback)
	require.Contains(t, policy.StateSyncRPCOrigins, "https://rpc.pledge.pfc.zone:443")

	t.Setenv("TENANT_REPLICAS", "0")
	_, err = FromEnv()
	require.EqualError(t, err, "TENANT_REPLICAS must be a positive integer")

	t.Setenv("TENANT_REPLICAS", "1")
	t.Setenv("TENANT_ALLOW_PAUSE", "yes")
	_, err = FromEnv()
	require.EqualError(t, err, "TENANT_ALLOW_PAUSE must be true or false")

	t.Setenv("TENANT_ALLOW_PAUSE", "true")
	t.Setenv("TENANT_ALLOW_SNAPSHOT_ORIGIN_FALLBACK", "yes")
	_, err = FromEnv()
	require.EqualError(t, err, "TENANT_ALLOW_SNAPSHOT_ORIGIN_FALLBACK must be true or false")
	t.Setenv("TENANT_ALLOW_SNAPSHOT_ORIGIN_FALLBACK", "false")
	t.Setenv("TENANT_PAUSED_STORAGE_CLASSES", "Not-A-Storage-Class")
	_, err = FromEnv()
	require.EqualError(t, err, `TENANT_PAUSED_STORAGE_CLASSES contains invalid storage class "Not-A-Storage-Class"`)
}

func TestFromEnvRequiresSourceOnlyForPVCClone(t *testing.T) {
	for key, value := range map[string]string{
		"OPERATOR_NAMESPACE": "pledgeway-network", "TENANT_RESOURCE_NAME_PREFIX": "val-",
		"TENANT_REPLICAS": "1", "TENANT_SERVICE_ACCOUNT": "tenant-cosmos-node",
		"TENANT_STORAGE_CLASS": "ssd-thin-retain", "TENANT_STORAGE_MODE": "pvc-clone",
		"TENANT_FLUX_KUSTOMIZATION_NAME": "pledgeway-network-nodes", "TENANT_FLUX_KUSTOMIZATION_NAMESPACE": "flux-system",
		"TENANT_GENESIS_URL_PREFIXES":       "http://pledgeway-genesis.pledgeway-network.svc.cluster.local/genesis/",
		"TENANT_ALLOWED_IMAGE_REPOSITORIES": "ghcr.io/pfc-developer/heighliner/terra",
		"TENANT_MAX_STORAGE":                "250Gi",
	} {
		t.Setenv(key, value)
	}
	_, err := FromEnv()
	require.EqualError(t, err, `TENANT_SOURCE_PVC is required when TENANT_STORAGE_MODE is "pvc-clone"`)
}

func TestPolicyAllowsTenantOperationalChangesInsideEnvelope(t *testing.T) {
	crd := validCR()
	crd.Name = "val-g"
	crd.Spec.ServiceAccountName = "tenant-cosmos-node-val-g"
	crd.Spec.ChainSpec.ChainID = "pledgeway-rehearsal-2"
	crd.Spec.ChainSpec.Network = "pledgeway-next"
	crd.Spec.ChainSpec.Binary = "pledged"
	crd.Spec.ChainSpec.HomeDir = ".pledged"
	genesisURL := "http://pledgeway-genesis.pledgeway-network.svc.cluster.local/genesis/pledgeway-rehearsal-2.json"
	crd.Spec.ChainSpec.GenesisURL = &genesisURL
	crd.Spec.ChainSpec.Comet.PersistentPeers = externalPeer
	crd.Spec.ChainSpec.Versions[1].Image = "ghcr.io/pfc-developer/heighliner/terra:v3.1.0" + digest
	require.NoError(t, testPolicy().Validate(crd))
}

func TestGenesisURLPrefixRejectsAuthorityAndPathBypasses(t *testing.T) {
	tests := []string{
		"http://pledgeway-genesis.pledgeway-network.svc.cluster.local@evil.example/genesis/file.json",
		"http://pledgeway-genesis.pledgeway-network.svc.cluster.local/genesis-evil/file.json",
		"http://pledgeway-genesis.pledgeway-network.svc.cluster.local/genesis/%2e%2e/secret.json",
		"http://pledgeway-genesis.pledgeway-network.svc.cluster.local/genesis/file.json?redirect=http://169.254.169.254/",
	}
	for _, raw := range tests {
		t.Run(raw, func(t *testing.T) {
			crd := validCR()
			crd.Spec.ChainSpec.GenesisURL = &raw
			require.ErrorContains(t, testPolicy().Validate(crd), "platform-approved URL prefix")
		})
	}
}

func TestPolicyAcceptsOnlyVerifiedApprovedSnapshots(t *testing.T) {
	crd := validCR()
	url := "http://pledgeway-checkpoints.pledgeway-checkpoints.svc.cluster.local/snapshots/pledgeway-rehearsal-1/height-24074916.tar.gz"
	sha := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	crd.Spec.ChainSpec.SnapshotURL = &url
	crd.Spec.ChainSpec.SnapshotSHA256 = &sha
	require.NoError(t, testPolicy().Validate(crd))

	crd.Spec.ChainSpec.SnapshotMirrorURLs = []string{
		"http://pledge-snapshot-cache.pledge-snapshot-cache.svc.cluster.local/sha256/" + sha + "/node-data.tar.gz",
	}
	require.NoError(t, testPolicy().Validate(crd))
	crd.Spec.ChainSpec.SnapshotMirrorFallbackToOrigin = true
	require.ErrorContains(t, testPolicy().Validate(crd), "disabled by the platform")
	policy := testPolicy()
	policy.AllowSnapshotOriginFallback = true
	require.NoError(t, policy.Validate(crd))
	crd.Spec.ChainSpec.SnapshotMirrorFallbackToOrigin = false

	crd.Spec.ChainSpec.SnapshotMirrorURLs = []string{"http://unapproved.example/snapshot.tar.gz"}
	require.ErrorContains(t, testPolicy().Validate(crd), "snapshotMirrorURLs")
	crd.Spec.ChainSpec.SnapshotMirrorURLs = nil

	badURL := "http://pledgeway-checkpoints.pledgeway-checkpoints.svc.cluster.local/other/archive.tar.gz"
	crd.Spec.ChainSpec.SnapshotURL = &badURL
	require.ErrorContains(t, testPolicy().Validate(crd), "platform-approved URL prefix")

	crd.Spec.ChainSpec.SnapshotURL = &url
	badSHA := "not-a-digest"
	crd.Spec.ChainSpec.SnapshotSHA256 = &badSHA
	require.ErrorContains(t, testPolicy().Validate(crd), "lowercase SHA-256")

	crd.Spec.ChainSpec.SnapshotURL = nil
	crd.Spec.ChainSpec.SnapshotSHA256 = &sha
	require.ErrorContains(t, testPolicy().Validate(crd), "requires snapshotURL")

	crd.Spec.ChainSpec.SnapshotMirrorURLs = []string{
		"http://pledge-snapshot-cache.pledge-snapshot-cache.svc.cluster.local/sha256/" + sha + "/node-data.tar.gz",
	}
	require.ErrorContains(t, testPolicy().Validate(crd), "require snapshotURL and snapshotSHA256")
}

func TestPolicyRejectsEscapeHatches(t *testing.T) {
	tests := map[string]func(*cosmosv1.CosmosFullNode){
		"wrong namespace":     func(crd *cosmosv1.CosmosFullNode) { crd.Namespace = "production" },
		"wrong resource name": func(crd *cosmosv1.CosmosFullNode) { crd.Name = "node-a" },
		"wrong replica count": func(crd *cosmosv1.CosmosFullNode) { crd.Spec.Replicas = 2 },
		"unsafe network":      func(crd *cosmosv1.CosmosFullNode) { crd.Spec.ChainSpec.Network = "../../production" },
		"metadata labels":     func(crd *cosmosv1.CosmosFullNode) { crd.Labels = map[string]string{"app.kubernetes.io/name": "spoof"} },
		"metadata annotations": func(crd *cosmosv1.CosmosFullNode) {
			crd.Annotations = map[string]string{"cosmos.bryanlabs.net/external-address-host": "evil"}
		},
		"sentry":                 func(crd *cosmosv1.CosmosFullNode) { crd.Spec.Type = cosmosv1.Sentry },
		"tenant service account": func(crd *cosmosv1.CosmosFullNode) { crd.Spec.ServiceAccountName = "admin" },
		"mutable tag":            func(crd *cosmosv1.CosmosFullNode) { crd.Spec.PodTemplate.Image = "ghcr.io/pfc-validator/terrad:latest" },
		"unapproved image": func(crd *cosmosv1.CosmosFullNode) {
			crd.Spec.PodTemplate.Image = "ghcr.io/other/terrad:v9.9.9" + digest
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
			value := "http://pledgeway-genesis.pledgeway-network.svc.cluster.local/genesis-evil/file.json"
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

func TestTenantAccountIsBoundToCR(t *testing.T) {
	for _, name := range []string{"tenant-cosmos-node", "tenant-cosmos-node-val-b"} {
		crd := validCR()
		crd.Spec.ServiceAccountName = name
		require.ErrorContains(t, testPolicy().Validate(crd), "spec.serviceAccountName")
	}
}
