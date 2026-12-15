package fullnode

import (
	"context"
	"errors"
	"testing"

	cosmosv1 "github.com/bryanlabs/cosmos-operator/api/v1"
	"github.com/bryanlabs/cosmos-operator/internal/diff"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type evictionClient struct {
	*mockPodClient
	deleted     string
	options     client.DeleteOptions
	invalidated []string
	failure     error
}

func (c *evictionClient) Delete(_ context.Context, obj client.Object, opts ...client.DeleteOption) error {
	c.deleted = obj.GetName()
	c.options.ApplyOptions(opts)
	return c.failure
}
func (c *evictionClient) Invalidate(_ client.ObjectKey, pods []string) {
	c.invalidated = append(c.invalidated, pods...)
}

func TestRecoverEvictedPod(t *testing.T) {
	for _, target := range []string{"osmosis-0", "bifrost-0"} {
		t.Run(target, func(t *testing.T) {
			crd := defaultCRD()
			crd.UID = "controller"
			crd.Spec.Replicas = 1
			crd.Spec.AdditionalVersionedPods = []cosmosv1.AdditionalPodSpec{{Name: "bifrost", PodSpec: corev1.PodSpec{Containers: []corev1.Container{{Name: "bifrost", Image: "bifrost:v1"}}}}}
			desired, err := BuildPods(&crd, nil)
			require.NoError(t, err)
			pods := diff.New(nil, desired).Creates()
			require.Len(t, pods, 2)
			var healthy []*corev1.Pod
			var failed *corev1.Pod
			for _, p := range pods {
				if p.Name == target {
					failed = p
				} else {
					healthy = append(healthy, p)
				}
			}
			require.NotNil(t, failed)
			failed.OwnerReferences = []metav1.OwnerReference{{Controller: ptr(true), UID: crd.UID}}
			failed.UID = "evicted"
			failed.Status = corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Evicted"}
			c := &evictionClient{mockPodClient: newMockPodClient(pods)}
			ctl := NewPodControl(c, c)
			info := map[string]*cosmosv1.SyncInfoPodStatus{target: {Error: ptr("no route to host")}}
			requeue, recErr := ctl.Reconcile(context.Background(), nopReporter, &crd, nil, info)
			require.Nil(t, recErr)
			require.True(t, requeue)
			require.Equal(t, target, c.deleted)
			require.NotNil(t, c.options.Preconditions)
			require.Equal(t, failed.UID, *c.options.Preconditions.UID)
			require.Equal(t, []string{target}, c.invalidated)
			require.Empty(t, info)
			require.Zero(t, c.CreateCount)
			c.setPods(healthy)
			requeue, recErr = ctl.Reconcile(context.Background(), nopReporter, &crd, nil, info)
			require.Nil(t, recErr)
			require.True(t, requeue)
			require.Equal(t, 1, c.CreateCount)
			require.Equal(t, target, c.LastCreateObject.Name)
			require.Equal(t, failed.Spec.Volumes, c.LastCreateObject.Spec.Volumes)
		})
	}
}

func TestEvictionGuards(t *testing.T) {
	for _, tc := range []string{"running", "unknown", "other failure", "deleting", "old owner", "delete conflict"} {
		t.Run(tc, func(t *testing.T) {
			crd := defaultCRD()
			crd.UID = "controller"
			crd.Spec.Replicas = 1
			desired, err := BuildPods(&crd, nil)
			require.NoError(t, err)
			pods := diff.New(nil, desired).Creates()
			p := pods[0]
			p.OwnerReferences = []metav1.OwnerReference{{Controller: ptr(true), UID: crd.UID}}
			p.UID = "old"
			p.Status = corev1.PodStatus{Phase: corev1.PodFailed, Reason: "Evicted"}
			var failure error
			switch tc {
			case "running":
				p.Status.Phase = corev1.PodRunning
			case "unknown":
				p.Status.Phase = corev1.PodUnknown
			case "other failure":
				p.Status.Reason = "Error"
			case "deleting":
				p.DeletionTimestamp = ptr(metav1.Now())
			case "old owner":
				p.OwnerReferences[0].UID = "obsolete"
			case "delete conflict":
				failure = errors.New("uid changed")
			}
			c := &evictionClient{mockPodClient: newMockPodClient(pods), failure: failure}
			info := map[string]*cosmosv1.SyncInfoPodStatus{p.Name: {}}
			_, recErr := NewPodControl(c, c).Reconcile(context.Background(), nopReporter, &crd, nil, info)
			require.Equal(t, tc == "old owner" || tc == "delete conflict", recErr != nil)
			if failure == nil {
				require.Empty(t, c.deleted)
			}
			require.Empty(t, c.invalidated)
			require.Contains(t, info, p.Name)
			require.Zero(t, c.CreateCount)
		})
	}
}
