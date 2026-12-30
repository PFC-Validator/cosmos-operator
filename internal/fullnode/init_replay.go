package fullnode

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	cosmosv1 "github.com/bryanlabs/cosmos-operator/api/v1"
	"github.com/bryanlabs/cosmos-operator/internal/diff"
	"github.com/bryanlabs/cosmos-operator/internal/kube"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

const legacyCleanup = `rm -rf "$HOME/.tmp/*"`

// Reconstruct the pre-fix revision only for an existing pod. A real config,
// chain version or other template change must still follow the normal rollout.
func previousInitRevision(current *corev1.Pod, target diff.Resource[*corev1.Pod]) (diff.Resource[*corev1.Pod], bool) {
	if current == nil || current.DeletionTimestamp != nil || current.Labels[kube.BelongsToLabel] != "" {
		return nil, false
	}
	old := current.Spec.InitContainers
	next := target.Object().Spec.InitContainers
	// A pod template can prepend custom init containers.
	isCleanup := func(c corev1.Container) bool { return c.Name == "clean-init" }
	idx := slices.IndexFunc(next, isCleanup)
	if idx < 0 || idx >= len(old) || !isCleanup(old[idx]) ||
		!slices.Equal(old[idx].Command, []string{"sh"}) || !slices.Equal(next[idx].Command, old[idx].Command) ||
		!slices.Equal(old[idx].Args, []string{"-c", legacyCleanup}) || !slices.Equal(next[idx].Args, []string{"-c", scratchCleanup}) {
		return nil, false
	}
	prior := target.Object().DeepCopy()
	prior.Spec.InitContainers[idx].Args[1] = legacyCleanup
	// The tenant manager also supplies the health and version helpers. Only
	// consider the platform-pinned previous image for the legacy hash. New
	// pods always use the running manager's digest.
	if prev := os.Getenv("TENANT_PREVIOUS_OPERATOR_IMAGE"); cosmosv1.ManagedFullNodeKind() == cosmosv1.TenantCosmosFullNodeKind && strings.Contains(prev, "@sha256:") {
		for _, containers := range [][]corev1.Container{prior.Spec.InitContainers, prior.Spec.Containers} {
			for i := range containers {
				switch containers[i].Name {
				case "version-check", "version-check-interval", "healthcheck":
					containers[i].Image = prev
				}
			}
		}
	}
	rev := diff.Adapt(prior, target.Ordinal())
	return rev, rev.Revision() == current.Labels["app.kubernetes.io/revision"]
}

// A reboot can leave the old Pod running init again against the same emptyDir.
// Require evidence of a previous node process, successful repeated cleanup
// and repeated chain-init failure. Never recycle a first boot or a live node.
func stuckRebootInit(p *corev1.Pod) bool {
	init := p.Spec.InitContainers
	if len(init) < 2 || init[0].Name != "clean-init" || init[1].Name != chainInitContainer || !slices.Equal(init[1].Command, []string{"sh"}) ||
		len(init[1].Args) != 2 || !strings.Contains(init[1].Args[1], `--home "$HOME/.tmp"`) {
		return false
	}
	var scratch, persistent bool
	for _, v := range p.Spec.Volumes {
		if v.Name == volTmp && v.EmptyDir != nil {
			scratch = true
		}
		if v.Name == volChainHome && v.PersistentVolumeClaim != nil {
			persistent = true
		}
	}
	if !scratch || !persistent {
		return false
	}
	var restarted, clean, failed bool
	for _, c := range p.Status.ContainerStatuses {
		if c.Ready || c.State.Running != nil {
			return false
		}
		if c.Name == mainContainer && c.State.Terminated != nil && c.State.Terminated.Reason == "Unknown" {
			restarted = true
		}
	}
	for _, c := range p.Status.InitContainerStatuses {
		switch c.Name {
		case "clean-init":
			clean = c.RestartCount > 0 && c.State.Terminated != nil && c.State.Terminated.ExitCode == 0
		case chainInitContainer:
			last := c.LastTerminationState.Terminated
			failed = c.RestartCount >= 2 && c.State.Waiting != nil && c.State.Waiting.Reason == "CrashLoopBackOff" && last != nil && last.ExitCode == 1
		}
	}
	return restarted && clean && failed
}

// Leave healthy legacy pods in place until their next normal replacement.
// Only a matching live object can use a legacy revision, never a create.
func (pc PodControl) reconcileInitReplay(ctx context.Context, reporter kube.Reporter, crd *cosmosv1.CosmosFullNode, pods []corev1.Pod, want []diff.Resource[*corev1.Pod], syncInfo map[string]*cosmosv1.SyncInfoPodStatus) (bool, kube.ReconcileError) {
	byName := make(map[string]*corev1.Pod, len(pods))
	for i := range pods {
		byName[pods[i].Name] = &pods[i]
	}
	for i, target := range want {
		p := byName[target.Object().Name]
		prior, ok := previousInitRevision(p, target)
		if !ok {
			continue
		}
		if !stuckRebootInit(p) {
			want[i] = prior
			continue
		}
		if crd.UID == "" || p.UID == "" || p.ResourceVersion == "" || !metav1.IsControlledBy(p, crd) {
			return true, kube.TransientError(fmt.Errorf("cannot verify owner or identity of stuck init pod %q", p.Name))
		}
		// A concurrent recovery or replacement must invalidate this observation.
		pre := client.Preconditions{UID: &p.UID, ResourceVersion: &p.ResourceVersion}
		reporter.Info("Replacing legacy pod stuck in chain-init after reboot", "name", p.Name, "uid", p.UID)
		if err := pc.client.Delete(ctx, p, pre); client.IgnoreNotFound(err) != nil {
			return true, kube.TransientError(fmt.Errorf("replace stuck init pod %q: %w", p.Name, err))
		}
		delete(syncInfo, p.Name)
		if pc.cacheInvalidator != nil {
			pc.cacheInvalidator.Invalidate(client.ObjectKeyFromObject(crd), []string{p.Name})
		}
		return true, nil
	}
	return false, nil
}
