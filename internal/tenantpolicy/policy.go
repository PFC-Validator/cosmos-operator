// Package tenantpolicy validates the deliberately small CosmosFullNode surface
// exposed by a namespace-scoped tenant operator. The policy is configured on
// the operator Deployment, which is platform-owned; tenant-authored CRs cannot
// expand it.
package tenantpolicy

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
	cosmosv1 "github.com/bryanlabs/cosmos-operator/api/v1"
	"github.com/bryanlabs/cosmos-operator/internal/kube"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

// Policy is the platform-owned allowlist for a bounded set of tenant-managed full nodes.
type Policy struct {
	Namespace                   string
	ResourceNamePrefix          string
	Replicas                    int32
	AllowPause                  bool
	ServiceAccountName          string
	StorageClassName            string
	PausedStorageClasses        map[string]struct{}
	StorageMode                 string
	SourcePVCName               string
	FluxKustomizationName       string
	FluxKustomizationNamespace  string
	GenesisURLPrefixes          []string
	SnapshotURLPrefixes         []string
	SnapshotMirrorURLPrefixes   []string
	AllowSnapshotOriginFallback bool
	StateSyncRPCOrigins         map[string]struct{}
	AllowedImageRepositories    map[string]struct{}
	MaxStorage                  resource.Quantity
}

const (
	StorageModeEmpty    = "empty"
	StorageModePVCClone = "pvc-clone"
)

// FromEnv builds a fail-closed policy from the tenant operator Deployment.
func FromEnv() (Policy, error) {
	values := map[string]string{
		"OPERATOR_NAMESPACE":                    os.Getenv("OPERATOR_NAMESPACE"),
		"TENANT_RESOURCE_NAME_PREFIX":           os.Getenv("TENANT_RESOURCE_NAME_PREFIX"),
		"TENANT_REPLICAS":                       os.Getenv("TENANT_REPLICAS"),
		"TENANT_ALLOW_PAUSE":                    os.Getenv("TENANT_ALLOW_PAUSE"),
		"TENANT_SERVICE_ACCOUNT":                os.Getenv("TENANT_SERVICE_ACCOUNT"),
		"TENANT_STORAGE_CLASS":                  os.Getenv("TENANT_STORAGE_CLASS"),
		"TENANT_PAUSED_STORAGE_CLASSES":         os.Getenv("TENANT_PAUSED_STORAGE_CLASSES"),
		"TENANT_STORAGE_MODE":                   os.Getenv("TENANT_STORAGE_MODE"),
		"TENANT_SOURCE_PVC":                     os.Getenv("TENANT_SOURCE_PVC"),
		"TENANT_FLUX_KUSTOMIZATION_NAME":        os.Getenv("TENANT_FLUX_KUSTOMIZATION_NAME"),
		"TENANT_FLUX_KUSTOMIZATION_NAMESPACE":   os.Getenv("TENANT_FLUX_KUSTOMIZATION_NAMESPACE"),
		"TENANT_GENESIS_URL_PREFIXES":           os.Getenv("TENANT_GENESIS_URL_PREFIXES"),
		"TENANT_SNAPSHOT_URL_PREFIXES":          os.Getenv("TENANT_SNAPSHOT_URL_PREFIXES"),
		"TENANT_SNAPSHOT_MIRROR_URL_PREFIXES":   os.Getenv("TENANT_SNAPSHOT_MIRROR_URL_PREFIXES"),
		"TENANT_ALLOW_SNAPSHOT_ORIGIN_FALLBACK": os.Getenv("TENANT_ALLOW_SNAPSHOT_ORIGIN_FALLBACK"),
		"TENANT_STATE_SYNC_RPC_ORIGINS":         os.Getenv("TENANT_STATE_SYNC_RPC_ORIGINS"),
		"TENANT_ALLOWED_IMAGE_REPOSITORIES":     os.Getenv("TENANT_ALLOWED_IMAGE_REPOSITORIES"),
		"TENANT_MAX_STORAGE":                    os.Getenv("TENANT_MAX_STORAGE"),
	}
	for _, key := range []string{
		"OPERATOR_NAMESPACE", "TENANT_RESOURCE_NAME_PREFIX", "TENANT_REPLICAS",
		"TENANT_SERVICE_ACCOUNT", "TENANT_STORAGE_CLASS", "TENANT_STORAGE_MODE",
		"TENANT_FLUX_KUSTOMIZATION_NAME", "TENANT_FLUX_KUSTOMIZATION_NAMESPACE",
		"TENANT_GENESIS_URL_PREFIXES", "TENANT_ALLOWED_IMAGE_REPOSITORIES", "TENANT_MAX_STORAGE",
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
	allowPause := false
	switch values["TENANT_ALLOW_PAUSE"] {
	case "", "false":
	case "true":
		allowPause = true
	default:
		return Policy{}, fmt.Errorf("TENANT_ALLOW_PAUSE must be true or false")
	}
	allowSnapshotOriginFallback := false
	switch values["TENANT_ALLOW_SNAPSHOT_ORIGIN_FALLBACK"] {
	case "", "false":
	case "true":
		allowSnapshotOriginFallback = true
	default:
		return Policy{}, fmt.Errorf("TENANT_ALLOW_SNAPSHOT_ORIGIN_FALLBACK must be true or false")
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
	pausedStorageClasses, err := parsePausedStorageClasses(values["TENANT_PAUSED_STORAGE_CLASSES"])
	if err != nil {
		return Policy{}, err
	}

	maxStorage, err := resource.ParseQuantity(values["TENANT_MAX_STORAGE"])
	if err != nil || maxStorage.Sign() <= 0 {
		return Policy{}, fmt.Errorf("TENANT_MAX_STORAGE must be a positive Kubernetes quantity")
	}

	imageRepositories, err := parseImageRepositories(values["TENANT_ALLOWED_IMAGE_REPOSITORIES"])
	if err != nil {
		return Policy{}, err
	}
	genesisURLPrefixes, err := parseGenesisURLPrefixes(values["TENANT_GENESIS_URL_PREFIXES"])
	if err != nil {
		return Policy{}, err
	}
	snapshotURLPrefixes, err := parseSnapshotURLPrefixes(values["TENANT_SNAPSHOT_URL_PREFIXES"])
	if err != nil {
		return Policy{}, err
	}
	snapshotMirrorURLPrefixes, err := parseSnapshotMirrorURLPrefixes(values["TENANT_SNAPSHOT_MIRROR_URL_PREFIXES"])
	if err != nil {
		return Policy{}, err
	}
	stateSyncRPCOrigins, err := parseStateSyncRPCOrigins(values["TENANT_STATE_SYNC_RPC_ORIGINS"])
	if err != nil {
		return Policy{}, err
	}
	resourceNamePrefix := strings.TrimSpace(values["TENANT_RESOURCE_NAME_PREFIX"])
	if err := validateResourceNamePrefix(resourceNamePrefix); err != nil {
		return Policy{}, err
	}
	return Policy{
		Namespace:                   values["OPERATOR_NAMESPACE"],
		ResourceNamePrefix:          resourceNamePrefix,
		Replicas:                    int32(replicas),
		AllowPause:                  allowPause,
		ServiceAccountName:          values["TENANT_SERVICE_ACCOUNT"],
		StorageClassName:            values["TENANT_STORAGE_CLASS"],
		PausedStorageClasses:        pausedStorageClasses,
		StorageMode:                 storageMode,
		SourcePVCName:               values["TENANT_SOURCE_PVC"],
		FluxKustomizationName:       values["TENANT_FLUX_KUSTOMIZATION_NAME"],
		FluxKustomizationNamespace:  values["TENANT_FLUX_KUSTOMIZATION_NAMESPACE"],
		GenesisURLPrefixes:          genesisURLPrefixes,
		SnapshotURLPrefixes:         snapshotURLPrefixes,
		SnapshotMirrorURLPrefixes:   snapshotMirrorURLPrefixes,
		AllowSnapshotOriginFallback: allowSnapshotOriginFallback,
		StateSyncRPCOrigins:         stateSyncRPCOrigins,
		AllowedImageRepositories:    imageRepositories,
		MaxStorage:                  maxStorage,
	}, nil
}

func parsePausedStorageClasses(raw string) (map[string]struct{}, error) {
	result := map[string]struct{}{}
	for _, value := range strings.Split(raw, ",") {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if value != strings.ToLower(value) || !safeToken(value, false) {
			return nil, fmt.Errorf("TENANT_PAUSED_STORAGE_CLASSES contains invalid storage class %q", value)
		}
		result[value] = struct{}{}
	}
	return result, nil
}

func validateResourceNamePrefix(value string) error {
	if value == "" || len(value) > 62 || value[0] < 'a' || value[0] > 'z' {
		return fmt.Errorf("TENANT_RESOURCE_NAME_PREFIX must be a lowercase DNS prefix")
	}
	for _, r := range value {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			return fmt.Errorf("TENANT_RESOURCE_NAME_PREFIX must be a lowercase DNS prefix")
		}
	}
	return nil
}

func parseImageRepositories(raw string) (map[string]struct{}, error) {
	result := map[string]struct{}{}
	for _, value := range strings.Split(raw, ",") {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if err := validateImageRepository(value); err != nil {
			return nil, fmt.Errorf("TENANT_ALLOWED_IMAGE_REPOSITORIES contains invalid repository %q: %w", value, err)
		}
		result[value] = struct{}{}
	}
	if len(result) == 0 {
		return nil, fmt.Errorf("TENANT_ALLOWED_IMAGE_REPOSITORIES must contain at least one repository")
	}
	return result, nil
}

func validateImageRepository(repository string) error {
	if repository != strings.ToLower(repository) || strings.ContainsAny(repository, "@ \t\r\n,") ||
		strings.Contains(repository, "://") || strings.HasPrefix(repository, "/") || strings.HasSuffix(repository, "/") ||
		!strings.Contains(repository, "/") {
		return fmt.Errorf("must be a lowercase registry/repository path without a tag or digest")
	}
	segments := strings.Split(repository, "/")
	if strings.Count(segments[0], ":") > 1 {
		return fmt.Errorf("contains an invalid registry port")
	}
	if colon := strings.IndexByte(segments[0], ':'); colon >= 0 {
		port := segments[0][colon+1:]
		portNumber, err := strconv.Atoi(port)
		if err != nil || portNumber < 1 || portNumber > 65535 {
			return fmt.Errorf("contains an invalid registry port")
		}
	}
	for i, segment := range segments {
		if segment == "" || segment == "." || segment == ".." {
			return fmt.Errorf("contains an invalid path segment")
		}
		for _, r := range segment {
			if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '.' && r != '_' && r != '-' && (i != 0 || r != ':') {
				return fmt.Errorf("contains an invalid character")
			}
		}
	}
	lastSlash := strings.LastIndex(repository, "/")
	if strings.Contains(repository[lastSlash+1:], ":") {
		return fmt.Errorf("must not contain a tag")
	}
	return nil
}

func digestRepository(image string) (string, error) {
	parts := strings.Split(image, "@sha256:")
	if len(parts) != 2 || parts[0] == "" || len(parts[1]) != 64 || strings.Trim(parts[1], "0123456789abcdef") != "" {
		return "", fmt.Errorf("must be pinned by a lowercase sha256 digest")
	}
	if strings.ContainsAny(image, " \t\r\n,") {
		return "", fmt.Errorf("contains whitespace or a comma")
	}
	repository := parts[0]
	lastSlash := strings.LastIndex(repository, "/")
	lastColon := strings.LastIndex(repository, ":")
	if lastColon > lastSlash {
		tag := repository[lastColon+1:]
		if tag == "" || !safeToken(tag, false) {
			return "", fmt.Errorf("contains an invalid tag")
		}
		repository = repository[:lastColon]
	}
	if err := validateImageRepository(repository); err != nil {
		return "", err
	}
	return repository, nil
}

func validSHA256(value string) bool {
	return len(value) == 64 && strings.Trim(value, "0123456789abcdef") == ""
}

func parseGenesisURLPrefixes(raw string) ([]string, error) {
	var result []string
	for _, value := range strings.Split(raw, ",") {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, err := parseSafeGenesisURL(value); err != nil {
			return nil, fmt.Errorf("TENANT_GENESIS_URL_PREFIXES contains invalid prefix %q: %w", value, err)
		}
		result = append(result, value)
	}
	if len(result) == 0 {
		return nil, fmt.Errorf("TENANT_GENESIS_URL_PREFIXES must contain at least one URL prefix")
	}
	return result, nil
}

func parseSnapshotURLPrefixes(raw string) ([]string, error) {
	var result []string
	for _, value := range strings.Split(raw, ",") {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, err := parseSafeGenesisURL(value); err != nil {
			return nil, fmt.Errorf("TENANT_SNAPSHOT_URL_PREFIXES contains invalid prefix %q: %w", value, err)
		}
		result = append(result, value)
	}
	return result, nil
}

func parseSnapshotMirrorURLPrefixes(raw string) ([]string, error) {
	var result []string
	for _, value := range strings.Split(raw, ",") {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if _, err := parseSafeGenesisURL(value); err != nil {
			return nil, fmt.Errorf("TENANT_SNAPSHOT_MIRROR_URL_PREFIXES contains invalid prefix %q: %w", value, err)
		}
		result = append(result, value)
	}
	return result, nil
}

func parseStateSyncRPCOrigins(raw string) (map[string]struct{}, error) {
	result := map[string]struct{}{}
	for _, value := range strings.Split(raw, ",") {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		origin, err := normalizeStateSyncRPCOrigin(value)
		if err != nil {
			return nil, fmt.Errorf("TENANT_STATE_SYNC_RPC_ORIGINS contains invalid origin %q: %w", value, err)
		}
		result[origin] = struct{}{}
	}
	return result, nil
}

func normalizeStateSyncRPCOrigin(raw string) (string, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" || u.User != nil ||
		u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
		return "", fmt.Errorf("must be an absolute HTTP(S) origin")
	}
	port := u.Port()
	if port == "" {
		if u.Scheme == "https" {
			port = "443"
		} else {
			port = "80"
		}
	}
	return u.Scheme + "://" + net.JoinHostPort(strings.ToLower(u.Hostname()), port), nil
}

func validateStateSyncOverrides(raw string, allowedOrigins map[string]struct{}) error {
	if len(allowedOrigins) == 0 {
		return fmt.Errorf("state sync is not enabled by the platform")
	}
	var decoded map[string]any
	if _, err := toml.Decode(raw, &decoded); err != nil {
		return fmt.Errorf("must be valid TOML: %w", err)
	}
	if len(decoded) != 1 {
		return fmt.Errorf("may contain only the statesync table")
	}
	rawStateSync, ok := decoded["statesync"]
	if !ok {
		return fmt.Errorf("must contain the statesync table")
	}
	stateSync, ok := rawStateSync.(map[string]any)
	if !ok {
		return fmt.Errorf("statesync must be a TOML table")
	}
	allowedKeys := map[string]struct{}{
		"enable": {}, "rpc_servers": {}, "trust_height": {}, "trust_hash": {}, "trust_period": {},
	}
	for key := range stateSync {
		if _, ok := allowedKeys[key]; !ok {
			return fmt.Errorf("statesync.%s is forbidden", key)
		}
	}
	for key := range allowedKeys {
		if _, ok := stateSync[key]; !ok {
			return fmt.Errorf("statesync.%s is required", key)
		}
	}
	if enabled, ok := stateSync["enable"].(bool); !ok || !enabled {
		return fmt.Errorf("statesync.enable must be true")
	}
	rpcServers, ok := stateSync["rpc_servers"].(string)
	if !ok {
		return fmt.Errorf("statesync.rpc_servers must be a string")
	}
	servers := strings.Split(rpcServers, ",")
	if len(servers) != 2 {
		return fmt.Errorf("statesync.rpc_servers must contain exactly two servers")
	}
	for _, server := range servers {
		origin, err := normalizeStateSyncRPCOrigin(server)
		if err != nil {
			return fmt.Errorf("statesync.rpc_servers contains an invalid server")
		}
		if _, ok := allowedOrigins[origin]; !ok {
			return fmt.Errorf("statesync.rpc_servers origin %q is not platform approved", strings.TrimSpace(server))
		}
	}
	if height, ok := stateSync["trust_height"].(int64); !ok || height <= 0 {
		return fmt.Errorf("statesync.trust_height must be a positive integer")
	}
	hash, ok := stateSync["trust_hash"].(string)
	if !ok || len(hash) != 64 || strings.Trim(hash, "0123456789abcdefABCDEF") != "" {
		return fmt.Errorf("statesync.trust_hash must be a 64-character hexadecimal digest")
	}
	trustPeriod, ok := stateSync["trust_period"].(string)
	if !ok {
		return fmt.Errorf("statesync.trust_period must be a duration string")
	}
	duration, err := time.ParseDuration(trustPeriod)
	if err != nil || duration <= 0 {
		return fmt.Errorf("statesync.trust_period must be a positive duration")
	}
	return nil
}

func parseSafeGenesisURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Hostname() == "" {
		return nil, fmt.Errorf("must be an absolute http or https URL")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || strings.Contains(u.EscapedPath(), "%") {
		return nil, fmt.Errorf("must not contain userinfo, query, fragment, or percent-encoded path bytes")
	}
	cleaned := path.Clean(u.Path)
	if u.Path == "" || !strings.HasPrefix(u.Path, "/") || cleaned != strings.TrimSuffix(u.Path, "/") {
		return nil, fmt.Errorf("must contain a normalized absolute path")
	}
	return u, nil
}

func genesisURLAllowed(raw string, prefixes []string) bool {
	candidate, err := parseSafeGenesisURL(raw)
	if err != nil {
		return false
	}
	for _, rawPrefix := range prefixes {
		prefix, err := parseSafeGenesisURL(rawPrefix)
		if err != nil {
			continue
		}
		if candidate.Scheme != prefix.Scheme ||
			!strings.EqualFold(strings.TrimSuffix(candidate.Hostname(), "."), strings.TrimSuffix(prefix.Hostname(), ".")) ||
			candidate.Port() != prefix.Port() {
			continue
		}
		prefixPath := strings.TrimSuffix(prefix.Path, "/")
		if candidate.Path == prefixPath || strings.HasPrefix(candidate.Path, prefixPath+"/") {
			return true
		}
	}
	return false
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
	reject(!strings.HasPrefix(crd.Name, p.ResourceNamePrefix),
		fmt.Sprintf("metadata.name must start with the platform prefix %q", p.ResourceNamePrefix))
	p.validateObjectLabels(crd.Labels, &violations)
	reject(len(crd.Annotations) != 0, "metadata.annotations is forbidden")
	replicasAllowed := crd.Spec.Replicas == p.Replicas || (p.AllowPause && crd.Spec.Replicas == 0)
	reject(!replicasAllowed, fmt.Sprintf("spec.replicas must be %d%s", p.Replicas, pauseSuffix(p.AllowPause)))
	reject(crd.Spec.Ordinals.Start != 0, "spec.ordinals.start must be 0")
	reject(crd.Spec.Type != cosmosv1.FullNode, "spec.type must be FullNode")
	reject(crd.Spec.RetentionPolicy == nil || *crd.Spec.RetentionPolicy != cosmosv1.RetentionPolicyRetain,
		"spec.volumeRetentionPolicy must be Retain")
	// Each CR has a platform-provisioned identity scoped to its own status
	// and its replica Pods. A shared account would combine all Role grants.
	account := p.ServiceAccountName + "-" + crd.Name
	reject(crd.Spec.ServiceAccountName != account,
		fmt.Sprintf("spec.serviceAccountName must be %q", account))
	reject(len(crd.Spec.AdditionalVersionedPods) != 0, "spec.additionalVersionedPods is forbidden")
	reject(len(crd.Spec.InstanceOverrides) != 0, "spec.instanceOverrides is forbidden")
	reject(crd.Spec.SelfHeal != nil, "spec.selfHeal is forbidden")
	reject(crd.Spec.InjectedImages != nil, "spec.injectedImages is forbidden")

	p.validatePodTemplate(crd.Spec.PodTemplate, &violations)
	p.validateChain(crd.Spec.ChainSpec, &violations)
	p.validateService(crd.Spec.Service, &violations)
	p.validatePVC(crd.Spec.VolumeClaimTemplate, p.AllowPause && crd.Spec.Replicas == 0, &violations)

	if len(violations) == 0 {
		return nil
	}
	sort.Strings(violations)
	return fmt.Errorf("tenant policy violations: %s", strings.Join(violations, "; "))
}

func pauseSuffix(allowPause bool) string {
	if allowPause {
		return " or 0 to pause"
	}
	return ""
}

func (p Policy) validateObjectLabels(labels map[string]string, violations *[]string) {
	reject := appendViolation(violations)
	for key, value := range labels {
		switch key {
		case kube.FluxKustomizationNameLabel:
			reject(value != p.FluxKustomizationName,
				fmt.Sprintf("metadata.labels[%q] must be %q", key, p.FluxKustomizationName))
		case kube.FluxKustomizationNamespaceLabel:
			reject(value != p.FluxKustomizationNamespace,
				fmt.Sprintf("metadata.labels[%q] must be %q", key, p.FluxKustomizationNamespace))
		default:
			reject(true, fmt.Sprintf("metadata.labels[%q] is forbidden", key))
		}
	}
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
	reject(!safeToken(spec.ChainID, false), "spec.chain.chainID must be a safe non-empty identifier")
	reject(!safeToken(spec.Network, false), "spec.chain.network must be a safe non-empty identifier")
	reject(!safeToken(spec.Binary, false), "spec.chain.binary must be a safe executable basename")
	reject(!safeToken(spec.HomeDir, true), "spec.chain.homeDir must be a safe home-directory basename")
	reject(spec.AddrbookURL != nil || spec.AddrbookScript != nil, "spec.chain addrbook download and scripts are forbidden")
	reject(spec.GenesisURL == nil || !genesisURLAllowed(valueOrEmpty(spec.GenesisURL), p.GenesisURLPrefixes),
		"spec.chain.genesisURL must be below a platform-approved URL prefix")
	reject(spec.GenesisScript != nil, "spec.chain.genesisScript is forbidden")
	reject(spec.SnapshotScript != nil, "spec.chain.snapshotScript is forbidden")
	if spec.SnapshotURL != nil {
		reject(!genesisURLAllowed(valueOrEmpty(spec.SnapshotURL), p.SnapshotURLPrefixes),
			"spec.chain.snapshotURL must be below a platform-approved URL prefix")
		reject(spec.SnapshotSHA256 == nil || !validSHA256(valueOrEmpty(spec.SnapshotSHA256)),
			"spec.chain.snapshotSHA256 must be a lowercase SHA-256 digest when snapshotURL is set")
	} else {
		reject(spec.SnapshotSHA256 != nil, "spec.chain.snapshotSHA256 requires snapshotURL")
	}
	for _, mirror := range spec.SnapshotMirrorURLs {
		reject(!genesisURLAllowed(mirror, p.SnapshotMirrorURLPrefixes),
			"spec.chain.snapshotMirrorURLs must be below a platform-approved URL prefix")
	}
	reject(len(spec.SnapshotMirrorURLs) != 0 && (spec.SnapshotURL == nil || spec.SnapshotSHA256 == nil),
		"spec.chain.snapshotMirrorURLs require snapshotURL and snapshotSHA256")
	reject(spec.SnapshotMirrorFallbackToOrigin && len(spec.SnapshotMirrorURLs) == 0,
		"spec.chain.snapshotMirrorFallbackToOrigin requires snapshotMirrorURLs")
	reject(spec.SnapshotMirrorFallbackToOrigin && !p.AllowSnapshotOriginFallback,
		"spec.chain.snapshotMirrorFallbackToOrigin is disabled by the platform")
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
	if spec.Comet.TomlOverrides != nil {
		if err := validateStateSyncOverrides(*spec.Comet.TomlOverrides, p.StateSyncRPCOrigins); err != nil {
			*violations = append(*violations, fmt.Sprintf("spec.chain.config.overrides %s", err))
		}
	}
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

func (p Policy) validatePVC(spec cosmosv1.PersistentVolumeClaimSpec, paused bool, violations *[]string) {
	reject := appendViolation(violations)
	reject(len(spec.Metadata.Labels) != 0 || len(spec.Metadata.Annotations) != 0, "spec.volumeClaimTemplate.metadata is forbidden")
	storageClassAllowed := spec.StorageClassName == p.StorageClassName
	if paused {
		_, storageClassAllowedWhilePaused := p.PausedStorageClasses[spec.StorageClassName]
		storageClassAllowed = storageClassAllowed || storageClassAllowedWhilePaused
	}
	reject(!storageClassAllowed,
		fmt.Sprintf("spec.volumeClaimTemplate.storageClassName must be active class %q or a platform-approved paused legacy class", p.StorageClassName))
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
	repository, err := digestRepository(image)
	if err != nil {
		*violations = append(*violations, field+" "+err.Error())
		return
	}
	if _, ok := p.AllowedImageRepositories[repository]; !ok {
		*violations = append(*violations, fmt.Sprintf("%s image repository %q is not in the platform allowlist", field, repository))
	}
}

func safeToken(value string, allowLeadingDot bool) bool {
	if value == "" || len(value) > 128 || value == "." || value == ".." || strings.Contains(value, "..") {
		return false
	}
	for i, r := range value {
		if i == 0 && allowLeadingDot && r == '.' {
			continue
		}
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '.' && r != '_' && r != '-' {
			return false
		}
	}
	first := value[0]
	if allowLeadingDot && first == '.' {
		return len(value) > 1
	}
	return (first >= 'a' && first <= 'z') || (first >= 'A' && first <= 'Z') || (first >= '0' && first <= '9')
}

func valueOrEmpty(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func appendViolation(violations *[]string) func(bool, string) {
	return func(condition bool, message string) {
		if condition {
			*violations = append(*violations, message)
		}
	}
}
