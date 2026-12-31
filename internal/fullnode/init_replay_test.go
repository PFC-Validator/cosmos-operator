package fullnode

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	cosmosv1 "github.com/bryanlabs/cosmos-operator/api/v1"
	"github.com/bryanlabs/cosmos-operator/internal/diff"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type replayClient struct {
	*mockPodClient
	deleted []string
	options client.DeleteOptions
	failure error
}

func (c *replayClient) Delete(_ context.Context, obj client.Object, opts ...client.DeleteOption) error {
	c.deleted = append(c.deleted, obj.GetName())
	c.options.ApplyOptions(opts)
	return c.failure
}

func oldInitFixture(t *testing.T, crd *cosmosv1.CosmosFullNode) *corev1.Pod {
	t.Helper()
	targets, err := BuildPods(crd, nil)
	require.NoError(t, err)
	old := targets[0].Object().DeepCopy()
	old.Spec.InitContainers[0].Args[1] = legacyCleanup
	prior := diff.Adapt(old, targets[0].Ordinal())
	p := diff.New(nil, []diff.Resource[*corev1.Pod]{prior}).Creates()[0]
	p.UID = "pod"
	p.ResourceVersion = "7"
	p.OwnerReferences = []metav1.OwnerReference{{Controller: ptr(true), UID: crd.UID}}
	p.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: mainContainer, State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{Reason: "Unknown", ExitCode: 255}}}}
	p.Status.InitContainerStatuses = []corev1.ContainerStatus{
		{Name: "clean-init", RestartCount: 1, State: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 0}}},
		{Name: chainInitContainer, RestartCount: 3, State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "CrashLoopBackOff"}}, LastTerminationState: corev1.ContainerState{Terminated: &corev1.ContainerStateTerminated{ExitCode: 1}}},
	}
	return p
}

func TestRebootInitRecovery(t *testing.T) {
	for _, which := range []string{"reboot", "healthy", "fresh", "retry", "no old process", "other exit", "deleting", "stale owner", "conflict", "missing version", "fixed"} {
		t.Run(which, func(t *testing.T) {
			crd := defaultCRD()
			crd.UID = "owner"
			crd.Spec.Replicas = 1
			p := oldInitFixture(t, &crd)
			var failure error
			switch which {
			case "healthy":
				p.Status.ContainerStatuses[0].Ready = true
			case "fresh":
				p.Status.InitContainerStatuses[0].RestartCount = 0
			case "retry":
				p.Status.InitContainerStatuses[1].RestartCount = 1
			case "no old process":
				p.Status.ContainerStatuses = nil
			case "other exit":
				p.Status.InitContainerStatuses[1].LastTerminationState.Terminated.ExitCode = 137
			case "deleting":
				p.DeletionTimestamp = ptr(metav1.Now())
			case "stale owner":
				p.OwnerReferences[0].UID = "previous"
			case "conflict":
				failure = errors.New("pod has recovered")
			case "missing version":
				p.ResourceVersion = ""
			case "fixed":
				targets, err := BuildPods(&crd, nil)
				require.NoError(t, err)
				current := diff.New(nil, targets).Creates()[0]
				current.Status = p.Status
				p = current
			}
			c := &replayClient{mockPodClient: newMockPodClient([]*corev1.Pod{p}), failure: failure}
			info := map[string]*cosmosv1.SyncInfoPodStatus{p.Name: {Error: ptr("offline")}}
			if which == "healthy" {
				info[p.Name] = &cosmosv1.SyncInfoPodStatus{InSync: ptr(true)}
			}
			pc := NewPodControl(c, nil)
			requeue, err := pc.Reconcile(t.Context(), nopReporter, &crd, nil, info)
			require.Equal(t, which == "stale owner" || which == "missing version" || which == "conflict", err != nil)
			require.Zero(t, c.CreateCount)
			if which != "reboot" && which != "conflict" {
				require.Empty(t, c.deleted)
				return
			}
			require.True(t, requeue)
			require.Equal(t, []string{p.Name}, c.deleted)
			require.Equal(t, p.UID, *c.options.Preconditions.UID)
			require.Equal(t, p.ResourceVersion, *c.options.Preconditions.ResourceVersion)
			if failure != nil {
				require.Contains(t, info, p.Name)
				return
			}
			require.Empty(t, info)
			c.setPods(nil)
			_, err = pc.Reconcile(t.Context(), nopReporter, &crd, nil, info)
			require.Nil(t, err)
			require.Equal(t, 1, c.CreateCount)
			require.Equal(t, scratchCleanup, c.LastCreateObject.Spec.InitContainers[0].Args[1])
			require.Equal(t, p.Spec.Volumes, c.LastCreateObject.Spec.Volumes)
		})
	}
}

func TestRebootInitPreservesNormalUpdates(t *testing.T) {
	crd := defaultCRD()
	crd.Spec.Replicas = 1
	p := oldInitFixture(t, &crd)
	target, err := BuildPods(&crd, nil)
	require.NoError(t, err)
	_, ok := previousInitRevision(p, target[0])
	require.True(t, ok)
	crd.Spec.PodTemplate.Image = "other:v2"
	target, err = BuildPods(&crd, nil)
	require.NoError(t, err)
	_, ok = previousInitRevision(p, target[0])
	require.False(t, ok)
}

func TestRebootInitWithCustomOrder(t *testing.T) {
	crd := defaultCRD()
	crd.Spec.Replicas = 1
	want, err := BuildPods(&crd, nil)
	require.NoError(t, err)
	pod := want[0].Object()
	pod.Spec.InitContainers = append([]corev1.Container{{Name: "preflight", Image: "custom:v1"}}, pod.Spec.InitContainers...)
	prior := pod.DeepCopy()
	prior.Spec.InitContainers[1].Args[1] = legacyCleanup
	current := diff.New(nil, []diff.Resource[*corev1.Pod]{diff.Adapt(prior, 0)}).Creates()[0]
	_, ok := previousInitRevision(current, diff.Adapt(pod, 0))
	require.True(t, ok)
	require.False(t, stuckRebootInit(current))
	pod.Spec.InitContainers[0].Image = "custom:v2"
	_, ok = previousInitRevision(current, diff.Adapt(pod, 0))
	require.False(t, ok)
}

func TestRebootInitTenantHelpers(t *testing.T) {
	t.Setenv("OPERATOR_KIND", cosmosv1.TenantCosmosFullNodeKind)
	old := "registry.invalid/manager@sha256:" + strings.Repeat("a", 64)
	next := "registry.invalid/manager@sha256:" + strings.Repeat("b", 64)
	t.Cleanup(func() { discoveredOperatorImageRef, discoveredOperatorImageRepo = atomic.Value{}, atomic.Value{} })
	crd := defaultCRD()
	crd.Spec.Replicas = 1
	crd.Spec.ChainSpec.Versions = []cosmosv1.ChainVersion{{Image: crd.Spec.PodTemplate.Image}}
	SetOperatorImage(old)
	p := oldInitFixture(t, &crd)
	SetOperatorImage(next)
	target, err := BuildPods(&crd, nil)
	require.NoError(t, err)
	t.Setenv("TENANT_PREVIOUS_OPERATOR_IMAGE", "")
	_, ok := previousInitRevision(p, target[0])
	require.False(t, ok)
	t.Setenv("TENANT_PREVIOUS_OPERATOR_IMAGE", old)
	_, ok = previousInitRevision(p, target[0])
	require.True(t, ok)
	require.Equal(t, next, target[0].Object().Spec.Containers[1].Image)
}

func TestRebootInitOlderTemplateDuringHold(t *testing.T) {
	crd := defaultCRD()
	crd.UID = "owner"
	crd.Spec.Replicas = 2
	crd.Annotations = map[string]string{holdUpdatesAnnotation: "true"}
	p := oldInitFixture(t, &crd)
	// v0.26.17 predates the current API token mount policy.
	p.Spec.AutomountServiceAccountToken = nil
	p.Labels["app.kubernetes.io/revision"] = "older-template"
	targets, err := BuildPods(&crd, nil)
	require.NoError(t, err)
	peer := targets[1].Object().DeepCopy()
	peer.Spec.InitContainers[0].Args[1] = unguardedCleanup
	live := diff.New(nil, []diff.Resource[*corev1.Pod]{diff.Adapt(peer, 1)}).Creates()[0]
	_, ok := previousInitRevision(live, targets[1])
	require.True(t, ok)
	c := &replayClient{mockPodClient: newMockPodClient([]*corev1.Pod{live, p})}
	info := map[string]*cosmosv1.SyncInfoPodStatus{live.Name: {InSync: ptr(true)}, p.Name: {Error: ptr("offline")}}
	pc := NewPodControl(c, nil)
	requeue, reconcileErr := pc.Reconcile(t.Context(), nopReporter, &crd, nil, info)
	require.Nil(t, reconcileErr)
	require.True(t, requeue)
	require.Equal(t, []string{p.Name}, c.deleted)
	require.Contains(t, info, live.Name)
	c.setPods([]*corev1.Pod{live})
	_, reconcileErr = pc.Reconcile(t.Context(), nopReporter, &crd, nil, info)
	require.Nil(t, reconcileErr)
	require.Equal(t, 1, c.CreateCount)
	require.Equal(t, p.Name, c.LastCreateObject.Name)
	require.Equal(t, scratchCleanup, c.LastCreateObject.Spec.InitContainers[0].Args[1])
	require.Equal(t, []string{p.Name}, c.deleted)
}

func TestRebootInitChangedTarget(t *testing.T) {
	crd := defaultCRD()
	crd.Spec.Replicas = 1
	p := oldInitFixture(t, &crd)
	want, err := BuildPods(&crd, nil)
	require.NoError(t, err)
	target := want[0].Object()
	require.True(t, sameReplayTarget(p, target))
	changed := target.DeepCopy()
	changed.Spec.Containers[0].Image = "different:v2"
	require.False(t, sameReplayTarget(p, changed))
	changed = target.DeepCopy()
	changed.Spec.InitContainers[1].Args[1] = "other"
	require.False(t, sameReplayTarget(p, changed))
	changed = target.DeepCopy()
	for i, v := range changed.Spec.Volumes {
		if v.Name == volChainHome {
			changed.Spec.Volumes[i].PersistentVolumeClaim.ClaimName = "new-home"
		}
	}
	require.False(t, sameReplayTarget(p, changed))
}
