// Package tenantpolicy validates the deliberately small CosmosFullNode surface
// exposed by a namespace-scoped tenant operator. The policy is configured on
// the operator Deployment, which is platform-owned; tenant-authored CRs cannot
// expand it.
package tenantpolicy

import (
	"fmt"
	"net"
	"os"
	"sort"
	"strconv"
	"strings"

	cosmosv1 "github.com/bryanlabs/cosmos-operator/api/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

// Policy is the platform-owned allowlist for a bounded set of tenant-managed full nodes.
type Policy struct {
	Namespace          string
	ResourceNames      map[string]struct{}
	Replicas           int32
	ServiceAccountName string
	StorageClassName   string
	StorageMode        string
	SourcePVCName      string
	ChainID            string
	Network            string
	Binary             string
	HomeDir            string
	GenesisURL         string
	AllowedImages      map[string]struct{}
	AllowedPeers       map[string]struct{}
	MaxStorage         resource.Quantity
}

const (
	StorageModeEmpty    = "empty"
	StorageModePVCClone = "pvc-clone"
)

// FromEnv builds a fail-closed policy from the tenant operator Deployment.
func FromEnv() (Policy, error) {
	values := map[string]string{
		"OPERATOR_NAMESPACE":              os.Getenv("OPERATOR_NAMESPACE"),
		"TENANT_RESOURCE_NAMES":           os.Getenv("TENANT_RESOURCE_NAMES"),
		"TENANT_REPLICAS":                 os.Getenv("TENANT_REPLICAS"),
		"TENANT_SERVICE_ACCOUNT":          os.Getenv("TENANT_SERVICE_ACCOUNT"),
		"TENANT_STORAGE_CLASS":            os.Getenv("TENANT_STORAGE_CLASS"),
		"TENANT_STORAGE_MODE":             os.Getenv("TENANT_STORAGE_MODE"),
		"TENANT_SOURCE_PVC":               os.Getenv("TENANT_SOURCE_PVC"),
		"TENANT_CHAIN_ID":                 os.Getenv("TENANT_CHAIN_ID"),
		"TENANT_NETWORK":                  os.Getenv("TENANT_NETWORK"),
		"TENANT_BINARY":                   os.Getenv("TENANT_BINARY"),
		"TENANT_HOME_DIR":                 os.Getenv("TENANT_HOME_DIR"),
		"TENANT_GENESIS_URL":              os.Getenv("TENANT_GENESIS_URL"),
		"TENANT_ALLOWED_IMAGES":           os.Getenv("TENANT_ALLOWED_IMAGES"),
		"TENANT_ALLOWED_PERSISTENT_PEERS": os.Getenv("TENANT_ALLOWED_PERSISTENT_PEERS"),
		"TENANT_MAX_STORAGE":              os.Getenv("TENANT_MAX_STORAGE"),
	}
	for _, key := range []string{
		"OPERATOR_NAMESPACE", "TENANT_RESOURCE_NAMES", "TENANT_REPLICAS",
		"TENANT_SERVICE_ACCOUNT", "TENANT_STORAGE_CLASS", "TENANT_STORAGE_MODE",
		"TENANT_CHAIN_ID", "TENANT_NETWORK", "TENANT_BINARY", "TENANT_HOME_DIR",
		"TENANT_GENESIS_URL", "TENANT_ALLOWED_IMAGES", "TENANT_MAX_STORAGE",
	} {
		value := values[key]
		if strings.TrimSpace(value) == "" {
			return Policy{}, fmt.Errorf("%s is required in tenant mode", key)
		}
	}

	replicas, err := strconv.ParseInt(values["TENANT_REPLICAS"], 10, 32)
	if err != nil || replicas <= 0 {
		return Policy{}, fmt.Errorf("TENANT_REPLICAS must be a positive integer")
	}

	storageMode := values["TENANT_STORAGE_MODE"]
	if storageMode != StorageModeEmpty && storageMode != StorageModePVCClone {
		return Policy{}, fmt.Errorf("TENANT_STORAGE_MODE must be %q or %q", StorageModeEmpty, StorageModePVCClone)
	}
	if storageMode == StorageModePVCClone && strings.TrimSpace(values["TENANT_SOURCE_PVC"]) == "" {
		return Policy{}, fmt.Errorf("TENANT_SOURCE_PVC is required when TENANT_STORAGE_MODE is %q", StorageModePVCClone)
	}
	if storageMode == StorageModeEmpty && strings.TrimSpace(values["TENANT_SOURCE_PVC"]) != "" {
		return Policy{}, fmt.Errorf("TENANT_SOURCE_PVC must be empty when TENANT_STORAGE_MODE is %q", StorageModeEmpty)
	}

	maxStorage, err := resource.ParseQuantity(values["TENANT_MAX_STORAGE"])
	if err != nil || maxStorage.Sign() <= 0 {
		return Policy{}, fmt.Errorf("TENANT_MAX_STORAGE must be a positive Kubernetes quantity")
	}

	images, err := parseImages(values["TENANT_ALLOWED_IMAGES"])
	if err != nil {
		return Policy{}, err
	}
	resourceNames, err := parseNames(values["TENANT_RESOURCE_NAMES"])
	if err != nil {
		return Policy{}, err
	}
	allowedPeers, err := parsePersistentPeers(values["TENANT_ALLOWED_PERSISTENT_PEERS"])
	if err != nil {
		return Policy{}, err
	}
	return Policy{
		Namespace:          values["OPERATOR_NAMESPACE"],
		ResourceNames:      resourceNames,
		Replicas:           int32(replicas),
		ServiceAccountName: values["TENANT_SERVICE_ACCOUNT"],
		StorageClassName:   values["TENANT_STORAGE_CLASS"],
		StorageMode:        storageMode,
		SourcePVCName:      values["TENANT_SOURCE_PVC"],
		ChainID:            values["TENANT_CHAIN_ID"],
		Network:            values["TENANT_NETWORK"],
		Binary:             values["TENANT_BINARY"],
		HomeDir:            values["TENANT_HOME_DIR"],
		GenesisURL:         values["TENANT_GENESIS_URL"],
		AllowedImages:      images,
		AllowedPeers:       allowedPeers,
		MaxStorage:         maxStorage,
	}, nil
}

func parseNames(raw string) (map[string]struct{}, error) {
	result := map[string]struct{}{}
	for _, value := range strings.Split(raw, ",") {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if strings.ContainsAny(value, " /@\t\r\n") {
			return nil, fmt.Errorf("TENANT_RESOURCE_NAMES contains invalid name %q", value)
		}
		result[value] = struct{}{}
	}
	if len(result) == 0 {
		return nil, fmt.Errorf("TENANT_RESOURCE_NAMES must contain at least one name")
	}
	return result, nil
}

func parseImages(raw string) (map[string]struct{}, error) {
	result := map[string]struct{}{}
	for _, value := range strings.Split(raw, ",") {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if err := validateDigestReference(value); err != nil {
			return nil, fmt.Errorf("TENANT_ALLOWED_IMAGES contains invalid image %q: %w", value, err)
		}
		result[value] = struct{}{}
	}
	if len(result) == 0 {
		return nil, fmt.Errorf("TENANT_ALLOWED_IMAGES must contain at least one digest-pinned image")
	}
	return result, nil
}

func validateDigestReference(image string) error {
	parts := strings.Split(image, "@sha256:")
	if len(parts) != 2 || parts[0] == "" || len(parts[1]) != 64 || strings.Trim(parts[1], "0123456789abcdef") != "" {
		return fmt.Errorf("must be pinned by a lowercase sha256 digest")
	}
	if strings.ContainsAny(image, " \t\r\n,") {
		return fmt.Errorf("contains whitespace or a comma")
	}
	return nil
}

func parsePersistentPeers(raw string) (map[string]struct{}, error) {
	result := map[string]struct{}{}
	for _, peer := range strings.Split(raw, ",") {
		peer = strings.TrimSpace(peer)
		if peer == "" {
			continue
		}
		if err := validatePersistentPeer(peer); err != nil {
			return nil, fmt.Errorf("TENANT_ALLOWED_PERSISTENT_PEERS contains invalid peer %q: %w", peer, err)
		}
		result[peer] = struct{}{}
	}
	return result, nil
}

func validatePersistentPeer(peer string) error {
	parts := strings.Split(peer, "@")
	if len(parts) != 2 || len(parts[0]) != 40 || strings.Trim(parts[0], "0123456789abcdef") != "" {
		return fmt.Errorf("must start with a 40-character lowercase node ID")
	}
	host, port, err := net.SplitHostPort(parts[1])
	if err != nil || host == "" || port == "" {
		return fmt.Errorf("must contain a host and port")
	}
	portNumber, err := strconv.Atoi(port)
	if err != nil || portNumber < 1 || portNumber > 65535 {
		return fmt.Errorf("must contain a numeric port from 1 to 65535")
	}
	return nil
}

// Validate rejects any capability outside the tenant contract. It is called
// before reconciliation creates or updates child resources.
func (p Policy) Validate(crd *cosmosv1.CosmosFullNode) error {
	var violations []string
	reject := func(condition bool, message string) {
		if condition {
			violations = append(violations, message)
		}
	}

	reject(crd.Namespace != p.Namespace, fmt.Sprintf("metadata.namespace must be %q", p.Namespace))
	_, allowedName := p.ResourceNames[crd.Name]
	reject(!allowedName, fmt.Sprintf("metadata.name %q is not in the platform allowlist", crd.Name))
	reject(len(crd.Labels) != 0, "metadata.labels is forbidden")
	reject(len(crd.Annotations) != 0, "metadata.annotations is forbidden")
	reject(crd.Spec.Replicas != p.Replicas, fmt.Sprintf("spec.replicas must be %d", p.Replicas))
	reject(crd.Spec.Ordinals.Start != 0, "spec.ordinals.start must be 0")
	reject(crd.Spec.Type != cosmosv1.FullNode, "spec.type must be FullNode")
	reject(crd.Spec.RetentionPolicy == nil || *crd.Spec.RetentionPolicy != cosmosv1.RetentionPolicyRetain,
		"spec.volumeRetentionPolicy must be Retain")
	reject(crd.Spec.ServiceAccountName != p.ServiceAccountName,
		fmt.Sprintf("spec.serviceAccountName must be %q", p.ServiceAccountName))
	reject(len(crd.Spec.AdditionalVersionedPods) != 0, "spec.additionalVersionedPods is forbidden")
	reject(len(crd.Spec.InstanceOverrides) != 0, "spec.instanceOverrides is forbidden")
	reject(crd.Spec.SelfHeal != nil, "spec.selfHeal is forbidden")
	reject(crd.Spec.InjectedImages != nil, "spec.injectedImages is forbidden")

	p.validatePodTemplate(crd.Spec.PodTemplate, &violations)
	p.validateChain(crd.Spec.ChainSpec, &violations)
	p.validateService(crd.Spec.Service, &violations)
	p.validatePVC(crd.Spec.VolumeClaimTemplate, &violations)

	if len(violations) == 0 {
		return nil
	}
	sort.Strings(violations)
	return fmt.Errorf("tenant policy violations: %s", strings.Join(violations, "; "))
}

func (p Policy) validatePodTemplate(spec cosmosv1.PodSpec, violations *[]string) {
	p.rejectImage(spec.Image, "spec.podTemplate.image", violations)
	reject := appendViolation(violations)
	reject(len(spec.Metadata.Labels) != 0 || len(spec.Metadata.Annotations) != 0, "spec.podTemplate.metadata is forbidden")
	reject(len(spec.ImagePullSecrets) != 0, "spec.podTemplate.imagePullSecrets is forbidden; configure the runtime ServiceAccount")
	reject(len(spec.NodeSelector) != 0, "spec.podTemplate.nodeSelector is forbidden")
	reject(spec.Affinity != nil, "spec.podTemplate.affinity is forbidden")
	reject(len(spec.Tolerations) != 0, "spec.podTemplate.tolerations is forbidden")
	reject(spec.PriorityClassName != "" || spec.Priority != nil, "spec.podTemplate priority controls are forbidden")
	reject(len(spec.Volumes) != 0, "spec.podTemplate.volumes is forbidden")
	reject(len(spec.InitContainers) != 0, "spec.podTemplate.initContainers is forbidden")
	reject(len(spec.Containers) != 0, "spec.podTemplate.containers is forbidden")
	reject(spec.TerminationGracePeriodSeconds != nil && (*spec.TerminationGracePeriodSeconds < 1 || *spec.TerminationGracePeriodSeconds > 60),
		"spec.podTemplate.terminationGracePeriodSeconds must be between 1 and 60")
	for _, name := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory, corev1.ResourceEphemeralStorage} {
		request, hasRequest := spec.Resources.Requests[name]
		limit, hasLimit := spec.Resources.Limits[name]
		reject(!hasRequest || request.Sign() <= 0, fmt.Sprintf("spec.podTemplate.resources.requests.%s must be positive", name))
		reject(!hasLimit || limit.Sign() <= 0, fmt.Sprintf("spec.podTemplate.resources.limits.%s must be positive", name))
	}
}

func (p Policy) validateChain(spec cosmosv1.ChainSpec, violations *[]string) {
	reject := appendViolation(violations)
	reject(spec.ChainID != p.ChainID, fmt.Sprintf("spec.chain.chainID must be %q", p.ChainID))
	reject(spec.Network != p.Network, fmt.Sprintf("spec.chain.network must be %q", p.Network))
	reject(spec.Binary != p.Binary, fmt.Sprintf("spec.chain.binary must be %q", p.Binary))
	reject(spec.HomeDir != p.HomeDir, fmt.Sprintf("spec.chain.homeDir must be %q", p.HomeDir))
	reject(spec.AddrbookURL != nil || spec.AddrbookScript != nil, "spec.chain addrbook download and scripts are forbidden")
	reject(spec.GenesisURL == nil || *spec.GenesisURL != p.GenesisURL,
		fmt.Sprintf("spec.chain.genesisURL must be the platform-approved URL %q", p.GenesisURL))
	reject(spec.GenesisScript != nil, "spec.chain.genesisScript is forbidden")
	reject(spec.SnapshotURL != nil || spec.SnapshotScript != nil, "spec.chain snapshot downloads and scripts are forbidden")
	reject(len(spec.AdditionalInitArgs) != 0, "spec.chain.additionalInitArgs is forbidden")
	reject(len(spec.AdditionalStartArgs) != 0, "spec.chain.additionalStartArgs is forbidden")
	reject(spec.PrivvalSleepSeconds != nil, "spec.chain.privvalSleepSeconds is forbidden")
	reject(spec.Comet.P2PListenAddress != "", "spec.chain.config.p2pListenAddress is platform controlled")
	reject(spec.Comet.RPCListenAddress != "", "spec.chain.config.rpcListenAddress is platform controlled")
	p.validatePersistentPeers(spec.Comet.PersistentPeers, violations)
	reject(spec.Comet.Seeds != "" || spec.Comet.PrivatePeerIDs != "" || spec.Comet.UnconditionalPeerIDs != "",
		"spec.chain.config seeds and peer ID overrides are forbidden")
	reject(spec.Comet.MaxInboundPeers != nil || spec.Comet.MaxOutboundPeers != nil, "spec.chain.config peer limits are platform controlled")
	reject(len(spec.Comet.CorsAllowedOrigins) != 0, "spec.chain.config.corsAllowedOrigins is forbidden")
	reject(spec.Comet.TomlOverrides != nil, "spec.chain.config.overrides is forbidden")
	reject(spec.App.APIEnableUnsafeCORS || spec.App.GRPCWebEnableUnsafeCORS, "spec.chain.app unsafe CORS is forbidden")
	reject(spec.App.TomlOverrides != nil, "spec.chain.app.overrides is forbidden")
	lastHeight := uint64(0)
	for i, version := range spec.Versions {
		p.rejectImage(version.Image, fmt.Sprintf("spec.chain.versions[%d].image", i), violations)
		reject(i == 0 && version.UpgradeHeight != 0,
			"spec.chain.versions must start at height 0 so restored data selects a defined image")
		reject(len(version.InitContainers) != 0 || len(version.Containers) != 0,
			fmt.Sprintf("spec.chain.versions[%d] container overrides are forbidden", i))
		reject(i > 0 && version.UpgradeHeight <= lastHeight,
			"spec.chain.versions upgrade heights must be strictly increasing")
		lastHeight = version.UpgradeHeight
	}
}

func (p Policy) validatePersistentPeers(raw string, violations *[]string) {
	if raw == "" {
		return
	}
	for _, peer := range strings.Split(raw, ",") {
		peer = strings.TrimSpace(peer)
		if err := validatePersistentPeer(peer); err != nil {
			*violations = append(*violations, fmt.Sprintf("spec.chain.config.peers contains invalid peer %q", peer))
			continue
		}
		if _, allowed := p.AllowedPeers[peer]; !allowed {
			*violations = append(*violations, fmt.Sprintf("spec.chain.config.peers contains non-allowlisted peer %q", peer))
		}
	}
}

func (p Policy) validateService(spec cosmosv1.ServiceSpec, violations *[]string) {
	reject := appendViolation(violations)
	reject(spec.MaxP2PExternalAddresses == nil || *spec.MaxP2PExternalAddresses != 0,
		"spec.service.maxP2PExternalAddresses must be 0")
	reject(spec.ClusterDomain != nil, "spec.service.clusterDomain is forbidden")
	for name, template := range map[string]cosmosv1.ServiceOverridesSpec{"p2pTemplate": spec.P2PTemplate, "rpcTemplate": spec.RPCTemplate} {
		reject(len(template.Metadata.Labels) != 0 || len(template.Metadata.Annotations) != 0,
			fmt.Sprintf("spec.service.%s.metadata is forbidden", name))
		reject(template.Type != nil && *template.Type != corev1.ServiceTypeClusterIP,
			fmt.Sprintf("spec.service.%s.type must be ClusterIP", name))
		reject(template.ClusterIP != nil || len(template.Ports) != 0 || template.ExternalTrafficPolicy != nil,
			fmt.Sprintf("spec.service.%s networking overrides are forbidden", name))
	}
}

func (p Policy) validatePVC(spec cosmosv1.PersistentVolumeClaimSpec, violations *[]string) {
	reject := appendViolation(violations)
	reject(len(spec.Metadata.Labels) != 0 || len(spec.Metadata.Annotations) != 0, "spec.volumeClaimTemplate.metadata is forbidden")
	reject(spec.StorageClassName != p.StorageClassName,
		fmt.Sprintf("spec.volumeClaimTemplate.storageClassName must be %q", p.StorageClassName))
	requested, ok := spec.Resources.Requests[corev1.ResourceStorage]
	reject(!ok || requested.Sign() <= 0, "spec.volumeClaimTemplate.resources.requests.storage must be positive")
	reject(ok && requested.Cmp(p.MaxStorage) > 0,
		fmt.Sprintf("spec.volumeClaimTemplate storage exceeds maximum %s", p.MaxStorage.String()))
	reject(len(spec.Resources.Limits) != 0, "spec.volumeClaimTemplate.resources.limits is forbidden")
	reject(len(spec.AccessModes) != 1 || spec.AccessModes[0] != corev1.ReadWriteOnce,
		"spec.volumeClaimTemplate.accessModes must be exactly [ReadWriteOnce]")
	reject(spec.VolumeMode != nil && *spec.VolumeMode != corev1.PersistentVolumeFilesystem,
		"spec.volumeClaimTemplate.volumeMode must be Filesystem")
	reject(spec.AutoDataSource != nil, "spec.volumeClaimTemplate.autoDataSource is forbidden")
	switch p.StorageMode {
	case StorageModeEmpty:
		reject(spec.DataSource != nil, "spec.volumeClaimTemplate.dataSource is forbidden in empty storage mode")
	case StorageModePVCClone:
		if spec.DataSource == nil {
			reject(true, "spec.volumeClaimTemplate.dataSource must reference the approved source PVC")
		} else {
			reject(spec.DataSource.Name != p.SourcePVCName || spec.DataSource.Kind != "PersistentVolumeClaim" ||
				spec.DataSource.APIGroup == nil || *spec.DataSource.APIGroup != "",
				"spec.volumeClaimTemplate.dataSource must be a core PersistentVolumeClaim reference to the approved source PVC")
		}
	}
}

func (p Policy) rejectImage(image, field string, violations *[]string) {
	if err := validateDigestReference(image); err != nil {
		*violations = append(*violations, field+" "+err.Error())
		return
	}
	if _, ok := p.AllowedImages[image]; !ok {
		*violations = append(*violations, fmt.Sprintf("%s image %q is not in the platform allowlist", field, image))
	}
}

func appendViolation(violations *[]string) func(bool, string) {
	return func(condition bool, message string) {
		if condition {
			*violations = append(*violations, message)
		}
	}
}
