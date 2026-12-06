// Package tenantpolicy validates the deliberately small CosmosFullNode surface
// exposed by a namespace-scoped tenant operator. The policy is configured on
// the operator Deployment, which is platform-owned; tenant-authored CRs cannot
// expand it.
package tenantpolicy

import (
	"fmt"
	"os"
	"sort"
	"strings"

	cosmosv1 "github.com/bryanlabs/cosmos-operator/api/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

// Policy is the platform-owned allowlist for one tenant-managed full node.
type Policy struct {
	Namespace                string
	ResourceName             string
	ServiceAccountName       string
	StorageClassName         string
	SourcePVCName            string
	ChainID                  string
	Binary                   string
	HomeDir                  string
	AllowedImageRepositories map[string]struct{}
	MaxStorage               resource.Quantity
}

// FromEnv builds a fail-closed policy from the tenant operator Deployment.
func FromEnv() (Policy, error) {
	values := map[string]string{
		"OPERATOR_NAMESPACE":                os.Getenv("OPERATOR_NAMESPACE"),
		"TENANT_RESOURCE_NAME":              os.Getenv("TENANT_RESOURCE_NAME"),
		"TENANT_SERVICE_ACCOUNT":            os.Getenv("TENANT_SERVICE_ACCOUNT"),
		"TENANT_STORAGE_CLASS":              os.Getenv("TENANT_STORAGE_CLASS"),
		"TENANT_SOURCE_PVC":                 os.Getenv("TENANT_SOURCE_PVC"),
		"TENANT_CHAIN_ID":                   os.Getenv("TENANT_CHAIN_ID"),
		"TENANT_BINARY":                     os.Getenv("TENANT_BINARY"),
		"TENANT_HOME_DIR":                   os.Getenv("TENANT_HOME_DIR"),
		"TENANT_ALLOWED_IMAGE_REPOSITORIES": os.Getenv("TENANT_ALLOWED_IMAGE_REPOSITORIES"),
		"TENANT_MAX_STORAGE":                os.Getenv("TENANT_MAX_STORAGE"),
	}
	for key, value := range values {
		if strings.TrimSpace(value) == "" {
			return Policy{}, fmt.Errorf("%s is required in tenant mode", key)
		}
	}

	maxStorage, err := resource.ParseQuantity(values["TENANT_MAX_STORAGE"])
	if err != nil || maxStorage.Sign() <= 0 {
		return Policy{}, fmt.Errorf("TENANT_MAX_STORAGE must be a positive Kubernetes quantity")
	}

	images, err := parseSet(values["TENANT_ALLOWED_IMAGE_REPOSITORIES"], "TENANT_ALLOWED_IMAGE_REPOSITORIES")
	if err != nil {
		return Policy{}, err
	}
	return Policy{
		Namespace:                values["OPERATOR_NAMESPACE"],
		ResourceName:             values["TENANT_RESOURCE_NAME"],
		ServiceAccountName:       values["TENANT_SERVICE_ACCOUNT"],
		StorageClassName:         values["TENANT_STORAGE_CLASS"],
		SourcePVCName:            values["TENANT_SOURCE_PVC"],
		ChainID:                  values["TENANT_CHAIN_ID"],
		Binary:                   values["TENANT_BINARY"],
		HomeDir:                  values["TENANT_HOME_DIR"],
		AllowedImageRepositories: images,
		MaxStorage:               maxStorage,
	}, nil
}

func parseSet(raw, envName string) (map[string]struct{}, error) {
	result := map[string]struct{}{}
	for _, value := range strings.Split(raw, ",") {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if strings.Contains(value, "@") || strings.Contains(value, " ") {
			return nil, fmt.Errorf("%s contains invalid repository %q", envName, value)
		}
		result[strings.TrimSuffix(value, "/")] = struct{}{}
	}
	if len(result) == 0 {
		return nil, fmt.Errorf("%s must contain at least one repository", envName)
	}
	return result, nil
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
	reject(crd.Name != p.ResourceName, fmt.Sprintf("metadata.name must be %q", p.ResourceName))
	reject(crd.Spec.Replicas != 1, "spec.replicas must be 1")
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
	reject(spec.Binary != p.Binary, fmt.Sprintf("spec.chain.binary must be %q", p.Binary))
	reject(spec.HomeDir != p.HomeDir, fmt.Sprintf("spec.chain.homeDir must be %q", p.HomeDir))
	reject(spec.AddrbookURL != nil || spec.AddrbookScript != nil, "spec.chain addrbook download and scripts are forbidden")
	reject(spec.GenesisURL != nil || spec.GenesisScript != nil, "spec.chain genesis download and scripts are forbidden; use the approved source PVC")
	reject(spec.SnapshotURL != nil || spec.SnapshotScript != nil, "spec.chain snapshot download and scripts are forbidden; use the approved source PVC")
	reject(len(spec.AdditionalInitArgs) != 0, "spec.chain.additionalInitArgs is forbidden")
	reject(len(spec.AdditionalStartArgs) != 0, "spec.chain.additionalStartArgs is forbidden")
	reject(spec.PrivvalSleepSeconds != nil, "spec.chain.privvalSleepSeconds is forbidden")
	reject(spec.Comet.PersistentPeers != "" || spec.Comet.Seeds != "" || spec.Comet.PrivatePeerIDs != "" || spec.Comet.UnconditionalPeerIDs != "",
		"spec.chain.config peer and seed configuration is forbidden")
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
	if spec.DataSource == nil {
		reject(true, "spec.volumeClaimTemplate.dataSource must reference the approved source PVC")
	} else {
		reject(spec.DataSource.Name != p.SourcePVCName || spec.DataSource.Kind != "PersistentVolumeClaim" ||
			spec.DataSource.APIGroup == nil || *spec.DataSource.APIGroup != "",
			"spec.volumeClaimTemplate.dataSource must be a core PersistentVolumeClaim reference to the approved source PVC")
	}
}

func (p Policy) rejectImage(image, field string, violations *[]string) {
	parts := strings.Split(image, "@sha256:")
	if len(parts) != 2 || len(parts[1]) != 64 || strings.Trim(parts[1], "0123456789abcdef") != "" {
		*violations = append(*violations, field+" must be pinned by a lowercase sha256 digest")
		return
	}
	// A digest reference may carry a tag ("repo:tag@sha256:..."). The runtime ignores
	// the tag when a digest is present, so match the allowlist on the bare repository.
	repo := parts[0]
	if colon := strings.LastIndex(repo, ":"); colon > strings.LastIndex(repo, "/") {
		repo = repo[:colon]
	}
	if _, ok := p.AllowedImageRepositories[repo]; !ok {
		*violations = append(*violations, fmt.Sprintf("%s repository %q is not allowed", field, repo))
	}
}

func appendViolation(violations *[]string) func(bool, string) {
	return func(condition bool, message string) {
		if condition {
			*violations = append(*violations, message)
		}
	}
}
