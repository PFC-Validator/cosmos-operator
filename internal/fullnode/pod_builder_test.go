package fullnode

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	cosmosv1 "github.com/bryanlabs/cosmos-operator/api/v1"
	"github.com/bryanlabs/cosmos-operator/internal/kube"
	"github.com/bryanlabs/cosmos-operator/internal/test"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
)

func defaultCRD() cosmosv1.CosmosFullNode {
	return cosmosv1.CosmosFullNode{
		ObjectMeta: metav1.ObjectMeta{
			Name:            "osmosis",
			Namespace:       "test",
			ResourceVersion: "_resource_version_",
		},
		Spec: cosmosv1.FullNodeSpec{
			ChainSpec: cosmosv1.ChainSpec{Network: "mainnet"},
			PodTemplate: cosmosv1.PodSpec{
				Image: "busybox:v1.2.3",
				Resources: corev1.ResourceRequirements{
					Limits: map[corev1.ResourceName]resource.Quantity{
						corev1.ResourceCPU:    resource.MustParse("5"),
						corev1.ResourceMemory: resource.MustParse("5Gi"),
					},
					Requests: map[corev1.ResourceName]resource.Quantity{
						corev1.ResourceCPU:    resource.MustParse("1"),
						corev1.ResourceMemory: resource.MustParse("500M"),
					},
				},
			},
			VolumeClaimTemplate: cosmosv1.PersistentVolumeClaimSpec{
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("100Gi")},
				},
			},
		},
		Status: cosmosv1.FullNodeStatus{
			Height: make(map[string]uint64),
		},
	}
}

func TestPodBuilder(t *testing.T) {
	t.Run("happy path - critical fields", func(t *testing.T) {
		crd := defaultCRD()
		builder := NewPodBuilder(&crd)
		pod, err := builder.WithOrdinal(5).Build()
		require.NoError(t, err)

		require.Equal(t, "Pod", pod.Kind)
		require.Equal(t, "v1", pod.APIVersion)

		require.Equal(t, "test", pod.Namespace)
		require.Equal(t, "osmosis-5", pod.Name)

		require.Equal(t, "osmosis", pod.Spec.Subdomain)
		require.Equal(t, "osmosis-5", pod.Spec.Hostname)

		wantLabels := map[string]string{
			"app.kubernetes.io/instance":   "osmosis-5",
			"app.kubernetes.io/component":  "CosmosFullNode",
			"app.kubernetes.io/created-by": "cosmos-operator",
			"app.kubernetes.io/name":       "osmosis",
			"app.kubernetes.io/version":    "v1.2.3",
			"cosmos.strange.love/network":  "mainnet",
			"cosmos.strange.love/type":     "FullNode",
		}
		require.Equal(t, wantLabels, pod.Labels)
		require.NotNil(t, pod.Annotations)
		require.Empty(t, pod.Annotations)

		require.EqualValues(t, 30, *pod.Spec.TerminationGracePeriodSeconds)

		sc := pod.Spec.SecurityContext
		require.EqualValues(t, 1025, *sc.RunAsUser)
		require.EqualValues(t, 1025, *sc.RunAsGroup)
		require.EqualValues(t, 1025, *sc.FSGroup)
		require.EqualValues(t, "OnRootMismatch", *sc.FSGroupChangePolicy)
		require.True(t, *sc.RunAsNonRoot)
		require.Equal(t, corev1.SeccompProfileTypeRuntimeDefault, sc.SeccompProfile.Type)

		// Test we don't share or leak data per invocation.
		pod, err = builder.Build()
		require.NoError(t, err)
		require.Empty(t, pod.Name)

		pod, err = builder.WithOrdinal(123).Build()
		require.NoError(t, err)
		require.Equal(t, "osmosis-123", pod.Name)

		crd.Spec.Type = cosmosv1.FullNode
		pod2, err := NewPodBuilder(&crd).WithOrdinal(123).Build()
		require.NoError(t, err)
		require.Equal(t, pod, pod2)
	})

	t.Run("instanceOverrides - nodeSelector applied", func(t *testing.T) {
		crd := defaultCRD()
		crd.Spec.InstanceOverrides = map[string]cosmosv1.InstanceOverridesSpec{
			"osmosis-5": {
				NodeSelector: map[string]string{"kubernetes.io/hostname": "worker-1"},
			},
		}

		builder := NewPodBuilder(&crd)
		pod, err := builder.WithOrdinal(5).Build()
		require.NoError(t, err)

		// Verify that nodeSelector was applied from InstanceOverrides
		require.NotNil(t, pod.Spec.NodeSelector)
		require.Equal(t, "worker-1", pod.Spec.NodeSelector["kubernetes.io/hostname"])
	})

	t.Run("happy path - ports", func(t *testing.T) {
		crd := defaultCRD()
		pod, err := NewPodBuilder(&crd).Build()
		require.NoError(t, err)
		ports := pod.Spec.Containers[0].Ports

		require.Equal(t, 7, len(ports))

		for i, tt := range []struct {
			Name string
			Port int32
		}{
			{"api", 1317},
			{"rosetta", 8080},
			{"grpc", 9090},
			{"prometheus", 26660},
			{"p2p", 26656},
			{"rpc", 26657},
			{"grpc-web", 9091},
		} {
			port := ports[i]
			require.Equal(t, tt.Name, port.Name, tt)
			require.Equal(t, corev1.ProtocolTCP, port.Protocol)
			require.Equal(t, tt.Port, port.ContainerPort)
			require.Zero(t, port.HostPort)
		}
	})

	t.Run("override ports", func(t *testing.T) {
		crd := defaultCRD()
		crd.Spec.ChainSpec.Comet.RPCListenAddress = "tcp://0.0.0.0:27147"
		crd.Spec.ChainSpec.Comet.P2PListenAddress = "tcp://0.0.0.0:27146"
		pod, err := NewPodBuilder(&crd).Build()
		require.NoError(t, err)
		ports := pod.Spec.Containers[0].Ports

		require.Equal(t, 7, len(ports))

		for i, tt := range []struct {
			Name string
			Port int32
		}{
			{"api", 1317},
			{"rosetta", 8080},
			{"grpc", 9090},
			{"prometheus", 26660},
			{"p2p", 27146},
			{"rpc", 27147},
			{"grpc-web", 9091},
		} {
			port := ports[i]
			require.Equal(t, tt.Name, port.Name, tt)
			require.Equal(t, corev1.ProtocolTCP, port.Protocol)
			require.Equal(t, tt.Port, port.ContainerPort)
			require.Zero(t, port.HostPort)
		}
	})

	t.Run("ports - sentry", func(t *testing.T) {
		crd := defaultCRD()
		crd.Spec.Type = cosmosv1.Sentry

		pod, err := NewPodBuilder(&crd).Build()
		require.NoError(t, err)
		ports := pod.Spec.Containers[0].Ports

		require.Equal(t, 8, len(ports))

		got, _ := lo.Last(ports)

		require.Equal(t, "privval", got.Name)
		require.Equal(t, corev1.ProtocolTCP, got.Protocol)
		require.EqualValues(t, 1234, got.ContainerPort)
		require.Zero(t, got.HostPort)
	})

	t.Run("happy path - optional fields", func(t *testing.T) {
		optCrd := defaultCRD()

		optCrd.Spec.PodTemplate.Metadata.Labels = map[string]string{"custom": "label", kube.NameLabel: "should not see me"}
		optCrd.Spec.PodTemplate.Metadata.Annotations = map[string]string{"custom": "annotation"}

		optCrd.Spec.PodTemplate.Affinity = &corev1.Affinity{
			PodAffinity: &corev1.PodAffinity{
				RequiredDuringSchedulingIgnoredDuringExecution: []corev1.PodAffinityTerm{{TopologyKey: "affinity1"}},
			},
		}
		optCrd.Spec.PodTemplate.ImagePullPolicy = corev1.PullAlways
		optCrd.Spec.PodTemplate.ImagePullSecrets = []corev1.LocalObjectReference{{Name: "pullSecrets"}}
		optCrd.Spec.PodTemplate.NodeSelector = map[string]string{"node": "test"}
		optCrd.Spec.PodTemplate.Tolerations = []corev1.Toleration{{Key: "toleration1"}}
		optCrd.Spec.PodTemplate.PriorityClassName = "priority1"
		optCrd.Spec.PodTemplate.Priority = ptr(int32(55))
		optCrd.Spec.PodTemplate.TerminationGracePeriodSeconds = ptr(int64(40))

		builder := NewPodBuilder(&optCrd)
		pod, err := builder.WithOrdinal(9).Build()
		require.NoError(t, err)

		require.Equal(t, "label", pod.Labels["custom"])
		// Operator label takes precedence.
		require.Equal(t, "osmosis", pod.Labels[kube.NameLabel])

		require.Equal(t, "annotation", pod.Annotations["custom"])

		require.Equal(t, optCrd.Spec.PodTemplate.Affinity, pod.Spec.Affinity)
		require.Equal(t, optCrd.Spec.PodTemplate.Tolerations, pod.Spec.Tolerations)
		require.EqualValues(t, 40, *optCrd.Spec.PodTemplate.TerminationGracePeriodSeconds)
		require.Equal(t, optCrd.Spec.PodTemplate.NodeSelector, pod.Spec.NodeSelector)

		require.Equal(t, "priority1", pod.Spec.PriorityClassName)
		require.EqualValues(t, 55, *pod.Spec.Priority)
		require.Equal(t, optCrd.Spec.PodTemplate.ImagePullSecrets, pod.Spec.ImagePullSecrets)

		require.EqualValues(t, "Always", pod.Spec.Containers[0].ImagePullPolicy)
	})

	t.Run("long name", func(t *testing.T) {
		longCrd := defaultCRD()
		longCrd.Name = strings.Repeat("a", 253)

		builder := NewPodBuilder(&longCrd)
		pod, err := builder.WithOrdinal(125).Build()
		require.NoError(t, err)

		require.Regexp(t, `a.*-125`, pod.Name)

		test.RequireValidMetadata(t, pod)
	})

	t.Run("additional args", func(t *testing.T) {
		crd := defaultCRD()

		crd.Spec.ChainSpec.AdditionalStartArgs = []string{"--foo", "bar"}

		builder := NewPodBuilder(&crd)
		pod, err := builder.WithOrdinal(0).Build()
		require.NoError(t, err)

		test.RequireValidMetadata(t, pod)

		require.Equal(t, []string{"start", "--home", "/home/operator/cosmos", "--foo", "bar"}, pod.Spec.Containers[0].Args)
	})

	t.Run("containers", func(t *testing.T) {
		crd := defaultCRD()
		const wantWrkDir = "/home/operator"
		crd.Spec.ChainSpec.ChainID = "osmosis-123"
		crd.Spec.ChainSpec.Binary = "osmosisd"
		crd.Spec.ChainSpec.SnapshotURL = ptr("https://example.com/snapshot.tar")
		crd.Spec.PodTemplate.Image = "main-image:v1.2.3"
		builder := NewPodBuilder(&crd)
		pod, err := builder.WithOrdinal(6).Build()
		require.NoError(t, err)

		require.Len(t, pod.Spec.Containers, 2)

		startContainer := pod.Spec.Containers[0]
		require.Equal(t, "node", startContainer.Name)
		require.Empty(t, startContainer.ImagePullPolicy)
		require.Equal(t, crd.Spec.PodTemplate.Resources, startContainer.Resources)
		require.Equal(t, wantWrkDir, startContainer.WorkingDir)

		require.Equal(t, startContainer.Env[0].Name, "HOME")
		require.Equal(t, startContainer.Env[0].Value, "/home/operator")
		require.Equal(t, startContainer.Env[1].Name, "CHAIN_HOME")
		require.Equal(t, startContainer.Env[1].Value, "/home/operator/cosmos")
		require.Equal(t, startContainer.Env[2].Name, "GENESIS_FILE")
		require.Equal(t, startContainer.Env[2].Value, "/home/operator/cosmos/config/genesis.json")
		require.Equal(t, startContainer.Env[3].Name, "ADDRBOOK_FILE")
		require.Equal(t, startContainer.Env[3].Value, "/home/operator/cosmos/config/addrbook.json")
		require.Equal(t, startContainer.Env[4].Name, "CONFIG_DIR")
		require.Equal(t, startContainer.Env[4].Value, "/home/operator/cosmos/config")
		require.Equal(t, startContainer.Env[5].Name, "DATA_DIR")
		require.Equal(t, startContainer.Env[5].Value, "/home/operator/cosmos/data")
		require.Equal(t, envVars(&crd), startContainer.Env)

		healthContainer := pod.Spec.Containers[1]
		require.Equal(t, "healthcheck", healthContainer.Name)
		require.Equal(t, "ghcr.io/pfc-validator/cosmos-operator:latest", healthContainer.Image)
		require.Equal(t, []string{"/manager", "healthcheck", "--rpc-host", "http://localhost:26657"}, healthContainer.Command)
		require.Empty(t, healthContainer.Args)
		require.Empty(t, healthContainer.ImagePullPolicy)
		require.NotEmpty(t, healthContainer.Resources)
		require.Empty(t, healthContainer.Env)
		healthPort := corev1.ContainerPort{
			ContainerPort: 1251,
			Protocol:      "TCP",
		}
		require.Equal(t, healthPort, healthContainer.Ports[0])

		require.Len(t, lo.Map(pod.Spec.InitContainers, func(c corev1.Container, _ int) string { return c.Name }), 6)

		wantInitImages := []string{
			infraToolImage,
			"main-image:v1.2.3",
			infraToolImage,
			infraToolImage,
			infraToolImage,
			infraToolImage,
		}
		require.Equal(t, wantInitImages, lo.Map(pod.Spec.InitContainers, func(c corev1.Container, _ int) string {
			return c.Image
		}))

		for _, c := range pod.Spec.InitContainers {
			require.Equal(t, envVars(&crd), startContainer.Env, c.Name)
			require.Equal(t, wantWrkDir, c.WorkingDir)
		}

		freshCont := pod.Spec.InitContainers[0]
		require.Equal(t, "clean-init", freshCont.Name)
		home := t.TempDir()
		scratch := filepath.Join(home, ".tmp")
		require.NoError(t, os.MkdirAll(filepath.Join(scratch, "config"), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(scratch, "config", "genesis.json"), nil, 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(scratch, ".stale"), nil, 0o600))
		require.NoError(t, os.WriteFile(filepath.Join(scratch, "..stale"), nil, 0o600))
		chainData := filepath.Join(home, "chain-data")
		require.NoError(t, os.WriteFile(chainData, nil, 0o600))

		cmd := exec.CommandContext(t.Context(), freshCont.Command[0], freshCont.Args...)
		cmd.Env = append(os.Environ(), "HOME="+home)
		output, err := cmd.CombinedOutput()
		require.NoError(t, err, "%s", output)
		contents, err := os.ReadDir(scratch)
		require.NoError(t, err)
		require.Empty(t, contents)
		require.FileExists(t, chainData)
		again := exec.CommandContext(t.Context(), freshCont.Command[0], freshCont.Args...)
		again.Env = cmd.Env
		require.NoError(t, again.Run())
		require.NoError(t, os.Remove(scratch))
		require.NoError(t, os.Symlink(home, scratch))
		unsafe := exec.CommandContext(t.Context(), freshCont.Command[0], freshCont.Args...)
		unsafe.Env = cmd.Env
		require.Error(t, unsafe.Run())
		require.FileExists(t, chainData)

		initCont := pod.Spec.InitContainers[1]
		require.Contains(t, initCont.Args[1], `osmosisd init --chain-id osmosis-123 osmosis-6 --home "$CHAIN_HOME"`)
		require.Contains(t, initCont.Args[1], `osmosisd init --chain-id osmosis-123 osmosis-6 --home "$HOME/.tmp"`)

		mergeConfig1 := pod.Spec.InitContainers[3]
		// The order of config-merge arguments is important. Rightmost takes precedence.
		require.Contains(t, mergeConfig1.Args[1], `echo Using default address book`)

		mergeConfig := pod.Spec.InitContainers[4]
		// The order of config-merge arguments is important. Rightmost takes precedence.
		require.Contains(t, mergeConfig.Args[1], `config-merge -f toml "$TMP_DIR/config.toml" "$OVERLAY_DIR/config-overlay.toml" > "$CONFIG_DIR/config.toml"`)
		require.Contains(t, mergeConfig.Args[1], `config-merge -f toml "$TMP_DIR/app.toml" "$OVERLAY_DIR/app-overlay.toml" > "$CONFIG_DIR/app.toml`)
	})

	t.Run("containers - configured home dir", func(t *testing.T) {
		crd := defaultCRD()
		crd.Spec.ChainSpec.HomeDir = ".osmosisd"
		builder := NewPodBuilder(&crd)
		pod, err := builder.WithOrdinal(6).Build()
		require.NoError(t, err)

		require.Len(t, pod.Spec.Containers, 2)

		container := pod.Spec.Containers[0]
		require.Equal(t, "node", container.Name)
		require.Empty(t, container.ImagePullPolicy)
		require.Equal(t, crd.Spec.PodTemplate.Resources, container.Resources)

		require.Equal(t, container.Env[0].Name, "HOME")
		require.Equal(t, container.Env[0].Value, "/home/operator")
		require.Equal(t, container.Env[1].Name, "CHAIN_HOME")
		require.Equal(t, container.Env[1].Value, "/home/operator/.osmosisd")
		require.Equal(t, container.Env[2].Name, "GENESIS_FILE")
		require.Equal(t, container.Env[2].Value, "/home/operator/.osmosisd/config/genesis.json")
		require.Equal(t, container.Env[3].Name, "ADDRBOOK_FILE")
		require.Equal(t, container.Env[3].Value, "/home/operator/.osmosisd/config/addrbook.json")
		require.Equal(t, container.Env[4].Name, "CONFIG_DIR")
		require.Equal(t, container.Env[4].Value, "/home/operator/.osmosisd/config")
		require.Equal(t, container.Env[5].Name, "DATA_DIR")
		require.Equal(t, container.Env[5].Value, "/home/operator/.osmosisd/data")

		require.NotEmpty(t, pod.Spec.InitContainers)

		for _, c := range pod.Spec.InitContainers {
			require.Equal(t, container.Env, c.Env, c.Name)
		}
	})

	t.Run("volumes", func(t *testing.T) {
		crd := defaultCRD()
		builder := NewPodBuilder(&crd)
		pod, err := builder.WithOrdinal(5).Build()
		require.NoError(t, err)

		vols := pod.Spec.Volumes
		require.Equal(t, 5, len(vols))

		require.Equal(t, "vol-chain-home", vols[0].Name)
		require.Equal(t, "pvc-osmosis-5", vols[0].PersistentVolumeClaim.ClaimName)

		require.Equal(t, "vol-tmp", vols[1].Name)
		require.NotNil(t, vols[1].EmptyDir)

		require.Equal(t, "vol-config", vols[2].Name)
		require.Equal(t, "osmosis-5", vols[2].ConfigMap.Name)
		wantItems := []corev1.KeyToPath{
			{Key: "config-overlay.toml", Path: "config-overlay.toml"},
			{Key: "app-overlay.toml", Path: "app-overlay.toml"},
		}
		require.Equal(t, wantItems, vols[2].ConfigMap.Items,
			"node key must not be projected from the ConfigMap")

		// The node key is the pod's p2p identity, so it comes from a Secret.
		require.Equal(t, "vol-node-key", vols[3].Name)
		require.NotNil(t, vols[3].Secret)
		require.Equal(t, "osmosis-5-node-key", vols[3].Secret.SecretName)
		require.Equal(t, []corev1.KeyToPath{{Key: "node_key.json", Path: "node_key.json"}}, vols[3].Secret.Items)
		// Secret volume files are owned root:fsGroup, so group read is required for the
		// container user to read its own key.
		require.Equal(t, int32(0440), *vols[3].Secret.DefaultMode)

		// Required for statesync
		require.Equal(t, "vol-system-tmp", vols[4].Name)
		require.NotNil(t, vols[4].EmptyDir)

		require.Equal(t, len(pod.Spec.Containers), 2)

		c := pod.Spec.Containers[0]
		require.Equal(t, "node", c.Name) // Sanity check

		require.Len(t, c.VolumeMounts, 2)
		mount := c.VolumeMounts[0]
		require.Equal(t, "vol-chain-home", mount.Name)
		require.Equal(t, "/home/operator/cosmos", mount.MountPath)
		require.False(t, mount.ReadOnly)

		mount = c.VolumeMounts[1]
		require.Equal(t, "vol-system-tmp", mount.Name)
		require.Equal(t, "/tmp", mount.MountPath)
		require.False(t, mount.ReadOnly)

		// healtcheck sidecar
		c = pod.Spec.Containers[1]
		require.Equal(t, 1, len(c.VolumeMounts))
		require.Equal(t, "healthcheck", c.Name) // Sanity check
		mount = c.VolumeMounts[0]
		require.Equal(t, "vol-chain-home", mount.Name)
		require.Equal(t, "/home/operator/cosmos", mount.MountPath)
		require.True(t, mount.ReadOnly)

		for _, c := range pod.Spec.InitContainers {
			// chain-home, system-tmp, tmp, config, node-key
			require.Len(t, c.VolumeMounts, 5)
			mount := c.VolumeMounts[0]
			require.Equal(t, "vol-chain-home", mount.Name, c.Name)
			require.Equal(t, "/home/operator/cosmos", mount.MountPath, c.Name)

			mount = c.VolumeMounts[1]
			require.Equal(t, "vol-system-tmp", mount.Name, c.Name)
			require.Equal(t, "/tmp", mount.MountPath, c.Name)

			mount = c.VolumeMounts[2]
			require.Equal(t, "vol-tmp", mount.Name, c.Name)
			require.Equal(t, "/home/operator/.tmp", mount.MountPath, c.Name)

			mount = c.VolumeMounts[3]
			require.Equal(t, "vol-config", mount.Name, c.Name)
			require.Equal(t, "/home/operator/.config", mount.MountPath, c.Name)
		}
	})

	t.Run("start container command", func(t *testing.T) {
		const defaultHome = "/home/operator/cosmos"

		cmdCrd := defaultCRD()
		cmdCrd.Spec.ChainSpec.Binary = "gaiad"
		cmdCrd.Spec.PodTemplate.Image = "ghcr.io/cosmoshub:v1.2.3"

		pod, err := NewPodBuilder(&cmdCrd).WithOrdinal(1).Build()
		require.NoError(t, err)
		c := pod.Spec.Containers[0]

		require.Equal(t, "ghcr.io/cosmoshub:v1.2.3", c.Image)

		require.Equal(t, []string{"gaiad"}, c.Command)
		require.Equal(t, []string{"start", "--home", defaultHome}, c.Args)

		cmdCrd.Spec.ChainSpec.SkipInvariants = true
		pod, err = NewPodBuilder(&cmdCrd).WithOrdinal(1).Build()
		require.NoError(t, err)
		c = pod.Spec.Containers[0]

		require.Equal(t, []string{"gaiad"}, c.Command)
		require.Equal(t, []string{"start", "--home", defaultHome, "--x-crisis-skip-assert-invariants"}, c.Args)

		cmdCrd.Spec.ChainSpec.LogLevel = ptr("debug")
		cmdCrd.Spec.ChainSpec.LogFormat = ptr("json")
		pod, err = NewPodBuilder(&cmdCrd).WithOrdinal(1).Build()
		require.NoError(t, err)
		c = pod.Spec.Containers[0]

		require.Equal(t, []string{"start", "--home", defaultHome, "--x-crisis-skip-assert-invariants", "--log_level", "debug", "--log_format", "json"}, c.Args)

		cmdCrd.Spec.ChainSpec.HomeDir = ".other"
		pod, err = NewPodBuilder(&cmdCrd).WithOrdinal(1).Build()
		require.NoError(t, err)

		c = pod.Spec.Containers[0]
		require.Equal(t, []string{"start", "--home", "/home/operator/.other", "--x-crisis-skip-assert-invariants", "--log_level", "debug", "--log_format", "json"}, c.Args)
	})

	t.Run("sentry start container command ", func(t *testing.T) {
		cmdCrd := defaultCRD()
		cmdCrd.Spec.ChainSpec.Binary = "gaiad"
		cmdCrd.Spec.Type = cosmosv1.Sentry

		pod, err := NewPodBuilder(&cmdCrd).WithOrdinal(1).Build()
		require.NoError(t, err)
		c := pod.Spec.Containers[0]

		require.Equal(t, []string{"sh"}, c.Command)
		const wantBody1 = `sleep 10
gaiad start --home /home/operator/cosmos`
		require.Equal(t, []string{"-c", wantBody1}, c.Args)

		cmdCrd.Spec.ChainSpec.PrivvalSleepSeconds = ptr(int32(60))
		pod, err = NewPodBuilder(&cmdCrd).WithOrdinal(1).Build()
		require.NoError(t, err)
		c = pod.Spec.Containers[0]

		const wantBody2 = `sleep 60
gaiad start --home /home/operator/cosmos`
		require.Equal(t, []string{"-c", wantBody2}, c.Args)

		cmdCrd.Spec.ChainSpec.PrivvalSleepSeconds = ptr(int32(0))
		pod, err = NewPodBuilder(&cmdCrd).WithOrdinal(1).Build()
		require.NoError(t, err)
		c = pod.Spec.Containers[0]

		require.Equal(t, []string{"gaiad"}, c.Command)
	})

	t.Run("rpc probes", func(t *testing.T) {
		crd := defaultCRD()
		builder := NewPodBuilder(&crd)
		pod, err := builder.WithOrdinal(1).Build()
		require.NoError(t, err)

		want := &corev1.Probe{
			ProbeHandler: corev1.ProbeHandler{
				HTTPGet: &corev1.HTTPGetAction{
					Path:   "/health",
					Port:   intstr.FromInt(26657),
					Scheme: "HTTP",
				},
			},
			InitialDelaySeconds: 1,
			TimeoutSeconds:      10,
			PeriodSeconds:       10,
			SuccessThreshold:    1,
			FailureThreshold:    5,
		}
		got := pod.Spec.Containers[0].ReadinessProbe

		require.Equal(t, want, got)

		want = &corev1.Probe{
			ProbeHandler: corev1.ProbeHandler{
				HTTPGet: &corev1.HTTPGetAction{
					Path:   "/",
					Port:   intstr.FromInt(1251),
					Scheme: "HTTP",
				},
			},
			InitialDelaySeconds: 1,
			TimeoutSeconds:      10,
			PeriodSeconds:       10,
			SuccessThreshold:    1,
			FailureThreshold:    3,
		}
		got = pod.Spec.Containers[1].ReadinessProbe

		require.Equal(t, want, got)
	})

	t.Run("probe strategy", func(t *testing.T) {
		crd := defaultCRD()
		crd.Spec.PodTemplate.Probes = cosmosv1.FullNodeProbesSpec{Strategy: cosmosv1.FullNodeProbeStrategyNone}

		builder := NewPodBuilder(&crd)
		pod, err := builder.WithOrdinal(1).Build()
		require.NoError(t, err)

		for i, cont := range pod.Spec.Containers {
			require.Nilf(t, cont.ReadinessProbe, "container %d", i)
		}

		require.Equal(t, 2, len(pod.Spec.Containers))
		require.Equal(t, "node", pod.Spec.Containers[0].Name)

		sidecar := pod.Spec.Containers[1]
		require.Equal(t, "healthcheck", sidecar.Name)
		require.Nil(t, sidecar.ReadinessProbe)

		crd.Spec.PodTemplate.Probes = cosmosv1.FullNodeProbesSpec{Strategy: cosmosv1.FullNodeProbeStrategyReachable}

		builder = NewPodBuilder(&crd)
		pod, err = builder.WithOrdinal(1).Build()
		require.NoError(t, err)

		require.NotNilf(t, pod.Spec.Containers[0].ReadinessProbe, "container 0")
		require.Nilf(t, pod.Spec.Containers[1].ReadinessProbe, "container 1")

		crd.Spec.PodTemplate.Probes = cosmosv1.FullNodeProbesSpec{Strategy: cosmosv1.FullNodeProbeStrategyInSync}

		builder = NewPodBuilder(&crd)
		pod, err = builder.WithOrdinal(1).Build()
		require.NoError(t, err)

		require.NotNilf(t, pod.Spec.Containers[0].ReadinessProbe, "container 0")
		require.NotNilf(t, pod.Spec.Containers[1].ReadinessProbe, "container 1")
	})

	t.Run("strategic merge fields", func(t *testing.T) {
		crd := defaultCRD()
		crd.Spec.PodTemplate.Volumes = []corev1.Volume{
			{Name: "foo-vol", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
		}
		crd.Spec.PodTemplate.InitContainers = []corev1.Container{
			{Name: "chain-init", Image: "foo:latest", VolumeMounts: []corev1.VolumeMount{
				{Name: "foo-vol", MountPath: "/foo"}, // Should be merged with existing.
			}},
			{Name: "new-init", Image: "new-init:latest"}, // New container.
		}
		crd.Spec.PodTemplate.Containers = []corev1.Container{
			{Name: "node", VolumeMounts: []corev1.VolumeMount{
				{Name: "foo-vol", MountPath: "/foo"}, // Should be merged with existing.
			}},
			{Name: "new-sidecar", Image: "new-sidecar:latest"}, // New container.
		}

		builder := NewPodBuilder(&crd)
		pod, err := builder.WithOrdinal(0).Build()
		require.NoError(t, err)

		vols := lo.SliceToMap(pod.Spec.Volumes, func(v corev1.Volume) (string, corev1.Volume) { return v.Name, v })
		require.ElementsMatch(t, []string{"foo-vol", "vol-tmp", "vol-system-tmp", "vol-config", "vol-node-key", "vol-chain-home"}, lo.Keys(vols))
		require.Equal(t, &corev1.EmptyDirVolumeSource{}, vols["foo-vol"].EmptyDir)

		containers := lo.SliceToMap(pod.Spec.Containers, func(c corev1.Container) (string, corev1.Container) { return c.Name, c })
		require.ElementsMatch(t, []string{"node", "new-sidecar", "healthcheck"}, lo.Keys(containers))

		extraVol := lo.Filter(containers["node"].VolumeMounts, func(vm corev1.VolumeMount, _ int) bool { return vm.Name == "foo-vol" })
		require.Equal(t, "/foo", extraVol[0].MountPath)

		initConts := lo.SliceToMap(pod.Spec.InitContainers, func(c corev1.Container) (string, corev1.Container) { return c.Name, c })
		require.ElementsMatch(t, []string{"clean-init", "chain-init", "new-init", "genesis-init", "addrbook-init", "config-merge"}, lo.Keys(initConts))
		require.Equal(t, "foo:latest", initConts["chain-init"].Image)
	})

	t.Run("containers with chain spec versions", func(t *testing.T) {
		crd := defaultCRD()
		crd.Spec.PodTemplate.Volumes = []corev1.Volume{
			{Name: "foo-vol", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
		}
		crd.Spec.PodTemplate.InitContainers = []corev1.Container{
			{Name: "chain-init", Image: "foo:latest", VolumeMounts: []corev1.VolumeMount{
				{Name: "foo-vol", MountPath: "/foo"}, // Should be merged with existing.
			}},
			{Name: "new-init", Image: "new-init:latest"}, // New container.
		}
		crd.Spec.PodTemplate.Containers = []corev1.Container{
			{Name: "node", VolumeMounts: []corev1.VolumeMount{
				{Name: "foo-vol", MountPath: "/foo"}, // Should be merged with existing.
			}},
			{Name: "new-sidecar", Image: "new-sidecar:latest"}, // New container.
		}
		crd.Spec.ChainSpec.Versions = []cosmosv1.ChainVersion{
			{
				UpgradeHeight: 0,
				Image:         "image:v1.0.0",
			},
			{
				UpgradeHeight: 100,
				Image:         "image:v2.0.0",
			},
			{
				UpgradeHeight: 300,
				Image:         "image:v3.0.0",
				InitContainers: map[string]string{
					"chain-init": "chain-init:v3.0.0",
					"new-init":   "new-init:v3.0.0",
				},
				Containers: map[string]string{
					"new-sidecar": "new-sidecar:v3.0.0",
				},
			},
			{
				UpgradeHeight: 400,
				Image:         "image:v4.0.0",
			},
		}

		crd.Status.Height = map[string]uint64{
			"osmosis-0": 1,
			"osmosis-1": 150,
			"osmosis-2": 300,
		}

		builder := NewPodBuilder(&crd)

		pod0, err := builder.WithOrdinal(0).Build()
		require.NoError(t, err)

		containers := lo.SliceToMap(pod0.Spec.Containers, func(c corev1.Container) (string, corev1.Container) { return c.Name, c })
		require.ElementsMatch(t, []string{"node", "new-sidecar", "healthcheck", "version-reader-interval", "version-check-interval"}, lo.Keys(containers))

		initContainers := lo.SliceToMap(pod0.Spec.InitContainers, func(c corev1.Container) (string, corev1.Container) { return c.Name, c })
		require.ElementsMatch(t, []string{"chain-init", "new-init", "genesis-init", "addrbook-init", "config-merge", "version-reader", "version-check", "clean-init"}, lo.Keys(initContainers))

		require.Equal(t, "osmosis-0", pod0.Name)

		require.Equal(t, "node", pod0.Spec.Containers[0].Name)
		require.Equal(t, "image:v1.0.0", pod0.Spec.Containers[0].Image)

		require.Equal(t, "chain-init", pod0.Spec.InitContainers[1].Name)
		require.Equal(t, "image:v1.0.0", pod0.Spec.InitContainers[1].Image)

		pod1, err := builder.WithOrdinal(1).Build()
		require.NoError(t, err)

		require.Equal(t, "osmosis-1", pod1.Name)

		require.Equal(t, "node", pod1.Spec.Containers[0].Name)
		require.Equal(t, "image:v2.0.0", pod1.Spec.Containers[0].Image)

		require.Equal(t, "chain-init", pod1.Spec.InitContainers[1].Name)
		require.Equal(t, "image:v2.0.0", pod1.Spec.InitContainers[1].Image)

		pod2, err := builder.WithOrdinal(2).Build()
		require.NoError(t, err)

		require.Equal(t, "osmosis-2", pod2.Name)

		require.Equal(t, "node", pod2.Spec.Containers[0].Name)
		require.Equal(t, "image:v3.0.0", pod2.Spec.Containers[0].Image)

		require.Equal(t, "new-sidecar", pod2.Spec.Containers[1].Name)
		require.Equal(t, "new-sidecar:v3.0.0", pod2.Spec.Containers[1].Image)

		require.Equal(t, "chain-init", pod2.Spec.InitContainers[1].Name)
		require.Equal(t, "chain-init:v3.0.0", pod2.Spec.InitContainers[1].Image)

		require.Equal(t, "new-init", pod2.Spec.InitContainers[2].Name)
		require.Equal(t, "new-init:v3.0.0", pod2.Spec.InitContainers[2].Image)

		crd.Status.Height["osmosis-2"] = 400
		pod2, err = builder.WithOrdinal(2).Build()
		require.NoError(t, err)

		require.Equal(t, "osmosis-2", pod2.Name)

		require.Equal(t, "node", pod2.Spec.Containers[0].Name)
		require.Equal(t, "image:v4.0.0", pod2.Spec.Containers[0].Image)

		require.Equal(t, "new-sidecar", pod2.Spec.Containers[1].Name)
		require.Equal(t, "new-sidecar:latest", pod2.Spec.Containers[1].Image)

		require.Equal(t, "chain-init", pod2.Spec.InitContainers[1].Name)
		require.Equal(t, "image:v4.0.0", pod2.Spec.InitContainers[1].Image)

		require.Equal(t, "new-init", pod2.Spec.InitContainers[2].Name)
		require.Equal(t, "new-init:latest", pod2.Spec.InitContainers[2].Image)
	})
}

func TestPodBuilder_SnapshotRestoreCPU(t *testing.T) {
	crd := defaultCRD()
	crd.Spec.ChainSpec.SnapshotURL = ptr("https://example.com/snapshot.tar.gz")
	crd.Spec.PodTemplate.Resources = corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m"), corev1.ResourceMemory: resource.MustParse("3Gi")},
		Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1"), corev1.ResourceMemory: resource.MustParse("8Gi")},
	}

	for _, tc := range []struct {
		name       string
		kind       string
		useNodeCPU string
		wantCPU    bool
	}{
		{name: "tenant feature disabled", kind: cosmosv1.TenantCosmosFullNodeKind},
		{name: "tenant feature enabled", kind: cosmosv1.TenantCosmosFullNodeKind, useNodeCPU: "true", wantCPU: true},
		{name: "standard controller ignores feature", kind: cosmosv1.CosmosFullNodeController, useNodeCPU: "true"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("OPERATOR_KIND", tc.kind)
			t.Setenv("TENANT_SNAPSHOT_RESTORE_USE_NODE_CPU", tc.useNodeCPU)
			pod, err := NewPodBuilder(&crd).WithOrdinal(0).Build()
			require.NoError(t, err)
			restore, found := lo.Find(pod.Spec.InitContainers, func(c corev1.Container) bool { return c.Name == "snapshot-restore" })
			require.True(t, found)
			if tc.wantCPU {
				require.Equal(t, corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("500m")}, restore.Resources.Requests)
				require.Equal(t, corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")}, restore.Resources.Limits)
			} else {
				require.Empty(t, restore.Resources.Requests)
				require.Empty(t, restore.Resources.Limits)
			}
		})
	}
}

func TestPodBuilderRejectsInvalidSnapshotMirrors(t *testing.T) {
	crd := defaultCRD()
	crd.Spec.ChainSpec.SnapshotURL = ptr("https://example.com/snapshot.tar.gz")
	crd.Spec.ChainSpec.SnapshotMirrorURLs = []string{"http://cache/snapshot.tar.gz"}

	_, err := NewPodBuilder(&crd).WithOrdinal(0).Build()
	require.ErrorContains(t, err, "snapshot mirror URLs require snapshot URL and SHA-256")
}

func TestPodBuilder_TenantExternalIdentity(t *testing.T) {
	t.Setenv("OPERATOR_KIND", cosmosv1.TenantCosmosFullNodeKind)

	crd := defaultCRD()
	crd.Name = "val-a"
	crd.Namespace = "pledgeway-network"
	pod, err := NewPodBuilder(&crd).WithOrdinal(0).Build()
	require.NoError(t, err)

	volume, ok := lo.Find(pod.Spec.Volumes, func(volume corev1.Volume) bool { return volume.Name == volNodeKey })
	require.True(t, ok)
	require.Equal(t, "val-a-0-identity", volume.Secret.SecretName)
	require.Equal(t, []corev1.KeyToPath{
		{Key: nodeKeyFile, Path: nodeKeyFile},
		{Key: privValidatorKeyFile, Path: privValidatorKeyFile},
		{Key: privValidatorStateFile, Path: privValidatorStateFile},
	}, volume.Secret.Items)
	require.NotNil(t, volume.Secret.Optional)
	require.True(t, *volume.Secret.Optional)

	configMerge, ok := lo.Find(pod.Spec.InitContainers, func(container corev1.Container) bool {
		return container.Name == "config-merge"
	})
	require.True(t, ok)
	require.Contains(t, configMerge.Args[1], `cp "$NODE_KEY_DIR/priv_validator_key.json" "$CONFIG_DIR/priv_validator_key.json"`)
	require.Contains(t, configMerge.Args[1], `chmod 600 "$CONFIG_DIR/priv_validator_key.json"`)

	stateInit, ok := lo.Find(pod.Spec.InitContainers, func(container corev1.Container) bool {
		return container.Name == "validator-state-init"
	})
	require.True(t, ok)
	require.Contains(t, stateInit.Args[1], "Refusing conflicting validator state")
	require.Contains(t, stateInit.Args[1], "Retaining newer on-volume validator signing state")
}

func TestTenantValidatorStateScript(t *testing.T) {
	const (
		older = `{"height":"10","round":0,"step":3,"signature":"AA==","signbytes":"AA=="}`
		newer = `{"height":"11","round":0,"step":1,"signature":"AQ==","signbytes":"AQ=="}`
	)

	run := func(t *testing.T, source, target string) ([]byte, error) {
		t.Helper()
		home := t.TempDir()
		data := filepath.Join(home, "chain", "data")
		require.NoError(t, os.MkdirAll(filepath.Join(home, ".node-key"), 0o700))
		require.NoError(t, os.MkdirAll(data, 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(home, ".node-key", privValidatorStateFile), []byte(source), 0o600))
		if target != "" {
			require.NoError(t, os.WriteFile(filepath.Join(data, privValidatorStateFile), []byte(target), 0o600))
		}
		cmd := exec.CommandContext(t.Context(), "sh", "-c", tenantValidatorStateScript)
		cmd.Env = append(os.Environ(), "HOME="+home, "DATA_DIR="+data)
		err := cmd.Run()
		content, readErr := os.ReadFile(filepath.Join(data, privValidatorStateFile))
		require.NoError(t, readErr)
		return content, err
	}

	t.Run("initializes absent state", func(t *testing.T) {
		got, err := run(t, older, "")
		require.NoError(t, err)
		require.JSONEq(t, older, string(got))
	})

	t.Run("advances older on-volume state", func(t *testing.T) {
		got, err := run(t, newer, older)
		require.NoError(t, err)
		require.JSONEq(t, newer, string(got))
	})

	t.Run("retains newer on-volume state", func(t *testing.T) {
		got, err := run(t, older, newer)
		require.NoError(t, err)
		require.JSONEq(t, newer, string(got))
	})

	t.Run("rejects conflicting evidence at the same HRS", func(t *testing.T) {
		conflict := `{"height":"10","round":0,"step":3,"signature":"Ag==","signbytes":"Ag=="}`
		got, err := run(t, older, conflict)
		require.Error(t, err)
		require.JSONEq(t, conflict, string(got))
	})
}

func TestTenantPodTokenIsolation(t *testing.T) {
	t.Setenv("OPERATOR_KIND", cosmosv1.TenantCosmosFullNodeKind)
	crd := defaultCRD()
	crd.Spec.ChainSpec.Versions = []cosmosv1.ChainVersion{{UpgradeHeight: 1, Image: "busybox:v2"}}

	pod, err := NewPodBuilder(&crd).WithOrdinal(0).Build()
	require.NoError(t, err)
	require.NotNil(t, pod.Spec.AutomountServiceAccountToken)
	require.False(t, *pod.Spec.AutomountServiceAccountToken)

	assertNoToken := func(container corev1.Container) {
		for _, mount := range container.VolumeMounts {
			require.NotEqual(t, volVersionAPI, mount.Name, container.Name)
		}
	}
	assertNoToken(pod.Spec.Containers[0]) // untrusted chain binary
	assertNoToken(pod.Spec.Containers[1]) // healthcheck needs no API access
	for _, container := range append(append([]corev1.Container{}, pod.Spec.InitContainers...), pod.Spec.Containers...) {
		require.NotNil(t, container.SecurityContext, container.Name)
		require.False(t, *container.SecurityContext.AllowPrivilegeEscalation, container.Name)
		require.False(t, *container.SecurityContext.Privileged, container.Name)
		require.True(t, *container.SecurityContext.RunAsNonRoot, container.Name)
		require.Equal(t, []corev1.Capability{"ALL"}, container.SecurityContext.Capabilities.Drop, container.Name)
	}
	for _, initContainer := range pod.Spec.InitContainers {
		if initContainer.Name == "version-check" {
			require.Contains(t, initContainer.VolumeMounts, versionAPIVolumeMount())
		} else {
			assertNoToken(initContainer)
		}
		if initContainer.Name == "genesis-init" || initContainer.Name == "addrbook-init" || initContainer.Name == "config-merge" {
			require.Equal(t, tenantInfraToolImage, initContainer.Image)
		}
	}
	assertNoToken(pod.Spec.Containers[2])
	require.Contains(t, pod.Spec.Containers[3].VolumeMounts, versionAPIVolumeMount())

	volume, ok := lo.Find(pod.Spec.Volumes, func(volume corev1.Volume) bool { return volume.Name == volVersionAPI })
	require.True(t, ok)
	require.NotNil(t, volume.Projected)
	require.Len(t, volume.Projected.Sources, 3)
}

func TestChainHomeDir(t *testing.T) {
	crd := defaultCRD()
	require.Equal(t, "/home/operator/cosmos", ChainHomeDir(&crd))

	crd.Spec.ChainSpec.HomeDir = ".gaia"
	require.Equal(t, "/home/operator/.gaia", ChainHomeDir(&crd))
}

func TestPVCName(t *testing.T) {
	crd := defaultCRD()
	builder := NewPodBuilder(&crd)
	pod, err := builder.WithOrdinal(5).Build()
	require.NoError(t, err)

	require.Equal(t, "pvc-osmosis-5", PVCName(pod))

	pod.Spec.Volumes = append([]corev1.Volume{{Name: "foo"}}, pod.Spec.Volumes...)

	require.Equal(t, "pvc-osmosis-5", PVCName(pod))
}

func TestResolveOperatorImage(t *testing.T) {
	// Discovery state is package level, so reset it around each case and restore it afterwards.
	saved, savedRef := discoveredOperatorImageRepo.Load(), discoveredOperatorImageRef.Load()
	t.Cleanup(func() {
		discoveredOperatorImageRepo, discoveredOperatorImageRef = atomic.Value{}, atomic.Value{}
		if saved != nil {
			discoveredOperatorImageRepo.Store(saved)
		}
		if savedRef != nil {
			discoveredOperatorImageRef.Store(savedRef)
		}
	})
	reset := func() { discoveredOperatorImageRepo, discoveredOperatorImageRef = atomic.Value{}, atomic.Value{} }
	const pinned = "ghcr.io/someone/their-fork:v1.2.3@sha256:adbbb3bc3f407e819371bbf5c6d3aed98eca7334768393e0821c1b7ac9ce04dd"

	t.Run("defaults to the historical repo", func(t *testing.T) {
		reset()
		t.Setenv("OPERATOR_IMAGE_REPO", "")
		require.True(t, strings.HasPrefix(resolveOperatorImage(nil), "ghcr.io/pfc-validator/cosmos-operator:"))
	})

	t.Run("honors the override so CI and the operator can disagree on repo name", func(t *testing.T) {
		reset()
		t.Setenv("OPERATOR_IMAGE_REPO", "ghcr.io/pfc-validator/cosmos-operator-contrib")
		require.True(t, strings.HasPrefix(resolveOperatorImage(nil), "ghcr.io/pfc-validator/cosmos-operator-contrib:"))
	})

	t.Run("prefers a discovered repo over the compiled default", func(t *testing.T) {
		reset()
		t.Setenv("OPERATOR_IMAGE_REPO", "")
		SetOperatorImageRepo("ghcr.io/someone/their-fork")
		require.True(t, strings.HasPrefix(resolveOperatorImage(nil), "ghcr.io/someone/their-fork:"))
	})

	t.Run("env var wins over discovery", func(t *testing.T) {
		reset()
		SetOperatorImageRepo("ghcr.io/someone/their-fork")
		t.Setenv("OPERATOR_IMAGE_REPO", "ghcr.io/explicit/pin")
		require.True(t, strings.HasPrefix(resolveOperatorImage(nil), "ghcr.io/explicit/pin:"))
	})

	t.Run("a failed discovery does not erase a good value", func(t *testing.T) {
		reset()
		t.Setenv("OPERATOR_IMAGE_REPO", "")
		SetOperatorImageRepo("ghcr.io/someone/their-fork")
		SetOperatorImageRepo("")
		require.True(t, strings.HasPrefix(resolveOperatorImage(nil), "ghcr.io/someone/their-fork:"))
	})

	t.Run("per-CR pin wins over env var and discovery", func(t *testing.T) {
		reset()
		t.Setenv("OPERATOR_IMAGE_REPO", "ghcr.io/explicit/pin")
		SetOperatorImage(pinned)
		crd := defaultCRD()
		crd.Spec.InjectedImages = &cosmosv1.InjectedImagesSpec{Operator: ptr("ghcr.io/someone/their-fork:v1.9.9@sha256:deadbeef")}
		require.Equal(t, "ghcr.io/someone/their-fork:v1.9.9@sha256:deadbeef", resolveOperatorImage(&crd))
	})

	t.Run("per-CR pin absent leaves resolution untouched", func(t *testing.T) {
		reset()
		t.Setenv("OPERATOR_IMAGE_REPO", "ghcr.io/explicit/pin")
		crd := defaultCRD()
		require.True(t, strings.HasPrefix(resolveOperatorImage(&crd), "ghcr.io/explicit/pin:"))
	})

	t.Run("reuses a digest-pinned operator image as is", func(t *testing.T) {
		reset()
		t.Setenv("OPERATOR_IMAGE_REPO", "")
		SetOperatorImage(pinned)
		require.Equal(t, pinned, resolveOperatorImage(nil))
	})

	t.Run("a tag-only operator image still contributes its repo", func(t *testing.T) {
		reset()
		t.Setenv("OPERATOR_IMAGE_REPO", "")
		SetOperatorImage("ghcr.io/someone/their-fork:v1.2.3")
		require.True(t, strings.HasPrefix(resolveOperatorImage(nil), "ghcr.io/someone/their-fork:"))
		require.NotContains(t, resolveOperatorImage(nil), "@")
	})

	t.Run("env var wins over a pinned image", func(t *testing.T) {
		reset()
		SetOperatorImage(pinned)
		t.Setenv("OPERATOR_IMAGE_REPO", "ghcr.io/explicit/pin")
		require.True(t, strings.HasPrefix(resolveOperatorImage(nil), "ghcr.io/explicit/pin:"))
	})

	t.Run("tenant mode keeps the digest pin even when the env var is set", func(t *testing.T) {
		reset()
		t.Setenv("OPERATOR_KIND", cosmosv1.TenantCosmosFullNodeKind)
		t.Setenv("OPERATOR_IMAGE_REPO", "ghcr.io/explicit/pin")
		SetOperatorImage(pinned)
		require.Equal(t, pinned, resolveOperatorImage(nil))

		crd := defaultCRD()
		crd.Spec.ChainSpec.Versions = []cosmosv1.ChainVersion{{UpgradeHeight: 1, Image: "busybox:v2"}}
		pod, err := NewPodBuilder(&crd).WithOrdinal(0).Build()
		require.NoError(t, err)
		for _, c := range append(append([]corev1.Container{}, pod.Spec.InitContainers...), pod.Spec.Containers...) {
			if c.Name == "version-check" || c.Name == "version-check-interval" {
				require.Equal(t, pinned, c.Image, c.Name)
			}
		}
	})
}

func TestRepoFromImageRef(t *testing.T) {
	for _, tt := range []struct {
		name  string
		image string
		want  string
	}{
		{"tagged", "ghcr.io/pfc-validator/cosmos-operator:v0.25.3", "ghcr.io/pfc-validator/cosmos-operator"},
		{"no tag", "ghcr.io/pfc-validator/cosmos-operator", "ghcr.io/pfc-validator/cosmos-operator"},
		{"digest", "ghcr.io/pfc-validator/cosmos-operator@sha256:abc123", "ghcr.io/pfc-validator/cosmos-operator"},
		{"registry port with tag", "localhost:5000/cosmos-operator:v1", "localhost:5000/cosmos-operator"},
		// The final colon belongs to the registry port, not a tag, so nothing may be stripped.
		{"registry port without tag", "localhost:5000/cosmos-operator", "localhost:5000/cosmos-operator"},
		{"docker hub short form", "pfc-validator/cosmos-operator:latest", "pfc-validator/cosmos-operator"},
		{"empty", "", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, RepoFromImageRef(tt.image))
		})
	}
}

func TestVersionMountBoundaries(t *testing.T) {
	for _, kind := range []string{cosmosv1.CosmosFullNodeController, cosmosv1.CanaryCosmosFullNodeKind, cosmosv1.TenantCosmosFullNodeKind} {
		t.Run(kind, func(t *testing.T) {
			t.Setenv("OPERATOR_KIND", kind)
			cr := defaultCRD()
			build := func() *corev1.Pod {
				pod, err := NewPodBuilder(&cr).WithOrdinal(0).Build()
				require.NoError(t, err)
				require.Equal(t, ptr(false), pod.Spec.AutomountServiceAccountToken)
				return pod
			}
			plain := build()
			for _, v := range plain.Spec.Volumes {
				require.Nil(t, v.Projected)
			}
			cr.Spec.ChainSpec.Versions = []cosmosv1.ChainVersion{{Image: "test:v1"}}
			cr.Spec.ChainSpec.DatabaseBackend = ptr("pebbledb")
			pod := build()
			for _, containers := range [][]corev1.Container{pod.Spec.InitContainers, pod.Spec.Containers} {
				var modes []string
				for _, c := range containers {
					mounts := lo.SliceToMap(c.VolumeMounts, func(m corev1.VolumeMount) (string, bool) { return m.Name, m.ReadOnly })
					switch c.Name {
					case "version-reader", "version-reader-interval":
						require.Equal(t, map[string]bool{volHeight: false, volChainHome: false}, mounts)
						require.Contains(t, c.Command, "pebbledb")
						modes = append(modes, c.Command[2])
					case "version-check", "version-check-interval":
						require.Equal(t, map[string]bool{volHeight: true, volVersionAPI: true}, mounts)
						modes = append(modes, c.Command[2])
					default:
						require.NotContains(t, mounts, volVersionAPI, c.Name)
						require.NotContains(t, mounts, volHeight, c.Name)
					}
				}
				require.Equal(t, []string{"read", "update"}, modes)
			}
		})
	}
}
