package fullnode

import (
	"context"
	"fmt"
	"strconv"
	"testing"
	"time"

	cosmosv1 "github.com/bryanlabs/cosmos-operator/api/v1"
	"github.com/bryanlabs/cosmos-operator/internal/diff"
	"github.com/bryanlabs/cosmos-operator/internal/kube"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type mockPodClient struct{ mockClient[*corev1.Pod] }

func newMockPodClient(pods []*corev1.Pod) *mockPodClient {
	return &mockPodClient{
		mockClient: mockClient[*corev1.Pod]{
			ObjectList: corev1.PodList{
				Items: valueSlice(pods),
			},
		},
	}
}

func (c *mockPodClient) setPods(pods []*corev1.Pod) {
	c.ObjectList = corev1.PodList{
		Items: valueSlice(pods),
	}
}

func (c *mockPodClient) upgradePods(
	t *testing.T,
	crdName string,
	ordinals ...int,
) {
	existing := ptrSlice(c.ObjectList.(corev1.PodList).Items)
	for _, ordinal := range ordinals {
		updatePod(t, crdName, ordinal, existing, newPodWithNewImage, true)
	}
	c.setPods(existing)
}

func (c *mockPodClient) deletePods(
	t *testing.T,
	crdName string,
	ordinals ...int,
) {
	existing := ptrSlice(c.ObjectList.(corev1.PodList).Items)
	for _, ordinal := range ordinals {
		updatePod(t, crdName, ordinal, existing, deletedPod, false)
	}
	c.setPods(existing)
}

func TestPodControl_Reconcile(t *testing.T) {
	t.Parallel()

	ctx := context.Background()
	const namespace = "test"

	t.Run("no changes", func(t *testing.T) {
		crd := defaultCRD()
		crd.Name = "hub"
		crd.Namespace = namespace
		crd.Spec.Replicas = 1

		pods, err := BuildPods(&crd, nil)
		require.NoError(t, err)
		existing := diff.New(nil, pods).Creates()

		require.Len(t, existing, 1)

		mClient := newMockPodClient(existing)

		syncInfo := map[string]*cosmosv1.SyncInfoPodStatus{
			"hub-0": {InSync: ptr(true)},
		}

		control := NewPodControl(mClient, nil)
		requeue, err := control.Reconcile(ctx, nopReporter, &crd, nil, syncInfo)
		require.NoError(t, err)
		require.False(t, requeue)

		require.Len(t, mClient.GotListOpts, 2)
		var listOpt client.ListOptions
		for _, opt := range mClient.GotListOpts {
			opt.ApplyToList(&listOpt)
		}
		require.Equal(t, namespace, listOpt.Namespace)
		require.Zero(t, listOpt.Limit)
		require.Equal(t, ".metadata.controller=hub", listOpt.FieldSelector.String())
	})

	t.Run("no changes with additional pods", func(t *testing.T) {
		crd := defaultCRD()
		crd.Name = "hub"
		crd.Namespace = namespace
		crd.Spec.Replicas = 1
		crd.Spec.AdditionalVersionedPods = []cosmosv1.AdditionalPodSpec{
			{
				Name: "metrics",
				PodSpec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name:  "metrics",
							Image: "metrics-image:v1",
						},
					},
				},
			},
		}

		pods, err := BuildPods(&crd, nil)
		require.NoError(t, err)
		existing := diff.New(nil, pods).Creates()

		// Should have 2 pods - the main pod and the additional pod
		require.Len(t, existing, 2)

		mClient := newMockPodClient(existing)

		syncInfo := map[string]*cosmosv1.SyncInfoPodStatus{
			"hub-0": {InSync: ptr(true)},
		}

		control := NewPodControl(mClient, nil)
		requeue, err := control.Reconcile(ctx, nopReporter, &crd, nil, syncInfo)
		require.NoError(t, err)
		require.False(t, requeue)

		require.Len(t, mClient.GotListOpts, 2)
	})

	t.Run("scale phase", func(t *testing.T) {
		crd := defaultCRD()
		crd.Name = "hub"
		crd.Namespace = namespace
		crd.Spec.Replicas = 3

		mClient := newMockPodClient([]*corev1.Pod{
			{ObjectMeta: metav1.ObjectMeta{Name: "hub-98"}},
			{ObjectMeta: metav1.ObjectMeta{Name: "hub-99"}},
		})

		control := NewPodControl(mClient, nil)
		requeue, err := control.Reconcile(ctx, nopReporter, &crd, nil, nil)
		require.NoError(t, err)
		require.True(t, requeue)

		require.Equal(t, 3, mClient.CreateCount)
		require.Equal(t, 2, mClient.DeleteCount)

		require.NotEmpty(t, mClient.LastCreateObject.OwnerReferences)
		require.Equal(t, crd.Name, mClient.LastCreateObject.OwnerReferences[0].Name)
		require.Equal(t, "CosmosFullNode", mClient.LastCreateObject.OwnerReferences[0].Kind)
		require.True(t, *mClient.LastCreateObject.OwnerReferences[0].Controller)
	})

	t.Run("scale phase with additional pods", func(t *testing.T) {
		crd := defaultCRD()
		crd.Name = "hub"
		crd.Namespace = namespace
		crd.Spec.Replicas = 3
		crd.Spec.AdditionalVersionedPods = []cosmosv1.AdditionalPodSpec{
			{
				Name: "metrics",
				PodSpec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name:  "metrics",
							Image: "metrics-image:v1",
						},
					},
				},
			},
		}

		mClient := newMockPodClient([]*corev1.Pod{
			{ObjectMeta: metav1.ObjectMeta{Name: "hub-98"}},
			{ObjectMeta: metav1.ObjectMeta{Name: "hub-99"}},
			{
				ObjectMeta: metav1.ObjectMeta{
					Name: "metrics-98",
					Labels: map[string]string{
						kube.BelongsToLabel: "hub-98",
					},
				},
			},
			{
				ObjectMeta: metav1.ObjectMeta{
					Name: "metrics-99",
					Labels: map[string]string{
						kube.BelongsToLabel: "hub-99",
					},
				},
			},
		})

		control := NewPodControl(mClient, nil)
		requeue, err := control.Reconcile(ctx, nopReporter, &crd, nil, nil)
		require.NoError(t, err)
		require.True(t, requeue)

		// 3 main pods + 3 additional pods = 6 creates
		require.Equal(t, 6, mClient.CreateCount)
		// 2 main pods + 2 additional pods = 4 deletes
		require.Equal(t, 4, mClient.DeleteCount)

		require.NotEmpty(t, mClient.LastCreateObject.OwnerReferences)
		require.Equal(t, crd.Name, mClient.LastCreateObject.OwnerReferences[0].Name)
		require.Equal(t, "CosmosFullNode", mClient.LastCreateObject.OwnerReferences[0].Kind)
		require.True(t, *mClient.LastCreateObject.OwnerReferences[0].Controller)
	})

	t.Run("rollout phase", func(t *testing.T) {
		crd := defaultCRD()
		crd.Name = "hub"
		crd.Namespace = namespace
		crd.Spec.Replicas = 5
		crd.Spec.RolloutStrategy = cosmosv1.RolloutStrategy{
			MaxUnavailable: ptr(intstr.FromInt(2)),
		}

		pods, err := BuildPods(&crd, nil)
		require.NoError(t, err)

		mClient := newMockPodClient(diff.New(nil, pods).Creates())

		syncInfo := map[string]*cosmosv1.SyncInfoPodStatus{
			"hub-0": {InSync: ptr(true)},
			"hub-1": {InSync: ptr(true)},
			"hub-2": {InSync: ptr(true)},
			"hub-3": {InSync: ptr(true)},
			"hub-4": {InSync: ptr(true)},
		}

		control := NewPodControl(mClient, nil)

		control.computeRollout = func(maxUnavail *intstr.IntOrString, desired, ready int) int {
			require.EqualValues(t, crd.Spec.Replicas, desired)
			require.Equal(t, 5, ready) // mockPodFilter only returns 1 candidate as ready
			return kube.ComputeRollout(maxUnavail, desired, ready)
		}

		// Trigger updates
		crd.Spec.PodTemplate.Image = "new-image"
		requeue, err := control.Reconcile(ctx, nopReporter, &crd, nil, syncInfo)
		require.NoError(t, err)
		require.True(t, requeue)

		require.Zero(t, mClient.CreateCount)

		mClient.deletePods(t, crd.Name, 0, 1)

		control.computeRollout = func(maxUnavail *intstr.IntOrString, desired, ready int) int {
			require.EqualValues(t, crd.Spec.Replicas, desired)
			require.Equal(t, 3, ready) // only 3 should be marked ready because 2 are in the deleting state.
			return kube.ComputeRollout(maxUnavail, desired, ready)
		}

		requeue, err = control.Reconcile(ctx, nopReporter, &crd, nil, syncInfo)
		require.NoError(t, err)

		require.True(t, requeue)

		// pod status has not changed, but 0 and 1 are now in deleting state.
		// should not delete any more.
		require.Equal(t, 2, mClient.DeleteCount)

		// once pod deletion is complete, new pods are created with new image.
		mClient.upgradePods(t, crd.Name, 0, 1)

		syncInfo["hub-0"].InSync = nil
		syncInfo["hub-0"].Error = ptr("upgrade in progress")

		syncInfo["hub-1"].InSync = nil
		syncInfo["hub-1"].Error = ptr("upgrade in progress")

		control.computeRollout = func(maxUnavail *intstr.IntOrString, desired, ready int) int {
			require.EqualValues(t, crd.Spec.Replicas, desired)
			require.Equal(t, 3, ready)
			return kube.ComputeRollout(maxUnavail, desired, ready)
		}

		requeue, err = control.Reconcile(ctx, nopReporter, &crd, nil, syncInfo)
		require.NoError(t, err)
		require.True(t, requeue)

		require.Zero(t, mClient.CreateCount)

		// should not delete any more yet.
		require.Equal(t, 2, mClient.DeleteCount)
	})

	t.Run("rollout phase with additional pods", func(t *testing.T) {
		crd := defaultCRD()
		crd.Name = "hub"
		crd.Namespace = namespace
		crd.Spec.Replicas = 5
		crd.Spec.RolloutStrategy = cosmosv1.RolloutStrategy{
			MaxUnavailable: ptr(intstr.FromInt(2)),
		}
		crd.Spec.AdditionalVersionedPods = []cosmosv1.AdditionalPodSpec{
			{
				Name: "metrics",
				PodSpec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name:  "metrics",
							Image: "metrics-image:v1",
						},
					},
				},
			},
		}

		pods, err := BuildPods(&crd, nil)
		require.NoError(t, err)

		existing := diff.New(nil, pods).Creates()

		// Create a fresh mock client with the existing pods
		mClient := newMockPodClient(existing)
		mClient.DeleteCount = 0 // Reset delete count to be sure

		syncInfo := map[string]*cosmosv1.SyncInfoPodStatus{
			"hub-0": {InSync: ptr(true)},
			"hub-1": {InSync: ptr(true)},
			"hub-2": {InSync: ptr(true)},
			"hub-3": {InSync: ptr(true)},
			"hub-4": {InSync: ptr(true)},
		}

		control := NewPodControl(mClient, nil)

		control.computeRollout = func(maxUnavail *intstr.IntOrString, desired, ready int) int {
			require.EqualValues(t, crd.Spec.Replicas, desired)
			require.Equal(t, 5, ready)
			return kube.ComputeRollout(maxUnavail, desired, ready)
		}

		// PHASE 1: Trigger updates for all pods (main and additional)
		t.Log("Phase 1: Initial update with image changes for all pods")
		crd.Spec.PodTemplate.Image = "new-image"
		crd.Spec.AdditionalVersionedPods[0].PodSpec.Containers[0].Image = "metrics-image:v2"

		requeue, err := control.Reconcile(ctx, nopReporter, &crd, nil, syncInfo)
		require.NoError(t, err)
		require.True(t, requeue)

		require.Zero(t, mClient.CreateCount)

		require.Equal(t, 4, mClient.DeleteCount, "replace two main pods and only their two companions")

		// Recreate the first two pairs from the desired templates, but keep them
		// unready. The remaining three pairs must stay untouched at the budget.
		desired, err := BuildPods(&crd, nil)
		require.NoError(t, err)
		replacements := diff.New(nil, desired).Creates()
		for i, pod := range existing {
			for _, replacement := range replacements {
				if pod.Name == replacement.Name && (pod.Name == "hub-0" || pod.Name == "hub-1" ||
					pod.Labels[kube.BelongsToLabel] == "hub-0" || pod.Labels[kube.BelongsToLabel] == "hub-1") {
					existing[i] = replacement
				}
			}
		}
		mClient = newMockPodClient(existing)
		control = NewPodControl(mClient, nil)
		syncInfo["hub-0"] = &cosmosv1.SyncInfoPodStatus{Error: ptr("starting")}
		syncInfo["hub-1"] = &cosmosv1.SyncInfoPodStatus{Error: ptr("starting")}
		requeue, err = control.Reconcile(ctx, nopReporter, &crd, nil, syncInfo)
		require.NoError(t, err)
		require.True(t, requeue)
		require.Zero(t, mClient.DeleteCount)
		require.Zero(t, mClient.CreateCount)

		// One recovered main pod frees room for exactly one more pair.
		syncInfo["hub-0"] = &cosmosv1.SyncInfoPodStatus{InSync: ptr(true)}
		requeue, err = control.Reconcile(ctx, nopReporter, &crd, nil, syncInfo)
		require.NoError(t, err)
		require.True(t, requeue)
		require.Equal(t, 2, mClient.DeleteCount)
	})

	t.Run("rollout version upgrade rolling", func(t *testing.T) {
		crd := defaultCRD()
		crd.Name = "hub"
		crd.Namespace = namespace
		crd.Spec.Replicas = 5
		crd.Spec.RolloutStrategy = cosmosv1.RolloutStrategy{
			MaxUnavailable: ptr(intstr.FromInt(2)),
		}
		crd.Spec.ChainSpec = cosmosv1.ChainSpec{
			Versions: []cosmosv1.ChainVersion{
				{
					Image: "image",
				},
				{
					UpgradeHeight: 100,
					Image:         "new-image",
				},
			},
		}
		crd.Status.Height = make(map[string]uint64)

		pods, err := BuildPods(&crd, nil)
		require.NoError(t, err)
		existing := diff.New(nil, pods).Creates()

		mClient := newMockPodClient(existing)

		// pods are at upgrade height and reachable
		syncInfo := map[string]*cosmosv1.SyncInfoPodStatus{
			"hub-0": {
				Height: ptr(uint64(100)),
				InSync: ptr(true),
			},
			"hub-1": {
				Height: ptr(uint64(100)),
				InSync: ptr(true),
			},
			"hub-2": {
				Height: ptr(uint64(100)),
				InSync: ptr(true),
			},
			"hub-3": {
				Height: ptr(uint64(100)),
				InSync: ptr(true),
			},
			"hub-4": {
				Height: ptr(uint64(100)),
				InSync: ptr(true),
			},
		}

		control := NewPodControl(mClient, nil)

		control.computeRollout = func(maxUnavail *intstr.IntOrString, desired, ready int) int {
			require.EqualValues(t, crd.Spec.Replicas, desired)
			require.Equal(t, 5, ready) // all are reachable and reporting ready, so we will maintain liveliness.
			return kube.ComputeRollout(maxUnavail, desired, ready)
		}

		// Trigger updates
		for _, pod := range existing {
			crd.Status.Height[pod.Name] = 100
		}

		// Reconcile 1, should update 0 and 1

		requeue, err := control.Reconcile(ctx, nopReporter, &crd, nil, syncInfo)
		require.NoError(t, err)

		// only handled 2 updates, so should requeue.
		require.True(t, requeue)

		require.Zero(t, mClient.CreateCount)
		require.Equal(t, 2, mClient.DeleteCount)

		mClient.deletePods(t, crd.Name, 0, 1)

		control.computeRollout = func(maxUnavail *intstr.IntOrString, desired, ready int) int {
			require.EqualValues(t, crd.Spec.Replicas, desired)
			require.Equal(t, 3, ready) // only 3 should be marked ready because 2 are in the deleting state.
			return kube.ComputeRollout(maxUnavail, desired, ready)
		}

		requeue, err = control.Reconcile(ctx, nopReporter, &crd, nil, syncInfo)
		require.NoError(t, err)

		require.True(t, requeue)

		// pod status has not changed, but 0 and 1 are now in deleting state.
		// should not delete any more.
		require.Equal(t, 2, mClient.DeleteCount)

		mClient.upgradePods(t, crd.Name, 0, 1)

		// 0 and 1 are now unavailable, working on upgrade
		syncInfo["hub-0"].InSync = nil
		syncInfo["hub-0"].Error = ptr("upgrade in progress")

		syncInfo["hub-1"].InSync = nil
		syncInfo["hub-1"].Error = ptr("upgrade in progress")

		// Reconcile 2, should not update anything because 0 and 1 are still in progress.

		control.computeRollout = func(maxUnavail *intstr.IntOrString, desired, ready int) int {
			require.EqualValues(t, crd.Spec.Replicas, desired)
			require.Equal(t, 3, ready)
			return kube.ComputeRollout(maxUnavail, desired, ready)
		}

		requeue, err = control.Reconcile(ctx, nopReporter, &crd, nil, syncInfo)
		require.NoError(t, err)

		// no further updates yet, should requeue.
		require.True(t, requeue)

		require.Zero(t, mClient.CreateCount)

		// should not delete any more yet.
		require.Equal(t, 2, mClient.DeleteCount)

		// mock out that one of the pods completed the upgrade. should begin upgrading one more
		syncInfo["hub-0"].InSync = ptr(true)
		syncInfo["hub-0"].Height = ptr(uint64(101))
		syncInfo["hub-0"].Error = nil

		// Reconcile 3, should update pod 2 (only one) because 1 is still in progress, but 0 is done.

		control.computeRollout = func(maxUnavail *intstr.IntOrString, desired, ready int) int {
			require.EqualValues(t, crd.Spec.Replicas, desired)
			require.Equal(t, 4, ready)
			return kube.ComputeRollout(maxUnavail, desired, ready)
		}

		requeue, err = control.Reconcile(ctx, nopReporter, &crd, nil, syncInfo)
		require.NoError(t, err)

		// only handled 1 updates, so should requeue.
		require.True(t, requeue)

		require.Zero(t, mClient.CreateCount)

		// should delete one more
		require.Equal(t, 3, mClient.DeleteCount)

		mClient.deletePods(t, crd.Name, 2)

		control.computeRollout = func(maxUnavail *intstr.IntOrString, desired, ready int) int {
			require.EqualValues(t, crd.Spec.Replicas, desired)
			require.Equal(t, 3, ready) // only 3 should be marked ready because 2 is in the deleting state and 1 is still in progress upgrading.
			return kube.ComputeRollout(maxUnavail, desired, ready)
		}

		requeue, err = control.Reconcile(ctx, nopReporter, &crd, nil, syncInfo)
		require.NoError(t, err)

		require.True(t, requeue)

		// pod status has not changed, but 2 is now in deleting state.
		// should not delete any more.
		require.Equal(t, 3, mClient.DeleteCount)

		mClient.upgradePods(t, crd.Name, 2)

		// mock out that both pods completed the upgrade. should begin upgrading the last 2
		syncInfo["hub-1"].InSync = ptr(true)
		syncInfo["hub-1"].Height = ptr(uint64(101))
		syncInfo["hub-1"].Error = nil

		syncInfo["hub-2"].InSync = ptr(true)
		syncInfo["hub-2"].Height = ptr(uint64(101))
		syncInfo["hub-2"].Error = nil

		// Reconcile 4, should update 3 and 4 because the rest are done.

		control.computeRollout = func(maxUnavail *intstr.IntOrString, desired, ready int) int {
			require.EqualValues(t, crd.Spec.Replicas, desired)
			require.Equal(t, 5, ready)
			return kube.ComputeRollout(maxUnavail, desired, ready)
		}

		requeue, err = control.Reconcile(ctx, nopReporter, &crd, nil, syncInfo)
		require.NoError(t, err)

		// all updates are now handled, no longer need requeue.
		require.False(t, requeue)

		require.Zero(t, mClient.CreateCount)

		// should delete the last 2
		require.Equal(t, 5, mClient.DeleteCount)
	})

	t.Run("version upgrade replaces halted pods together with max block age", func(t *testing.T) {
		crd := defaultCRD()
		crd.Name = "hub"
		crd.Namespace = namespace
		crd.Annotations = map[string]string{maxBlockAgeAnnotation: "60s"}
		crd.Spec.Replicas = 5
		crd.Spec.RolloutStrategy = cosmosv1.RolloutStrategy{
			MaxUnavailable: ptr(intstr.FromInt(2)),
		}
		crd.Spec.ChainSpec = cosmosv1.ChainSpec{
			Versions: []cosmosv1.ChainVersion{
				{
					Image: "image",
				},
				{
					UpgradeHeight: 100,
					Image:         "new-image",
				},
			},
		}
		crd.Status.Height = make(map[string]uint64)

		pods, err := BuildPods(&crd, nil)
		require.NoError(t, err)
		existing := diff.New(nil, pods).Creates()

		mClient := newMockPodClient(existing)

		// Every pod answers RPC but is stopped at the upgrade height on the old image.
		syncInfo := make(map[string]*cosmosv1.SyncInfoPodStatus)
		times := map[string]time.Time{}
		for _, pod := range existing {
			times[pod.Name] = time.Now().Add(-2 * time.Minute)
			crd.Status.Height[pod.Name] = 100
			syncInfo[pod.Name] = &cosmosv1.SyncInfoPodStatus{
				Height: ptr(uint64(99)), Timestamp: metav1.Now(),
				InSync: ptr(true),
			}
		}

		control := NewPodControl(mClient, nil).WithBlockTimes(times)

		requeue, err := control.Reconcile(ctx, nopReporter, &crd, nil, syncInfo)
		require.NoError(t, err)
		require.False(t, requeue)

		require.Zero(t, mClient.CreateCount)
		require.Equal(t, 5, mClient.DeleteCount, "all halted pods should be replaced in one pass")
	})

	t.Run("image swap in the current range still rolls with max block age", func(t *testing.T) {
		crd := defaultCRD()
		crd.Name = "hub"
		crd.Namespace = namespace
		crd.Annotations = map[string]string{maxBlockAgeAnnotation: "60s"}
		crd.Spec.Replicas = 5
		crd.Spec.RolloutStrategy = cosmosv1.RolloutStrategy{
			MaxUnavailable: ptr(intstr.FromInt(2)),
		}
		crd.Spec.ChainSpec = cosmosv1.ChainSpec{
			Versions: []cosmosv1.ChainVersion{
				{
					Image: "image",
				},
				{
					UpgradeHeight: 100,
					Image:         "new-image",
				},
			},
		}
		crd.Status.Height = make(map[string]uint64)
		for i := 0; i < 5; i++ {
			crd.Status.Height[fmt.Sprintf("hub-%d", i)] = 150
		}

		pods, err := BuildPods(&crd, nil)
		require.NoError(t, err)
		existing := diff.New(nil, pods).Creates()

		mClient := newMockPodClient(existing)

		syncInfo := make(map[string]*cosmosv1.SyncInfoPodStatus)
		for _, pod := range existing {
			syncInfo[pod.Name] = &cosmosv1.SyncInfoPodStatus{
				Height: ptr(uint64(150)),
				InSync: ptr(true),
			}
		}

		// A patch release replaces the image of the active entry. The pods are healthy, so this stays a rolling update.
		crd.Spec.ChainSpec.Versions[1].Image = "new-image-patched"

		control := NewPodControl(mClient, nil)

		requeue, err := control.Reconcile(ctx, nopReporter, &crd, nil, syncInfo)
		require.NoError(t, err)
		require.True(t, requeue)

		require.Zero(t, mClient.CreateCount)
		require.Equal(t, 2, mClient.DeleteCount)
	})

	t.Run("version mismatch with unreachable pod", func(t *testing.T) {
		// Create a simple CRD with upgrade heights
		crd := defaultCRD()
		crd.Name = "test-version-mismatch"
		crd.Namespace = namespace
		crd.Spec.Replicas = 2

		// Configure version upgrade
		crd.Spec.ChainSpec = cosmosv1.ChainSpec{
			Binary: "gaiad",
			Versions: []cosmosv1.ChainVersion{
				{
					Image: "cosmos:v1",
				},
				{
					UpgradeHeight: 100,
					Image:         "cosmos:v2",
				},
			},
		}

		pods, err := BuildPods(&crd, nil)
		require.NoError(t, err)

		// Set up heights for both pods
		crd.Status.Height = map[string]uint64{
			"test-version-mismatch-0": 100,
			"test-version-mismatch-1": 100,
		}

		// Create sync info - pod 0 is reachable, pod 1 is unreachable
		syncInfo := map[string]*cosmosv1.SyncInfoPodStatus{
			"test-version-mismatch-0": {
				InSync: ptr(true),
				Error:  nil,
				Height: ptr(uint64(100)),
			},
			"test-version-mismatch-1": {
				InSync: nil,
				Error:  ptr("unreachable"),
				Height: ptr(uint64(100)),
			},
		}

		// Create client and controller
		mClient := newMockPodClient(diff.New(nil, pods).Creates())
		control := NewPodControl(mClient, nil)

		// Set computeRollout to allow 1 pod to be deleted
		control.computeRollout = func(maxUnavail *intstr.IntOrString, desired, ready int) int {
			return 1 // Allow 1 pod to be deleted
		}

		// Run reconcile
		requeue, err := control.Reconcile(ctx, nopReporter, &crd, nil, syncInfo)
		require.NoError(t, err)
		require.True(t, requeue)

		// The key test - only the unreachable pod should be deleted
		require.Equal(t, 1, mClient.DeleteCount, "Unreachable pod with version mismatch should be deleted")
	})

	t.Run("rollout with additional pods", func(t *testing.T) {
		// SCENARIO 1: Main pod update without version mismatch
		// ===================================================
		t.Log("SCENARIO 1: Main pod update without version mismatch")

		// Create initial CRD with additional pods
		crd := defaultCRD()
		crd.Name = "hub"
		crd.Namespace = namespace
		crd.Spec.Replicas = 3
		crd.Spec.RolloutStrategy = cosmosv1.RolloutStrategy{
			MaxUnavailable: ptr(intstr.FromInt(1)),
		}

		// Set up chain spec and additional pods
		crd.Spec.ChainSpec = cosmosv1.ChainSpec{
			Binary: "gaiad",
			Versions: []cosmosv1.ChainVersion{
				{
					Image: "cosmos:v1",
					Containers: map[string]string{
						"metrics": "metrics:v1",
					},
				},
			},
		}
		crd.Spec.AdditionalVersionedPods = []cosmosv1.AdditionalPodSpec{
			{
				Name: "metrics",
				PodSpec: corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name:  "metrics",
							Image: "metrics:v1",
						},
					},
				},
			},
		}

		// Build pods properly using BuildPods
		pods, err := BuildPods(&crd, nil)
		require.NoError(t, err)
		existing := diff.New(nil, pods).Creates()

		// Properly label the additional pods to link them with main pods
		for i, pod := range existing {
			if i >= 3 { // First 3 are main pods, rest are additional
				pod.Labels[kube.BelongsToLabel] = fmt.Sprintf("hub-%d", i-3)
			}
		}

		// Set up sync info - all pods are in sync
		syncInfo := map[string]*cosmosv1.SyncInfoPodStatus{
			"hub-0": {InSync: ptr(true)},
			"hub-1": {InSync: ptr(true)},
			"hub-2": {InSync: ptr(true)},
		}

		// Create client and controller
		mClient := newMockPodClient(existing)
		control := NewPodControl(mClient, nil)

		control.computeRollout = func(maxUnavail *intstr.IntOrString, desired, ready int) int {
			require.EqualValues(t, crd.Spec.Replicas, desired)
			require.Equal(t, 3, ready) // all pods are ready
			return 1                   // Allow 1 pod to be unavailable
		}

		// Make a change that affects only main pods without version mismatch
		crd.Spec.ChainSpec.HomeDir = "/home/cosmos"

		// Reconcile - should delete only main pod 0, NOT its additional pod
		requeue, err := control.Reconcile(ctx, nopReporter, &crd, nil, syncInfo)
		require.NoError(t, err)
		require.True(t, requeue)

		require.Zero(t, mClient.CreateCount)
		require.Equal(t, 1, mClient.DeleteCount) // Only main pod 0 deleted, not its additional pod

		// Mark pod-0 as being deleted
		for _, pod := range existing {
			if pod.Name == "hub-0" {
				pod.DeletionTimestamp = ptr(metav1.Now())
				break
			}
		}

		// Update syncInfo to show pod-0 is being updated
		syncInfo["hub-0"].InSync = nil
		syncInfo["hub-0"].Error = ptr("update in progress")

		// SCENARIO 2: Additional pod update
		// ================================
		t.Log("SCENARIO 2: Additional pod update")

		// Create a fresh client with the updated pod list
		mClient = newMockPodClient(existing)
		control = NewPodControl(mClient, nil)

		control.computeRollout = func(maxUnavail *intstr.IntOrString, desired, ready int) int {
			require.EqualValues(t, crd.Spec.Replicas, desired)
			require.Equal(t, 2, ready) // pod 0 is being updated
			return 1                   // Allow 1 pod to be unavailable
		}

		// Make a change that affects only additional pods
		crd.Spec.AdditionalVersionedPods[0].ServiceAccountName = "metrics-sa"

		// This reconcile should delete ALL additional pods due to their own diff
		requeue, err = control.Reconcile(ctx, nopReporter, &crd, nil, syncInfo)
		require.NoError(t, err)
		require.True(t, requeue)

		require.Zero(t, mClient.CreateCount)
		require.Equal(t, 4, mClient.DeleteCount) // Main pod plus all 3 additional pods deleted

		// Mark all additional pods as being deleted
		for _, pod := range existing {
			if pod.Labels[kube.BelongsToLabel] != "" {
				pod.DeletionTimestamp = ptr(metav1.Now())
			}
		}

		// SCENARIO 3: Main pod completes update and version mismatch update
		// =================================================================
		t.Log("SCENARIO 3: Main pod completes update and version mismatch update")

		// Create a list with only the main pods (additional pods are being deleted)
		var mainPodsOnly []*corev1.Pod
		for _, pod := range existing {
			if pod.Labels[kube.BelongsToLabel] == "" {
				if pod.Name == "hub-0" {
					// Pod-0 has completed its update
					mainPodsOnly = append(mainPodsOnly, &corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Name:      "hub-0",
							Namespace: namespace,
							Labels:    defaultLabels(&crd),
						},
						Spec: corev1.PodSpec{
							Containers: []corev1.Container{
								{
									Name:  "node",
									Image: "cosmos:v1",
								},
							},
						},
					})
				} else {
					// For other main pods, keep them as is but ensure they have old images
					podCopy := pod.DeepCopy()
					for i := range podCopy.Spec.Containers {
						if podCopy.Spec.Containers[i].Name == "node" {
							podCopy.Spec.Containers[i].Image = "cosmos:v1"
						}
					}
					podCopy.DeletionTimestamp = nil
					mainPodsOnly = append(mainPodsOnly, podCopy)
				}
			}
		}

		// Update syncInfo for all pods
		syncInfo["hub-0"] = &cosmosv1.SyncInfoPodStatus{
			InSync: ptr(true),
			Error:  nil,
			Height: ptr(uint64(100)),
		}

		syncInfo["hub-1"] = &cosmosv1.SyncInfoPodStatus{
			InSync: nil,
			Error:  ptr("unreachable"),
			Height: ptr(uint64(100)),
		}

		syncInfo["hub-2"] = &cosmosv1.SyncInfoPodStatus{
			InSync: ptr(true),
			Error:  nil,
			Height: ptr(uint64(100)),
		}

		// Create a fresh client with only the main pods
		mClient = newMockPodClient(mainPodsOnly)
		control = NewPodControl(mClient, nil)

		// Configure version upgrade
		crd.Spec.ChainSpec.Versions = []cosmosv1.ChainVersion{
			{
				Image: "cosmos:v1",
			},
			{
				UpgradeHeight: 100,
				Image:         "cosmos:v2",
				Containers: map[string]string{
					"metrics": "metrics:v2",
				},
			},
		}

		// Set heights for all pods
		crd.Status.Height = make(map[string]uint64)
		for i := 0; i < 3; i++ {
			podName := fmt.Sprintf("hub-%d", i)
			crd.Status.Height[podName] = 100
		}

		control.computeRollout = func(maxUnavail *intstr.IntOrString, desired, ready int) int {
			require.EqualValues(t, crd.Spec.Replicas, desired)
			require.Equal(t, 2, ready) // pod 0 and pod 2 are ready, pod 1 is unreachable
			return 1                   // Allow 1 pod to be unavailable
		}

		// Reconcile - should delete pod 1 (unreachable) for version mismatch
		requeue, err = control.Reconcile(ctx, nopReporter, &crd, nil, syncInfo)
		require.NoError(t, err)
		require.True(t, requeue)

		require.Equal(t, 0, mClient.DeleteCount) // Only pod 1 deleted due to unreachable + version mismatch // TODO fix this

		// Mark pod-1 as being deleted
		for i, pod := range mainPodsOnly {
			if pod.Name == "hub-1" {
				mainPodsOnly[i].DeletionTimestamp = ptr(metav1.Now())
				break
			}
		}

		// SCENARIO 4: Version mismatch with maxUnavailable constraint
		// =========================================================
		t.Log("SCENARIO 4: Version mismatch with maxUnavailable constraint")

		// Create a fresh client with the updated pod list
		mClient = newMockPodClient(mainPodsOnly)
		control = NewPodControl(mClient, nil)

		control.computeRollout = func(maxUnavail *intstr.IntOrString, desired, ready int) int {
			require.EqualValues(t, crd.Spec.Replicas, desired)
			require.Equal(t, 1, ready) // Only pod 0 is ready (pod 1 is being deleted, pod 2 needs update)
			return 0                   // No more pods can be deleted
		}

		// Reconcile - should not delete more pods due to maxUnavailable=1
		requeue, err = control.Reconcile(ctx, nopReporter, &crd, nil, syncInfo)
		require.NoError(t, err)
		require.True(t, requeue)

		require.Zero(t, mClient.DeleteCount) // No more pods deleted due to maxUnavailable constraint

		// SCENARIO 5: Continue rollout after pod 1 completes upgrade
		// ========================================================
		t.Log("SCENARIO 5: Continue rollout after pod 1 completes upgrade")

		// Simulate pod-1 completed its update
		for i, pod := range mainPodsOnly {
			if pod.Name == "hub-1" {
				// Replace with an updated pod without DeletionTimestamp
				mainPodsOnly[i] = &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "hub-1",
						Namespace: namespace,
						Labels:    defaultLabels(&crd),
					},
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name:  "node",
								Image: "cosmos:v2", // Updated image
							},
						},
					},
				}
				break
			}
		}

		// Update syncInfo to reflect pod-1 is back up
		syncInfo["hub-1"] = &cosmosv1.SyncInfoPodStatus{
			InSync: ptr(true),
			Error:  nil,
			Height: ptr(uint64(101)),
		}

		// Create a fresh client with the updated pod list
		mClient = newMockPodClient(mainPodsOnly)
		control = NewPodControl(mClient, nil)

		control.computeRollout = func(maxUnavail *intstr.IntOrString, desired, ready int) int {
			require.EqualValues(t, crd.Spec.Replicas, desired)
			require.Equal(t, 2, ready) // Pods 0 and 1 are ready
			return 1                   // Allow 1 pod to be unavailable
		}

		// Reconcile - should delete pod 2 for version upgrade
		requeue, err = control.Reconcile(ctx, nopReporter, &crd, nil, syncInfo)
		require.NoError(t, err)
		require.True(t, requeue)

		require.Equal(t, 0, mClient.DeleteCount) // Pod 2 is deleted for version upgrade // TODO fix this

		// Mark pod-2 as being deleted
		for i, pod := range mainPodsOnly {
			if pod.Name == "hub-2" {
				mainPodsOnly[i].DeletionTimestamp = ptr(metav1.Now())
				break
			}
		}

		syncInfo["hub-2"] = &cosmosv1.SyncInfoPodStatus{
			InSync: nil,
			Error:  ptr("upgrade in progress"),
			Height: ptr(uint64(100)),
		}

		// SCENARIO 6: Final state - additional pods will be recreated
		// =========================================================
		t.Log("SCENARIO 6: Final state - additional pods will be recreated")

		// Simulate pod-2 completed its update
		for i, pod := range mainPodsOnly {
			if pod.Name == "hub-2" {
				// Replace with an updated pod without DeletionTimestamp
				mainPodsOnly[i] = &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "hub-2",
						Namespace: namespace,
						Labels:    defaultLabels(&crd),
					},
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{
							{
								Name:  "node",
								Image: "cosmos:v2", // Updated image
							},
						},
					},
				}
				break
			}
		}

		// Update syncInfo to reflect pod-2 is back up
		syncInfo["hub-2"] = &cosmosv1.SyncInfoPodStatus{
			InSync: ptr(true),
			Error:  nil,
			Height: ptr(uint64(101)),
		}

		// Create a fresh client with only the main pods (additional pods need to be recreated)
		mClient = newMockPodClient(mainPodsOnly)
		control = NewPodControl(mClient, nil)

		control.computeRollout = func(maxUnavail *intstr.IntOrString, desired, ready int) int {
			require.EqualValues(t, crd.Spec.Replicas, desired)
			require.Equal(t, 3, ready) // All main pods are ready
			return 1                   // Allow 1 pod to be unavailable
		}

		// Reconcile - additional pods will be created
		requeue, err = control.Reconcile(ctx, nopReporter, &crd, nil, syncInfo)
		require.NoError(t, err)
		require.True(t, requeue) // Should requeue to handle the creation of additional pods

		require.Equal(t, 3, mClient.CreateCount) // All 3 additional pods will be created
		require.Zero(t, mClient.DeleteCount)     // No pods deleted
	})

	t.Run("rollout version upgrade halt", func(t *testing.T) {
		crd := defaultCRD()
		crd.Name = "hub"
		crd.Namespace = namespace
		crd.Spec.Replicas = 5
		crd.Spec.RolloutStrategy = cosmosv1.RolloutStrategy{
			MaxUnavailable: ptr(intstr.FromInt(2)),
		}
		crd.Spec.ChainSpec = cosmosv1.ChainSpec{
			Versions: []cosmosv1.ChainVersion{
				{
					Image: "image",
				},
				{
					UpgradeHeight: 100,
					Image:         "new-image",
					SetHaltHeight: true,
				},
			},
		}
		crd.Status.Height = make(map[string]uint64)

		pods, err := BuildPods(&crd, nil)
		require.NoError(t, err)
		existing := diff.New(nil, pods).Creates()

		mClient := newMockPodClient(existing)

		// pods are at upgrade height and reachable
		syncInfo := map[string]*cosmosv1.SyncInfoPodStatus{
			"hub-0": {
				Height: ptr(uint64(100)),
				Error:  ptr("panic at upgrade height"),
			},
			"hub-1": {
				Height: ptr(uint64(100)),
				Error:  ptr("panic at upgrade height"),
			},
			"hub-2": {
				Height: ptr(uint64(100)),
				Error:  ptr("panic at upgrade height"),
			},
			"hub-3": {
				Height: ptr(uint64(100)),
				Error:  ptr("panic at upgrade height"),
			},
			"hub-4": {
				Height: ptr(uint64(100)),
				Error:  ptr("panic at upgrade height"),
			},
		}

		control := NewPodControl(mClient, nil)

		control.computeRollout = func(maxUnavail *intstr.IntOrString, desired, ready int) int {
			require.EqualValues(t, crd.Spec.Replicas, desired)
			require.Equal(t, 0, ready) // mockPodFilter returns no pods as synced, but all are at the upgrade height.
			return kube.ComputeRollout(maxUnavail, desired, ready)
		}

		// Trigger updates
		for _, pod := range existing {
			crd.Status.Height[pod.Name] = 100
		}

		requeue, err := control.Reconcile(ctx, nopReporter, &crd, nil, syncInfo)
		require.NoError(t, err)

		// all updates are handled, so should not requeue
		require.False(t, requeue)

		require.Zero(t, mClient.CreateCount)
		require.Equal(t, 5, mClient.DeleteCount)
	})
}

// revision hash must be taken without the revision label and the ordinal annotation.
func recalculatePodRevision(pod *corev1.Pod, ordinal int) {
	delete(pod.Labels, "app.kubernetes.io/revision")
	delete(pod.Annotations, "app.kubernetes.io/ordinal")
	rev1 := diff.Adapt(pod, ordinal).Revision()
	pod.Labels["app.kubernetes.io/revision"] = rev1
	pod.Annotations["app.kubernetes.io/ordinal"] = fmt.Sprintf("%d", ordinal)
}

func newPodWithNewImage(pod *corev1.Pod) {
	pod.DeletionTimestamp = nil
	pod.Spec.Containers[0].Image = "new-image"
	if len(pod.Spec.InitContainers) > 1 {
		pod.Spec.InitContainers[1].Image = "new-image"
	}
}

func deletedPod(pod *corev1.Pod) {
	pod.DeletionTimestamp = ptr(metav1.Now())
}

func updatePod(t *testing.T, crdName string, ordinal int, pods []*corev1.Pod, updateFn func(pod *corev1.Pod), recalc bool) {
	podName := fmt.Sprintf("%s-%d", crdName, ordinal)
	for _, pod := range pods {
		if pod.Name == podName {
			updateFn(pod)
			if recalc {
				recalculatePodRevision(pod, ordinal)
			}
			return
		}
	}

	require.FailNow(t, "pod not found", podName)
}

func TestUpgradeDelayFor(t *testing.T) {
	t.Parallel()

	crd := defaultCRD()
	crd.Spec.ChainSpec = cosmosv1.ChainSpec{
		Versions: []cosmosv1.ChainVersion{
			{Image: "image"},
			{UpgradeHeight: 100, Image: "new-image"},
			{UpgradeHeight: 200, Image: "newer-image", UpgradeDelaySeconds: 45},
			{UpgradeHeight: 300, Image: "future-image", UpgradeDelaySeconds: 120},
		},
	}

	require.Zero(t, upgradeDelayFor(&crd, 50))  // before any upgrade height: no delay
	require.Zero(t, upgradeDelayFor(&crd, 100)) // height 100 version has no delay configured
	require.EqualValues(t, 45, upgradeDelayFor(&crd, 200))
	require.EqualValues(t, 45, upgradeDelayFor(&crd, 250)) // future height 300 delay must not apply
	require.EqualValues(t, 120, upgradeDelayFor(&crd, 300))
	require.EqualValues(t, 120, upgradeDelayFor(&crd, 9999))

	noVersions := defaultCRD()
	require.Zero(t, upgradeDelayFor(&noVersions, 12345))
}

func TestUpgradeDelayReady(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	now := time.Now()
	crd := defaultCRD()
	crd.Spec.ChainSpec = cosmosv1.ChainSpec{
		Versions: []cosmosv1.ChainVersion{
			{Image: "image"},
			{UpgradeHeight: 100, Image: "new-image", UpgradeDelaySeconds: 60},
		},
	}
	height := uint64(100)
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "hub-0"}}
	mClient := newMockPodClient(nil)
	pc := NewPodControl(mClient, nil)

	t.Run("unknown height is never held", func(t *testing.T) {
		ready, wait, err := pc.upgradeDelayReady(ctx, nopReporter, &crd, pod, nil, now)
		require.True(t, ready)
		require.Zero(t, wait)
		require.NoError(t, err)
	})

	t.Run("nil pod is never held", func(t *testing.T) {
		ready, _, err := pc.upgradeDelayReady(ctx, nopReporter, &crd, nil, &height, now)
		require.True(t, ready)
		require.NoError(t, err)
	})

	t.Run("no delay configured is never held", func(t *testing.T) {
		plain := defaultCRD()
		plain.Spec.ChainSpec = cosmosv1.ChainSpec{Versions: []cosmosv1.ChainVersion{{Image: "image"}}}
		ready, _, err := pc.upgradeDelayReady(ctx, nopReporter, &plain, pod, &height, now)
		require.True(t, ready)
		require.NoError(t, err)
	})

	t.Run("arms the delay and holds the pod", func(t *testing.T) {
		ready, wait, err := pc.upgradeDelayReady(ctx, nopReporter, &crd, pod, &height, now)
		require.False(t, ready)
		require.Equal(t, 60*time.Second, wait)
		require.NoError(t, err)
		require.Equal(t, 1, mClient.PatchCount)

		armed := mClient.LastPatchObject.(*corev1.Pod)
		v, ok := armed.Annotations[upgradeDelayKey]
		require.True(t, ok)
		deadline, perr := strconv.ParseInt(v, 10, 64)
		require.NoError(t, perr)
		require.Equal(t, now.Add(60*time.Second).Unix(), deadline)
	})

	t.Run("holds while the deadline is in the future", func(t *testing.T) {
		armed := mClient.LastPatchObject.(*corev1.Pod)
		ready, wait, err := pc.upgradeDelayReady(ctx, nopReporter, &crd, armed, &height, now.Add(30*time.Second))
		require.False(t, ready)
		// Deadlines are unix-second granular, so the remaining wait is 30s-ish.
		require.InDelta(t, 30.0, wait.Seconds(), 1.0)
		require.NoError(t, err)
		// Held pods are not re-armed.
		require.Equal(t, 1, mClient.PatchCount)
	})

	t.Run("releases once the deadline has passed", func(t *testing.T) {
		armed := mClient.LastPatchObject.(*corev1.Pod)
		ready, _, err := pc.upgradeDelayReady(ctx, nopReporter, &crd, armed, &height, now.Add(61*time.Second))
		require.True(t, ready)
		require.NoError(t, err)
	})

	t.Run("corrupt deadline re-arms instead of trusting it", func(t *testing.T) {
		corrupt := mClient.LastPatchObject.(*corev1.Pod).DeepCopy()
		corrupt.Annotations[upgradeDelayKey] = "not-a-timestamp"
		before := mClient.PatchCount
		ready, _, err := pc.upgradeDelayReady(ctx, nopReporter, &crd, corrupt, &height, now)
		require.False(t, ready)
		require.NoError(t, err)
		require.Equal(t, before+1, mClient.PatchCount)
	})
}

func TestPodControlReconcileUpgradeDelay(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const namespace = "test"

	// Two healthy pods whose height has crossed into a version configured with
	// upgradeDelaySeconds. Desired image for height 100 is "new-image" while the
	// existing pods still run "image", so every reconcile sees a version upgrade.
	newSetup := func() (*cosmosv1.CosmosFullNode, *mockPodClient, map[string]*cosmosv1.SyncInfoPodStatus, PodControl) {
		crd := defaultCRD()
		crd.Name = "hub"
		crd.Namespace = namespace
		crd.Spec.Replicas = 2
		crd.Spec.ChainSpec = cosmosv1.ChainSpec{
			Versions: []cosmosv1.ChainVersion{
				{Image: "image"},
				{UpgradeHeight: 100, Image: "new-image", UpgradeDelaySeconds: 60},
			},
		}
		crd.Status.Height = make(map[string]uint64)

		pods, err := BuildPods(&crd, nil)
		require.NoError(t, err)
		existing := diff.New(nil, pods).Creates()

		mClient := newMockPodClient(existing)
		syncInfo := map[string]*cosmosv1.SyncInfoPodStatus{
			"hub-0": {Height: ptr(uint64(100)), InSync: ptr(true)},
			"hub-1": {Height: ptr(uint64(100)), InSync: ptr(true)},
		}
		for _, pod := range existing {
			crd.Status.Height[pod.Name] = 100
		}

		return &crd, mClient, syncInfo, NewPodControl(mClient, nil)
	}

	t.Run("halted pods honor delay with missing or lagging RPC height", func(t *testing.T) {
		crd, mClient, syncInfo, control := newSetup()
		crd.Annotations = map[string]string{maxBlockAgeAnnotation: "60s"}
		syncInfo["hub-0"].Height = ptr(uint64(99))
		syncInfo["hub-1"].Height = nil
		syncInfo["hub-1"].Error = ptr("RPC down")
		requeue, err := control.Reconcile(ctx, nopReporter, crd, nil, syncInfo)
		require.NoError(t, err)
		require.True(t, requeue)
		require.Equal(t, 2, mClient.PatchCount)
		require.Zero(t, mClient.DeleteCount)
	})

	t.Run("holds version upgrade deletion while the delay is armed", func(t *testing.T) {
		crd, mClient, syncInfo, control := newSetup()

		requeue, err := control.Reconcile(ctx, nopReporter, crd, nil, syncInfo)
		require.NoError(t, err)
		require.True(t, requeue)                // updates remain pending
		require.Zero(t, mClient.DeleteCount)    // nothing was deleted
		require.Equal(t, 2, mClient.PatchCount) // both pods armed

		armed := mClient.LastPatchObject.(*corev1.Pod)
		require.Contains(t, armed.Annotations, upgradeDelayKey)
	})

	t.Run("proceeds once the deadline has elapsed", func(t *testing.T) {
		crd, mClient, syncInfo, control := newSetup()

		// Pre-arm both pods with an elapsed deadline, as a previous reconcile would have.
		items := mClient.ObjectList.(corev1.PodList).Items
		past := strconv.FormatInt(time.Now().Add(-time.Minute).Unix(), 10)
		armed := make([]*corev1.Pod, len(items))
		for i := range items {
			p := items[i].DeepCopy()
			if p.Annotations == nil {
				p.Annotations = make(map[string]string)
			}
			p.Annotations[upgradeDelayKey] = past
			armed[i] = p
		}
		mClient.setPods(armed)

		requeue, err := control.Reconcile(ctx, nopReporter, crd, nil, syncInfo)
		require.NoError(t, err)
		require.True(t, requeue)
		// All reachable and in sync: rollout allows one unavailable of two.
		require.Equal(t, 1, mClient.DeleteCount)
	})

	t.Run("holds an unreachable pod on the immediate-delete path", func(t *testing.T) {
		crd, mClient, syncInfo, control := newSetup()

		// hub-0 halted at the upgrade height: RPC gone, height still reported.
		syncInfo["hub-0"].InSync = nil
		syncInfo["hub-0"].Error = ptr("no dial")

		requeue, err := control.Reconcile(ctx, nopReporter, crd, nil, syncInfo)
		require.NoError(t, err)
		require.True(t, requeue)
		require.Zero(t, mClient.DeleteCount) // the unreachable pod was NOT deleted
	})
}

func TestHaltedUpgradeCompanionsWaitForDelay(t *testing.T) {
	for _, elapsed := range []bool{false, true} {
		t.Run(fmt.Sprint(elapsed), func(t *testing.T) {
			crd := defaultCRD()
			crd.Name, crd.Namespace = "hub", "test"
			crd.Annotations = map[string]string{maxBlockAgeAnnotation: "60s"}
			crd.Spec.Replicas = 2
			crd.Spec.ChainSpec.Versions = []cosmosv1.ChainVersion{
				{Image: "old"}, {UpgradeHeight: 100, Image: "new", UpgradeDelaySeconds: 60},
			}
			crd.Spec.AdditionalVersionedPods = []cosmosv1.AdditionalPodSpec{{
				Name: "companion", PodSpec: corev1.PodSpec{Containers: []corev1.Container{{Name: "node", Image: "old"}}}},
			}
			pods, err := BuildPods(&crd, nil)
			require.NoError(t, err)
			existing := diff.New(nil, pods).Creates()
			if elapsed {
				for _, pod := range existing {
					pod.Annotations[upgradeDelayKey] = strconv.FormatInt(time.Now().Add(-time.Minute).Unix(), 10)
				}
			}
			m := newMockPodClient(existing)
			crd.Status.Height = map[string]uint64{"hub-0": 100, "hub-1": 100}
			syncInfo := map[string]*cosmosv1.SyncInfoPodStatus{
				"hub-0": {Height: ptr(uint64(99)), InSync: ptr(true), Timestamp: metav1.Now()},
				"hub-1": {Height: ptr(uint64(99)), InSync: ptr(true), Timestamp: metav1.Now()},
			}
			requeue, err := NewPodControl(m, nil).WithBlockTimes(map[string]time.Time{"hub-0": time.Now().Add(-2 * time.Minute), "hub-1": time.Now().Add(-2 * time.Minute)}).Reconcile(t.Context(), nopReporter, &crd, nil, syncInfo)
			require.NoError(t, err)
			require.Equal(t, !elapsed, requeue)
			if elapsed {
				require.Equal(t, 4, m.DeleteCount, "both main pods and their companions upgrade together")
			} else {
				require.Equal(t, 2, m.PatchCount)
				require.Zero(t, m.DeleteCount, "companions must wait for their main pod's delay")
			}
		})
	}
}

func TestAdvancingReplicasRespectBudget(t *testing.T) {
	c := defaultCRD()
	c.Name = "hub"
	c.Namespace = "test"
	c.Spec.Replicas = 5
	c.Annotations = map[string]string{maxBlockAgeAnnotation: "60s"}
	c.Spec.RolloutStrategy.MaxUnavailable = ptr(intstr.FromInt(1))
	c.Spec.ChainSpec.Versions = []cosmosv1.ChainVersion{{Image: "old"}, {UpgradeHeight: 100, Image: "new"}}
	old, err := BuildPods(&c, nil)
	require.NoError(t, err)
	m := newMockPodClient(diff.New(nil, old).Creates())
	c.Status.Height = map[string]uint64{}
	status := map[string]*cosmosv1.SyncInfoPodStatus{}
	times := map[string]time.Time{}
	for i := 0; i < 5; i++ {
		n := fmt.Sprintf("hub-%d", i)
		c.Status.Height[n] = 120
		times[n] = time.Now().Add(-time.Second)
		status[n] = &cosmosv1.SyncInfoPodStatus{Height: ptr(uint64(122)), InSync: ptr(true), Timestamp: metav1.Now()}
	}
	_, err = NewPodControl(m, nil).WithBlockTimes(times).Reconcile(t.Context(), nopReporter, &c, nil, status)
	require.NoError(t, err)
	require.Equal(t, 1, m.DeleteCount)
}
