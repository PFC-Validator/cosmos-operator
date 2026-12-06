package controllers

import (
	"context"
	"errors"
	"testing"
	"time"

	cosmosv1 "github.com/bryanlabs/cosmos-operator/api/v1"
	"github.com/bryanlabs/cosmos-operator/internal/fullnode"
	"github.com/bryanlabs/cosmos-operator/internal/kube"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
)

// The controllers package had no tests. These cover the reconcile cadence knob, including the
// guard that stops a bad value turning into a hot reconcile loop.
func TestWithReconcilePeriod(t *testing.T) {
	t.Run("defaults to the historical cadence", func(t *testing.T) {
		r := NewFullNode(nil, nil, nil, nil)
		require.Equal(t, defaultReconcilePeriod, r.reconcilePeriod)
		require.Equal(t, 60*time.Second, r.reconcilePeriod)
	})

	t.Run("applies a supplied period", func(t *testing.T) {
		r := NewFullNode(nil, nil, nil, nil, WithReconcilePeriod(5*time.Minute))
		require.Equal(t, 5*time.Minute, r.reconcilePeriod)
	})

	for _, bad := range []time.Duration{0, -1 * time.Second} {
		t.Run("ignores non-positive period "+bad.String(), func(t *testing.T) {
			r := NewFullNode(nil, nil, nil, nil, WithReconcilePeriod(bad))
			require.Equal(t, defaultReconcilePeriod, r.reconcilePeriod,
				"a non-positive period must not be applied, it would requeue immediately forever")
		})
	}

	t.Run("later options win", func(t *testing.T) {
		r := NewFullNode(nil, nil, nil, nil,
			WithReconcilePeriod(10*time.Second),
			WithReconcilePeriod(30*time.Second),
		)
		require.Equal(t, 30*time.Second, r.reconcilePeriod)
	})
}

func TestTenantPolicyRejectsBeforeCreatingChildren(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, clientgoscheme.AddToScheme(scheme))
	require.NoError(t, cosmosv1.AddToScheme(scheme))

	crd := &cosmosv1.CosmosFullNode{
		ObjectMeta: metav1.ObjectMeta{Name: "tenant-node", Namespace: "tenant", Generation: 7},
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(crd).WithObjects(crd).Build()
	recorder := record.NewFakeRecorder(10)
	r := NewFullNode(
		c,
		recorder,
		fullnode.NewStatusClient(c),
		nil,
		WithSpecValidator(func(*cosmosv1.CosmosFullNode) error { return errors.New("forbidden escape hatch") }),
		WithManagedWorkloadRBAC(false),
	)

	result, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(crd)})
	require.NoError(t, err)
	require.Equal(t, stopResult, result)

	var got cosmosv1.CosmosFullNode
	require.NoError(t, c.Get(context.Background(), client.ObjectKeyFromObject(crd), &got))
	require.Equal(t, int64(7), got.Status.ObservedGeneration)
	require.Equal(t, cosmosv1.FullNodePhaseError, got.Status.Phase)
	require.Contains(t, *got.Status.StatusMessage, "forbidden escape hatch")

	assertEmpty := func(list client.ObjectList) { require.NoError(t, c.List(context.Background(), list)) }
	var pods corev1.PodList
	assertEmpty(&pods)
	require.Empty(t, pods.Items)
	var services corev1.ServiceList
	assertEmpty(&services)
	require.Empty(t, services.Items)
	var pvcs corev1.PersistentVolumeClaimList
	assertEmpty(&pvcs)
	require.Empty(t, pvcs.Items)
	var secrets corev1.SecretList
	assertEmpty(&secrets)
	require.Empty(t, secrets.Items)
}

// resultWithErr decides whether a failed reconcile is retried or parked for a human. Getting it
// backwards either wedges a recoverable chain or hides an unrecoverable one behind endless retries.
func TestResultWithErr(t *testing.T) {
	newReconciler := func() (*CosmosFullNodeReconciler, *record.FakeRecorder) {
		rec := record.NewFakeRecorder(10)
		r := NewFullNode(nil, rec, nil, nil)
		return r, rec
	}

	t.Run("transient errors requeue and are retried", func(t *testing.T) {
		r, rec := newReconciler()
		var crd cosmosv1.CosmosFullNode

		result, err := r.resultWithErr(&crd, kube.TransientError(errors.New("api server hiccup")))

		require.Error(t, err)
		require.Equal(t, requeueResult, result)
		require.NotZero(t, result.RequeueAfter, "a transient error must schedule another attempt")
		require.Equal(t, cosmosv1.FullNodePhaseTransientError, crd.Status.Phase)
		require.Contains(t, *crd.Status.StatusMessage, "system is retrying")
		require.Contains(t, <-rec.Events, "ErrorTransient")
	})

	t.Run("unrecoverable errors stop and ask for a human", func(t *testing.T) {
		r, rec := newReconciler()
		var crd cosmosv1.CosmosFullNode

		result, err := r.resultWithErr(&crd, kube.UnrecoverableError(errors.New("bad config")))

		require.Error(t, err)
		require.Equal(t, stopResult, result)
		require.Zero(t, result.RequeueAfter, "an unrecoverable error must not spin")
		require.False(t, result.Requeue)
		require.Equal(t, cosmosv1.FullNodePhaseError, crd.Status.Phase)
		require.Contains(t, *crd.Status.StatusMessage, "human intervention required")
		require.Contains(t, <-rec.Events, "Error")
	})

	t.Run("a mixed batch is transient only if every error is", func(t *testing.T) {
		r, _ := newReconciler()
		var crd cosmosv1.CosmosFullNode

		errs := &kube.ReconcileErrors{}
		errs.Append(kube.TransientError(errors.New("transient")))
		errs.Append(kube.UnrecoverableError(errors.New("fatal")))

		result, _ := r.resultWithErr(&crd, errs)
		require.Equal(t, stopResult, result,
			"one unrecoverable error in the batch must not be retried forever")
		require.Equal(t, cosmosv1.FullNodePhaseError, crd.Status.Phase)
	})
}
