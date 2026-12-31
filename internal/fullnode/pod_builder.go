package fullnode

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"path"
	"strings"
	"sync"
	"sync/atomic"

	cosmosv1 "github.com/bryanlabs/cosmos-operator/api/v1"
	"github.com/bryanlabs/cosmos-operator/internal/healthcheck"
	"github.com/bryanlabs/cosmos-operator/internal/kube"
	"github.com/bryanlabs/cosmos-operator/internal/version"
	"github.com/samber/lo"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

var bufPool = sync.Pool{New: func() any { return new(bytes.Buffer) }}

const (
	healthCheckPort    = healthcheck.Port
	mainContainer      = "node"
	chainInitContainer = "chain-init"
)

// PodBuilder builds corev1.Pods
type PodBuilder struct {
	crd *cosmosv1.CosmosFullNode
	pod *corev1.Pod
	err error
}

// NewPodBuilder returns a valid PodBuilder.
//
// Panics if any argument is nil.
func NewPodBuilder(crd *cosmosv1.CosmosFullNode) PodBuilder {
	if crd == nil {
		panic(errors.New("nil CosmosFullNode"))
	}

	var (
		tpl                 = crd.Spec.PodTemplate
		startCmd, startArgs = startCmdAndArgs(crd)
		probes              = podReadinessProbes(crd)
	)

	versionCheckCmd := []string{"/manager", "versioncheck", "-d"}
	if crd.Spec.ChainSpec.DatabaseBackend != nil {
		versionCheckCmd = append(versionCheckCmd, "-b", *crd.Spec.ChainSpec.DatabaseBackend)
	}

	pod := corev1.Pod{
		TypeMeta: metav1.TypeMeta{
			Kind:       "Pod",
			APIVersion: "v1",
		},
		ObjectMeta: metav1.ObjectMeta{
			Namespace:   crd.Namespace,
			Labels:      defaultLabels(crd),
			Annotations: make(map[string]string),
		},
		Spec: corev1.PodSpec{
			ServiceAccountName: serviceAccountName(crd),
			SecurityContext: &corev1.PodSecurityContext{
				RunAsUser:           ptr(int64(1025)),
				RunAsGroup:          ptr(int64(1025)),
				RunAsNonRoot:        ptr(true),
				FSGroup:             ptr(int64(1025)),
				FSGroupChangePolicy: ptr(corev1.FSGroupChangeOnRootMismatch),
				SeccompProfile:      &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
			},
			Subdomain: crd.Name,
			Containers: []corev1.Container{
				// Main start container.
				{
					Name:  mainContainer,
					Image: tpl.Image,
					// The following is a useful hack if you need to inspect the PV.
					//Command: []string{"/bin/sh"},
					//Args:    []string{"-c", `trap : TERM INT; sleep infinity & wait`},
					Command:         []string{startCmd},
					Args:            startArgs,
					Env:             envVars(crd),
					Ports:           buildPorts(crd),
					Resources:       tpl.Resources,
					ReadinessProbe:  probes[0],
					ImagePullPolicy: tpl.ImagePullPolicy,
					WorkingDir:      workDir,
				},
				// healthcheck sidecar
				{
					Name: "healthcheck",
					// Available images: https://github.com/orgs/strangelove-ventures/packages?repo_name=cosmos-operator
					// IMPORTANT: Must use v0.6.2 or later.
					Image:   resolveOperatorImage(crd),
					Command: []string{"/manager", "healthcheck", "--rpc-host", fmt.Sprintf("http://localhost:%d", crd.Spec.ChainSpec.Comet.RPCPort())},
					Ports:   []corev1.ContainerPort{{ContainerPort: healthCheckPort, Protocol: corev1.ProtocolTCP}},
					Resources: corev1.ResourceRequirements{
						Requests: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("5m"),
							corev1.ResourceMemory: resource.MustParse("16Mi"),
						},
					},
					ReadinessProbe:  probes[1],
					ImagePullPolicy: tpl.ImagePullPolicy,
				},
			},
		},
	}

	if len(crd.Spec.ChainSpec.Versions) > 0 {
		// version check sidecar, runs on inverval in case the instance is halting for upgrade.
		pod.Spec.Containers = append(pod.Spec.Containers, corev1.Container{
			Name:    "version-check-interval",
			Image:   resolveOperatorImage(crd),
			Command: versionCheckCmd,
			Resources: corev1.ResourceRequirements{
				Requests: corev1.ResourceList{
					corev1.ResourceCPU:    resource.MustParse("5m"),
					corev1.ResourceMemory: resource.MustParse("16Mi"),
				},
			},
			Env:             envVars(crd),
			ImagePullPolicy: tpl.ImagePullPolicy,
			WorkingDir:      workDir,
			SecurityContext: &corev1.SecurityContext{},
		})
	}

	preserveMergeInto(pod.Labels, tpl.Metadata.Labels)
	preserveMergeInto(pod.Annotations, tpl.Metadata.Annotations)

	return PodBuilder{
		crd: crd,
		pod: &pod,
	}
}

func podReadinessProbes(crd *cosmosv1.CosmosFullNode) []*corev1.Probe {
	if crd.Spec.PodTemplate.Probes.Strategy == cosmosv1.FullNodeProbeStrategyNone {
		return []*corev1.Probe{nil, nil}
	}

	mainProbe := &corev1.Probe{
		ProbeHandler: corev1.ProbeHandler{
			HTTPGet: &corev1.HTTPGetAction{
				Path:   "/health",
				Port:   intstr.FromInt(int(crd.Spec.ChainSpec.Comet.RPCPort())),
				Scheme: corev1.URISchemeHTTP,
			},
		},
		InitialDelaySeconds: 1,
		TimeoutSeconds:      10,
		PeriodSeconds:       10,
		SuccessThreshold:    1,
		FailureThreshold:    5,
	}

	if crd.Spec.PodTemplate.Probes.Strategy == cosmosv1.FullNodeProbeStrategyReachable {
		return []*corev1.Probe{mainProbe, nil}
	}

	sidecarProbe := &corev1.Probe{
		ProbeHandler: corev1.ProbeHandler{
			HTTPGet: &corev1.HTTPGetAction{
				Path:   "/",
				Port:   intstr.FromInt(healthCheckPort),
				Scheme: corev1.URISchemeHTTP,
			},
		},
		InitialDelaySeconds: 1,
		TimeoutSeconds:      10,
		PeriodSeconds:       10,
		SuccessThreshold:    1,
		FailureThreshold:    3,
	}

	return []*corev1.Probe{mainProbe, sidecarProbe}
}

// Build assigns the CosmosFullNode crd as the owner and returns a fully constructed pod.
func (b PodBuilder) Build() (*corev1.Pod, error) {
	if b.err != nil {
		return nil, b.err
	}
	if err := ValidateSnapshotConfig(b.crd.Spec.ChainSpec); err != nil {
		return nil, err
	}
	pod := b.pod.DeepCopy()

	if err := kube.ApplyStrategicMergePatch(pod, podPatch(b.crd)); err != nil {
		return nil, err
	}

	if len(b.crd.Spec.ChainSpec.Versions) > 0 {
		instanceHeight := uint64(0)
		if height, ok := b.crd.Status.Height[pod.Name]; ok {
			instanceHeight = height
		}
		var vrs *cosmosv1.ChainVersion
		for _, v := range b.crd.Spec.ChainSpec.Versions {
			if instanceHeight < v.UpgradeHeight {
				break
			}
			vrs = &v
		}
		if vrs != nil {
			setVersionedImages(pod, vrs)
		}
	}

	if o, ok := b.crd.Spec.InstanceOverrides[pod.Name]; ok {
		if o.DisableStrategy != nil {
			return nil, nil
		}
		if o.Image != "" {
			setChainContainerImage(pod, o.Image)
		}
		if o.NodeSelector != nil {
			pod.Spec.NodeSelector = o.NodeSelector
		}
	}
	if cosmosv1.ManagedFullNodeKind() == cosmosv1.TenantCosmosFullNodeKind {
		hardenTenantContainers(pod)
	}

	kube.NormalizeMetadata(&pod.ObjectMeta)
	return pod, nil
}

func hardenTenantContainers(pod *corev1.Pod) {
	harden := func(container *corev1.Container) {
		if container.SecurityContext == nil {
			container.SecurityContext = &corev1.SecurityContext{}
		}
		container.SecurityContext.AllowPrivilegeEscalation = ptr(false)
		container.SecurityContext.Privileged = ptr(false)
		container.SecurityContext.RunAsNonRoot = ptr(true)
		container.SecurityContext.Capabilities = &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}}
	}
	for i := range pod.Spec.InitContainers {
		harden(&pod.Spec.InitContainers[i])
	}
	for i := range pod.Spec.Containers {
		harden(&pod.Spec.Containers[i])
	}
}

const (
	volChainHome = "vol-chain-home" // Stores live chain data and config files.
	volTmp       = "vol-tmp"        // Stores temporary config files for manipulation later.
	volConfig    = "vol-config"     // Overlay items from ConfigMap.
	volNodeKey   = "vol-node-key"   // Node key (p2p identity) projected from a Secret.
	volSystemTmp = "vol-system-tmp" // Necessary for statesync or else you may see the error: ERR State sync failed err="failed to create chunk queue: unable to create temp dir for state sync chunks: stat /tmp: no such file or directory" module=statesync
	volTenantAPI = "vol-tenant-kube-api"
)

// WithOrdinal updates adds name and other metadata to the pod using "ordinal" which is the pod's
// ordered sequence. Pods have deterministic, consistent names similar to a StatefulSet instead of generated names.
func (b PodBuilder) WithOrdinal(ordinal int32) PodBuilder {
	if b.err != nil {
		return b
	}
	pod := b.pod.DeepCopy()
	name := instanceName(b.crd, ordinal)

	pod.Labels[kube.InstanceLabel] = name

	pod.Name = name
	initContainers, err := initContainers(b.crd, name)
	if err != nil {
		b.err = err
		return b
	}
	pod.Spec.InitContainers = initContainers

	pod.Spec.Hostname = pod.Name
	pod.Spec.Subdomain = b.crd.Name

	pod.Spec.Volumes = []corev1.Volume{
		{
			Name: volChainHome,
			VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: pvcName(b.crd, ordinal)},
			},
		},
		{
			Name: volTmp,
			VolumeSource: corev1.VolumeSource{
				EmptyDir: &corev1.EmptyDirVolumeSource{},
			},
		},
		{
			Name: volConfig,
			VolumeSource: corev1.VolumeSource{
				ConfigMap: &corev1.ConfigMapVolumeSource{
					LocalObjectReference: corev1.LocalObjectReference{Name: instanceName(b.crd, ordinal)},
					Items: []corev1.KeyToPath{
						{Key: configOverlayFile, Path: configOverlayFile},
						{Key: appOverlayFile, Path: appOverlayFile},
					},
				},
			},
		},
		{
			// Identity comes from an operator-managed node-key Secret in normal mode and a
			// deterministic, externally managed identity Secret in tenant mode.
			Name: volNodeKey,
			VolumeSource: corev1.VolumeSource{
				Secret: &corev1.SecretVolumeSource{
					SecretName:  identitySecretName(b.crd, ordinal),
					DefaultMode: ptr(int32(0440)),
					Items:       identitySecretItems(),
					Optional:    ptr(cosmosv1.ManagedFullNodeKind() == cosmosv1.TenantCosmosFullNodeKind),
				},
			},
		},
		{
			Name: volSystemTmp,
			VolumeSource: corev1.VolumeSource{
				EmptyDir: &corev1.EmptyDirVolumeSource{},
			},
		},
	}
	if cosmosv1.ManagedFullNodeKind() == cosmosv1.TenantCosmosFullNodeKind {
		// The untrusted chain container must not receive the runtime
		// ServiceAccount token. Only the operator-owned version-check
		// containers need it to read the CR and patch upgrade height.
		pod.Spec.AutomountServiceAccountToken = ptr(false)
		pod.Spec.Volumes = append(pod.Spec.Volumes, tenantAPIVolume())
	}

	// Mounts required by all containers.
	mounts := []corev1.VolumeMount{
		{Name: volChainHome, MountPath: ChainHomeDir(b.crd)},
		{Name: volSystemTmp, MountPath: systemTmpDir},
	}
	// Additional mounts only needed for init containers.
	for i := range pod.Spec.InitContainers {
		pod.Spec.InitContainers[i].VolumeMounts = append(mounts, []corev1.VolumeMount{
			{Name: volTmp, MountPath: tmpDir},
			{Name: volConfig, MountPath: tmpConfigDir},
			{Name: volNodeKey, MountPath: nodeKeyDir},
		}...)
		if pod.Spec.InitContainers[i].Name == "version-check" && cosmosv1.ManagedFullNodeKind() == cosmosv1.TenantCosmosFullNodeKind {
			pod.Spec.InitContainers[i].VolumeMounts = append(pod.Spec.InitContainers[i].VolumeMounts, tenantAPIVolumeMount())
		}
	}

	// At this point, guaranteed to have at least 2 containers.
	pod.Spec.Containers[0].VolumeMounts = mounts
	pod.Spec.Containers[1].VolumeMounts = []corev1.VolumeMount{
		// The healthcheck sidecar needs access to the home directory so it can read disk usage.
		{Name: volChainHome, MountPath: ChainHomeDir(b.crd), ReadOnly: true},
	}
	if len(pod.Spec.Containers) > 2 {
		pod.Spec.Containers[2].VolumeMounts = mounts
		if pod.Spec.Containers[2].Name == "version-check-interval" && cosmosv1.ManagedFullNodeKind() == cosmosv1.TenantCosmosFullNodeKind {
			pod.Spec.Containers[2].VolumeMounts = append(pod.Spec.Containers[2].VolumeMounts, tenantAPIVolumeMount())
		}
	}

	b.pod = pod
	return b
}

func tenantAPIVolume() corev1.Volume {
	return corev1.Volume{
		Name: volTenantAPI,
		VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{
			DefaultMode: ptr(int32(0440)),
			Sources: []corev1.VolumeProjection{
				{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{Path: "token", ExpirationSeconds: ptr(int64(3600))}},
				{ConfigMap: &corev1.ConfigMapProjection{
					LocalObjectReference: corev1.LocalObjectReference{Name: "kube-root-ca.crt"},
					Items:                []corev1.KeyToPath{{Key: "ca.crt", Path: "ca.crt"}},
				}},
				{
					DownwardAPI: &corev1.DownwardAPIProjection{
						Items: []corev1.DownwardAPIVolumeFile{
							{
								Path: "namespace",
								FieldRef: &corev1.ObjectFieldSelector{
									APIVersion: "v1",
									FieldPath:  "metadata.namespace",
								},
							},
						},
					},
				},
			},
		}},
	}
}

func tenantAPIVolumeMount() corev1.VolumeMount {
	return corev1.VolumeMount{
		Name:      volTenantAPI,
		MountPath: "/var/run/secrets/kubernetes.io/serviceaccount",
		ReadOnly:  true,
	}
}

func identitySecretItems() []corev1.KeyToPath {
	items := []corev1.KeyToPath{{Key: nodeKeyFile, Path: nodeKeyFile}}
	if cosmosv1.ManagedFullNodeKind() == cosmosv1.TenantCosmosFullNodeKind {
		items = append(items,
			corev1.KeyToPath{Key: privValidatorKeyFile, Path: privValidatorKeyFile},
			corev1.KeyToPath{Key: privValidatorStateFile, Path: privValidatorStateFile},
		)
	}
	return items
}

const (
	workDir              = "/home/operator"
	tmpDir               = workDir + "/.tmp"
	tmpConfigDir         = workDir + "/.config"
	nodeKeyDir           = workDir + "/.node-key"
	infraToolImage       = "ghcr.io/pfc-validator/infra-toolkit:v0.2.2"
	tenantInfraToolImage = "ghcr.io/pfc-validator/infra-toolkit:v0.2.2@sha256:9ab4c2ad938527d4c10a08bd7e12aa1ac9903431425373560f2840f90ab93da0"

	// Necessary for statesync
	systemTmpDir = "/tmp"
)

const tenantValidatorStateScript = `set -eu
SOURCE_STATE="$HOME/.node-key/priv_validator_state.json"
TARGET_STATE="$DATA_DIR/priv_validator_state.json"

if [ ! -f "$SOURCE_STATE" ]; then
	exit 0
fi

state_tuple() {
	jq -er '[(.height|tonumber), .round, .step] | @tsv' "$1"
}

SOURCE_TUPLE="$(state_tuple "$SOURCE_STATE")"
mkdir -p "$DATA_DIR"
if [ ! -f "$TARGET_STATE" ]; then
	cp "$SOURCE_STATE" "$TARGET_STATE"
	chmod 600 "$TARGET_STATE"
	exit 0
fi

TARGET_TUPLE="$(state_tuple "$TARGET_STATE")"
if [ "$TARGET_TUPLE" = "$SOURCE_TUPLE" ]; then
	if [ "$(jq -cS . "$SOURCE_STATE")" != "$(jq -cS . "$TARGET_STATE")" ]; then
		echo "Refusing conflicting validator state at identical height/round/step" >&2
		exit 1
	fi
	exit 0
fi

SOURCE_HEIGHT="$(printf '%s' "$SOURCE_TUPLE" | cut -f1)"
SOURCE_ROUND="$(printf '%s' "$SOURCE_TUPLE" | cut -f2)"
SOURCE_STEP="$(printf '%s' "$SOURCE_TUPLE" | cut -f3)"
TARGET_HEIGHT="$(printf '%s' "$TARGET_TUPLE" | cut -f1)"
TARGET_ROUND="$(printf '%s' "$TARGET_TUPLE" | cut -f2)"
TARGET_STEP="$(printf '%s' "$TARGET_TUPLE" | cut -f3)"

if [ "$SOURCE_HEIGHT" -gt "$TARGET_HEIGHT" ] ||
	{ [ "$SOURCE_HEIGHT" -eq "$TARGET_HEIGHT" ] && [ "$SOURCE_ROUND" -gt "$TARGET_ROUND" ]; } ||
	{ [ "$SOURCE_HEIGHT" -eq "$TARGET_HEIGHT" ] && [ "$SOURCE_ROUND" -eq "$TARGET_ROUND" ] && [ "$SOURCE_STEP" -gt "$TARGET_STEP" ]; }; then
	cp "$SOURCE_STATE" "$TARGET_STATE"
	chmod 600 "$TARGET_STATE"
else
	echo "Retaining newer on-volume validator signing state."
fi
`

// ChainHomeDir is the abs filepath for the chain's home directory.
func ChainHomeDir(crd *cosmosv1.CosmosFullNode) string {
	if home := crd.Spec.ChainSpec.HomeDir; home != "" {
		return path.Join(workDir, home)
	}
	return workDir + "/cosmos"
}

func envVars(crd *cosmosv1.CosmosFullNode) []corev1.EnvVar {
	home := ChainHomeDir(crd)
	return []corev1.EnvVar{
		{Name: "HOME", Value: workDir},
		{Name: "CHAIN_HOME", Value: home},
		{Name: "GENESIS_FILE", Value: path.Join(home, "config", "genesis.json")},
		{Name: "ADDRBOOK_FILE", Value: path.Join(home, "config", "addrbook.json")},
		{Name: "CONFIG_DIR", Value: path.Join(home, "config")},
		{Name: "DATA_DIR", Value: path.Join(home, "data")},
	}
}

// resolveInfraToolImage returns the infra-toolkit image for crd's init containers:
// the per-CR injectedImages pin when set, else the compiled-in default.
func resolveInfraToolImage(crd *cosmosv1.CosmosFullNode) string {
	if crd != nil && crd.Spec.InjectedImages != nil && crd.Spec.InjectedImages.InfraToolkit != nil {
		return *crd.Spec.InjectedImages.InfraToolkit
	}
	if cosmosv1.ManagedFullNodeKind() == cosmosv1.TenantCosmosFullNodeKind {
		// Tenant policy forbids per-CR image injection, so the platform-owned
		// helper is immutable as well as outside tenant control.
		return tenantInfraToolImage
	}
	return infraToolImage
}

// defaultOperatorImageRepo is the last-resort repository for the version-check containers, used
// only when the operator cannot determine where its own image came from.
const defaultOperatorImageRepo = "ghcr.io/pfc-validator/cosmos-operator"

// discoveredOperatorImageRepo holds the repository the operator's own container was pulled from,
// recorded at startup. This is what makes a fork work without configuration: whoever builds and
// publishes the operator gets version-check containers from the same place automatically.
var discoveredOperatorImageRepo atomic.Value

// SetOperatorImageRepo records the repository the running operator image came from. Call it before
// the manager starts. An empty repo is ignored so a failed lookup cannot erase a good value.
func SetOperatorImageRepo(repo string) {
	if repo != "" {
		discoveredOperatorImageRepo.Store(repo)
	}
}

// discoveredOperatorImageRef holds the running operator's own image reference when it is pinned by
// digest. Version-check containers run that same image, so they reuse the pin rather than a tag
// that could be moved.
var discoveredOperatorImageRef atomic.Value

// SetOperatorImage records the image the running operator came from: its repository always, and
// the full reference too when it is pinned by digest. Call it before the manager starts. An empty
// image is ignored so a failed lookup cannot erase a good value.
func SetOperatorImage(image string) {
	if strings.Contains(image, "@sha256:") {
		discoveredOperatorImageRef.Store(image)
	}
	SetOperatorImageRepo(RepoFromImageRef(image))
}

// RepoFromImageRef strips the tag or digest from a container image reference, leaving the
// repository. It accounts for a registry host that carries a port, where the last colon is not a
// tag separator, e.g. localhost:5000/cosmos-operator.
func RepoFromImageRef(image string) string {
	if image == "" {
		return ""
	}
	// A digest reference pins content, so the repo is everything before the "@".
	if at := strings.Index(image, "@"); at != -1 {
		return image[:at]
	}
	colon := strings.LastIndex(image, ":")
	if colon == -1 {
		return image
	}
	// Only a colon after the final slash is a tag separator; before it, it is a registry port.
	if strings.Contains(image[colon+1:], "/") {
		return image
	}
	return image[:colon]
}

// resolveOperatorImage picks the repository for version-check containers, in order:
//
//  0. the CosmosFullNode's spec.injectedImages.operator pin, returned verbatim, so
//     fleet upgrades can be paced per-CR (pinned pods hold their current template)
//  1. OPERATOR_IMAGE_REPO, so an operator can always pin it explicitly
//  2. the running operator's own digest-pinned reference, used as is
//  3. the repository the running operator image came from, discovered at startup
//  4. defaultOperatorImageRepo
//
// Getting this wrong makes every managed pod request a tag that does not exist, so the discovery
// step exists to stop that being the default outcome for anyone running a fork.
func resolveOperatorImage(crd *cosmosv1.CosmosFullNode) string {
	if crd != nil && crd.Spec.InjectedImages != nil && crd.Spec.InjectedImages.Operator != nil {
		return *crd.Spec.InjectedImages.Operator
	}
	if cosmosv1.ManagedFullNodeKind() == cosmosv1.TenantCosmosFullNodeKind {
		// Version-check containers hold the projected API token, so in tenant mode they
		// must run the exact digest the manager runs, never a movable repo:tag. The
		// manager refuses to start in tenant mode without a digest-pinned image.
		if ref, ok := discoveredOperatorImageRef.Load().(string); ok {
			return ref
		}
	}
	repo := os.Getenv("OPERATOR_IMAGE_REPO")
	if repo == "" {
		if ref, ok := discoveredOperatorImageRef.Load().(string); ok {
			return ref
		}
		if v, ok := discoveredOperatorImageRepo.Load().(string); ok {
			repo = v
		}
	}
	if repo == "" {
		repo = defaultOperatorImageRepo
	}
	return repo + ":" + version.DockerTag()
}

func initContainers(crd *cosmosv1.CosmosFullNode, moniker string) ([]corev1.Container, error) {
	if err := ValidateSnapshotConfig(crd.Spec.ChainSpec); err != nil {
		return nil, err
	}
	tpl := crd.Spec.PodTemplate
	binary := crd.Spec.ChainSpec.Binary
	genesisCmd, genesisArgs := DownloadGenesisCommand(crd.Spec.ChainSpec)
	addrbookCmd, addrbookArgs := DownloadAddrbookCommand(crd.Spec.ChainSpec)
	env := envVars(crd)

	initCmd := fmt.Sprintf("%s init --chain-id %s %s", binary, crd.Spec.ChainSpec.ChainID, moniker)
	if len(crd.Spec.ChainSpec.AdditionalInitArgs) > 0 {
		initCmd += " " + strings.Join(crd.Spec.ChainSpec.AdditionalInitArgs, " ")
	}
	required := []corev1.Container{
		{
			Name:    "clean-init",
			Image:   resolveInfraToolImage(crd),
			Command: []string{"sh"},
			Args: []string{"-c", `scratch="${HOME:?}/.tmp"
rm -rf -- "$scratch"/* "$scratch"/.[!.]* "$scratch"/..?*`},
			Env:             env,
			ImagePullPolicy: tpl.ImagePullPolicy,
			WorkingDir:      workDir,
		},
		{
			Name:    chainInitContainer,
			Image:   tpl.Image,
			Command: []string{"sh"},
			Args: []string{"-c",
				fmt.Sprintf(`
set -eu
if [ ! -d "$CHAIN_HOME/data" ]; then
	echo "Initializing chain..."
	%s --home "$CHAIN_HOME"
else
	echo "Skipping chain init; already initialized."
fi

echo "Initializing into tmp dir for downstream processing..."
%s --home "$HOME/.tmp"
`, initCmd, initCmd),
			},
			Env:             env,
			ImagePullPolicy: tpl.ImagePullPolicy,
			WorkingDir:      workDir,
		},

		{
			Name:            "genesis-init",
			Image:           resolveInfraToolImage(crd),
			Command:         []string{genesisCmd},
			Args:            genesisArgs,
			Env:             env,
			ImagePullPolicy: tpl.ImagePullPolicy,
			WorkingDir:      workDir,
		},
		{
			Name:            "addrbook-init",
			Image:           resolveInfraToolImage(crd),
			Command:         []string{addrbookCmd},
			Args:            addrbookArgs,
			Env:             env,
			ImagePullPolicy: tpl.ImagePullPolicy,
			WorkingDir:      workDir,
		},
		{
			Name:    "config-merge",
			Image:   resolveInfraToolImage(crd),
			Command: []string{"sh"},
			Args: []string{"-c",
				`
set -eu
CONFIG_DIR="$CHAIN_HOME/config"
TMP_DIR="$HOME/.tmp/config"
OVERLAY_DIR="$HOME/.config"
NODE_KEY_DIR="$HOME/.node-key"

# The chain's init subcommand writes its own node key. Replace it with the operator-managed one
# from the mounted Secret so the p2p identity is stable across pod recreation.
echo "Replacing node key with the operator-managed key..."
rm -rf "$CONFIG_DIR/node_key.json"
cp "$NODE_KEY_DIR/node_key.json" "$CONFIG_DIR/node_key.json"
chmod 600 "$CONFIG_DIR/node_key.json"

if [ -f "$NODE_KEY_DIR/priv_validator_key.json" ]; then
	echo "Replacing validator key with the externally managed key..."
	rm -rf "$CONFIG_DIR/priv_validator_key.json"
	cp "$NODE_KEY_DIR/priv_validator_key.json" "$CONFIG_DIR/priv_validator_key.json"
	chmod 600 "$CONFIG_DIR/priv_validator_key.json"
fi

echo "Merging config..."
set -x

if [ -f "$TMP_DIR/config.toml" ]; then
	config-merge -f toml "$TMP_DIR/config.toml" "$OVERLAY_DIR/config-overlay.toml" > "$CONFIG_DIR/config.toml"
fi
if [ -f "$TMP_DIR/app.toml" ]; then
	config-merge -f toml "$TMP_DIR/app.toml" "$OVERLAY_DIR/app-overlay.toml" > "$CONFIG_DIR/app.toml"
fi
`,
			},
			Env:             env,
			ImagePullPolicy: tpl.ImagePullPolicy,
			WorkingDir:      workDir,
		},
	}

	if willRestoreFromSnapshot(crd) {
		cmd, args, err := DownloadSnapshotCommand(crd.Spec.ChainSpec)
		if err != nil {
			return nil, err
		}
		restore := corev1.Container{
			Name:            "snapshot-restore",
			Image:           resolveInfraToolImage(crd),
			Command:         []string{cmd},
			Args:            args,
			Env:             env,
			ImagePullPolicy: tpl.ImagePullPolicy,
			WorkingDir:      workDir,
		}
		if cosmosv1.ManagedFullNodeKind() == cosmosv1.TenantCosmosFullNodeKind &&
			strings.EqualFold(strings.TrimSpace(os.Getenv("TENANT_SNAPSHOT_RESTORE_USE_NODE_CPU")), "true") {
			// Hashing and unpacking run before the chain starts and can use its CPU budget.
			restore.Resources = corev1.ResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceCPU: tpl.Resources.Requests[corev1.ResourceCPU].DeepCopy()},
				Limits:   corev1.ResourceList{corev1.ResourceCPU: tpl.Resources.Limits[corev1.ResourceCPU].DeepCopy()},
			}
		}
		required = append(required, restore)
	}

	if cosmosv1.ManagedFullNodeKind() == cosmosv1.TenantCosmosFullNodeKind {
		required = append(required, corev1.Container{
			Name:            "validator-state-init",
			Image:           resolveInfraToolImage(crd),
			Command:         []string{"sh"},
			Args:            []string{"-c", tenantValidatorStateScript},
			Env:             env,
			ImagePullPolicy: tpl.ImagePullPolicy,
			WorkingDir:      workDir,
		})
	}

	versionCheckCmd := []string{"/manager", "versioncheck"}
	if crd.Spec.ChainSpec.DatabaseBackend != nil {
		versionCheckCmd = append(versionCheckCmd, "-b", *crd.Spec.ChainSpec.DatabaseBackend)
	}

	// Append version check after snapshot download, if applicable.
	// That way the version check will be after the database is initialized.
	// This initContainer will update the crd status with the current height for the pod,
	// And then panic if the image version is not correct for the current height.
	// After the status is patched, the pod will be restarted with the correct image.
	required = append(required, corev1.Container{
		Name:    "version-check",
		Image:   resolveOperatorImage(crd),
		Command: versionCheckCmd,
		Resources: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{
				corev1.ResourceCPU:    resource.MustParse("5m"),
				corev1.ResourceMemory: resource.MustParse("16Mi"),
			},
		},
		Env:             env,
		ImagePullPolicy: tpl.ImagePullPolicy,
		WorkingDir:      workDir,
		SecurityContext: &corev1.SecurityContext{},
	})

	return required, nil
}

func startCmdAndArgs(crd *cosmosv1.CosmosFullNode) (string, []string) {
	var (
		binary             = crd.Spec.ChainSpec.Binary
		args               = startCommandArgs(crd)
		privvalSleep int32 = 10
	)
	if v := crd.Spec.ChainSpec.PrivvalSleepSeconds; v != nil {
		privvalSleep = *v
	}

	if crd.Spec.Type == cosmosv1.Sentry && privvalSleep > 0 {
		shellBody := fmt.Sprintf(`sleep %d
%s %s`, privvalSleep, binary, strings.Join(args, " "))
		return "sh", []string{"-c", shellBody}
	}

	return binary, args
}

func startCommandArgs(crd *cosmosv1.CosmosFullNode) []string {
	args := []string{"start", "--home", ChainHomeDir(crd)}
	cfg := crd.Spec.ChainSpec
	if cfg.SkipInvariants {
		args = append(args, "--x-crisis-skip-assert-invariants")
	}
	if lvl := cfg.LogLevel; lvl != nil {
		args = append(args, "--log_level", *lvl)
	}
	if format := cfg.LogFormat; format != nil {
		args = append(args, "--log_format", *format)
	}
	if len(crd.Spec.ChainSpec.AdditionalStartArgs) > 0 {
		args = append(args, crd.Spec.ChainSpec.AdditionalStartArgs...)
	}
	return args
}

func willRestoreFromSnapshot(crd *cosmosv1.CosmosFullNode) bool {
	return crd.Spec.ChainSpec.SnapshotURL != nil || crd.Spec.ChainSpec.SnapshotScript != nil
}

func podPatch(crd *cosmosv1.CosmosFullNode) *corev1.Pod {
	tpl := crd.Spec.PodTemplate
	// For fields with sliceOrDefault if you pass nil, the field is deleted.
	spec := corev1.PodSpec{
		Affinity:                      tpl.Affinity,
		Containers:                    sliceOrDefault(tpl.Containers, []corev1.Container{}),
		ImagePullSecrets:              sliceOrDefault(tpl.ImagePullSecrets, []corev1.LocalObjectReference{}),
		InitContainers:                sliceOrDefault(tpl.InitContainers, []corev1.Container{}),
		NodeSelector:                  tpl.NodeSelector,
		Priority:                      tpl.Priority,
		PriorityClassName:             tpl.PriorityClassName,
		TerminationGracePeriodSeconds: valOrDefault(tpl.TerminationGracePeriodSeconds, ptr(int64(30))),
		Tolerations:                   sliceOrDefault(tpl.Tolerations, []corev1.Toleration{}),
		Volumes:                       sliceOrDefault(tpl.Volumes, []corev1.Volume{}),
	}
	return &corev1.Pod{Spec: spec}
}

// PVCName returns the primary PVC holding the chain data associated with the pod.
func PVCName(pod *corev1.Pod) string {
	found, ok := lo.Find(pod.Spec.Volumes, func(v corev1.Volume) bool { return v.Name == volChainHome })
	if !ok {
		return ""
	}
	if found.PersistentVolumeClaim == nil {
		return ""
	}
	return found.PersistentVolumeClaim.ClaimName
}

func buildAdditionalPod(
	crd *cosmosv1.CosmosFullNode,
	ordinal int32,
	podSpec cosmosv1.AdditionalPodSpec,
) (*corev1.Pod, error) {
	// Create a unique name for the additional pod
	name := fmt.Sprintf("%s-%d", podSpec.Name, ordinal)

	labels := defaultLabels(crd)
	labels[kube.NameLabel] = appName(crd) + "-" + podSpec.Name

	belongsTo := instanceName(crd, ordinal)

	pod := &corev1.Pod{
		TypeMeta: metav1.TypeMeta{
			Kind:       "Pod",
			APIVersion: "v1",
		},
		ObjectMeta: metav1.ObjectMeta{
			Namespace:   crd.Namespace,
			Name:        name,
			Labels:      labels,
			Annotations: make(map[string]string),
		},
		Spec: *podSpec.PodSpec.DeepCopy(),
	}

	if podSpec.PreferSameNode {
		pod.Spec.Affinity = &corev1.Affinity{
			PodAffinity: &corev1.PodAffinity{
				PreferredDuringSchedulingIgnoredDuringExecution: []corev1.WeightedPodAffinityTerm{
					{
						Weight: 100,
						PodAffinityTerm: corev1.PodAffinityTerm{
							LabelSelector: &metav1.LabelSelector{
								MatchLabels: map[string]string{
									kube.InstanceLabel: belongsTo,
								},
							},
							TopologyKey: "kubernetes.io/hostname",
						},
					},
				},
			},
		}
	}

	// Apply common labels and annotations
	preserveMergeInto(pod.Labels, podSpec.Metadata.Labels)
	preserveMergeInto(pod.Annotations, podSpec.Metadata.Annotations)

	pod.Labels[kube.InstanceLabel] = name
	pod.Labels[kube.BelongsToLabel] = belongsTo

	if len(crd.Spec.ChainSpec.Versions) > 0 {
		instanceHeight := uint64(0)
		if height, ok := crd.Status.Height[belongsTo]; ok {
			instanceHeight = height
		}
		var vrs *cosmosv1.ChainVersion
		for _, v := range crd.Spec.ChainSpec.Versions {
			if instanceHeight < v.UpgradeHeight {
				break
			}
			vrs = &v
		}
		if vrs != nil {
			setVersionedImages(pod, vrs)
		}
	}

	// Handle instance overrides if needed
	if o, ok := crd.Spec.InstanceOverrides[name]; ok {
		if o.DisableStrategy != nil {
			return nil, nil
		}
		if o.Image != "" {
			if len(pod.Spec.Containers) == 0 {
				return nil, fmt.Errorf("no containers in pod %q", name)
			}
			pod.Spec.Containers[0].Image = o.Image
		}
		if o.NodeSelector != nil {
			pod.Spec.NodeSelector = o.NodeSelector
		}
	}

	kube.NormalizeMetadata(&pod.ObjectMeta)
	return pod, nil
}
