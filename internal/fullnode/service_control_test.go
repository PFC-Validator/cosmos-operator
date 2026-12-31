package fullnode

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func TestServiceControl_Reconcile(t *testing.T) {
	t.Parallel()

	type mockSvcClient = mockClient[*corev1.Service]

	ctx := context.Background()

	t.Run("happy path", func(t *testing.T) {
		crd := defaultCRD()
		crd.Namespace = "test"
		crd.Spec.Replicas = 3
		crd.Spec.Service.MaxP2PExternalAddresses = ptr(int32(2)) // Causes 1 p2p service to be created.

		var mClient mockSvcClient
		mClient.ObjectList = corev1.ServiceList{Items: []corev1.Service{
			{ObjectMeta: metav1.ObjectMeta{Name: "osmosis-p2p-0", Namespace: crd.Namespace}}, // update
			{ObjectMeta: metav1.ObjectMeta{Name: "osmosis-rpc", Namespace: crd.Namespace}},   // update
			{ObjectMeta: metav1.ObjectMeta{Name: "osmosis-99", Namespace: crd.Namespace}},    // Tests we never delete services.
		}}

		control := NewServiceControl(&mClient)
		err := control.Reconcile(ctx, nopReporter, &crd)
		require.NoError(t, err)

		require.Len(t, mClient.GotListOpts, 2)
		var listOpt client.ListOptions
		for _, opt := range mClient.GotListOpts {
			opt.ApplyToList(&listOpt)
		}
		require.Equal(t, "test", listOpt.Namespace)
		require.Zero(t, listOpt.Limit)
		require.Equal(t, ".metadata.controller=osmosis", listOpt.FieldSelector.String())

		require.Equal(t, 2, mClient.CreateCount) // Created 2 p2p services.
		require.Equal(t, "osmosis-p2p-2", mClient.LastCreateObject.Name)
		require.NotEmpty(t, mClient.LastCreateObject.OwnerReferences)
		require.Equal(t, crd.Name, mClient.LastCreateObject.OwnerReferences[0].Name)
		require.Equal(t, "CosmosFullNode", mClient.LastCreateObject.OwnerReferences[0].Kind)
		require.True(t, *mClient.LastCreateObject.OwnerReferences[0].Controller)

		require.Equal(t, 2, mClient.UpdateCount)
		require.Zero(t, mClient.DeleteCount) // Services are never deleted.
	})

	t.Run("update keeps loadBalancerClass and finalizers set by other controllers", func(t *testing.T) {
		crd := defaultCRD()
		crd.Namespace = "test"
		crd.Spec.Service.RPCTemplate.Type = ptr(corev1.ServiceTypeLoadBalancer)

		var mClient mockSvcClient
		mClient.ObjectList = corev1.ServiceList{Items: []corev1.Service{{
			ObjectMeta: metav1.ObjectMeta{
				Name:       "osmosis-rpc",
				Namespace:  crd.Namespace,
				Finalizers: []string{"service.k8s.aws/resources"},
			},
			Spec: corev1.ServiceSpec{Type: corev1.ServiceTypeLoadBalancer, LoadBalancerClass: ptr("service.k8s.aws/nlb")},
		}}}

		control := NewServiceControl(&mClient)
		err := control.Reconcile(ctx, nopReporter, &crd)
		require.NoError(t, err)

		require.Equal(t, 1, mClient.UpdateCount)
		got := mClient.LastUpdateObject
		require.Equal(t, "osmosis-rpc", got.Name)
		require.Equal(t, []string{"service.k8s.aws/resources"}, got.Finalizers)
		require.Equal(t, "service.k8s.aws/nlb", *got.Spec.LoadBalancerClass)
	})

	t.Run("adopt a legacy service while changing to ClusterIP", func(t *testing.T) {
		crd := defaultCRD()
		crd.Namespace = "test"
		m := &legacyServiceClient{}
		m.ObjectList = corev1.ServiceList{}
		require.NoError(t, NewServiceControl(m).Reconcile(ctx, nopReporter, &crd))
		require.Equal(t, 1, m.UpdateCount)
		got := m.LastUpdateObject
		require.Equal(t, "42", got.ResourceVersion)
		require.Equal(t, []string{"service.k8s.aws/resources"}, got.Finalizers)
		require.Equal(t, corev1.ServiceTypeClusterIP, got.Spec.Type)
		require.Nil(t, got.Spec.LoadBalancerClass)
		require.Equal(t, crd.Name, metav1.GetControllerOf(got).Name)
	})
}

type legacyServiceClient struct {
	mockClient[*corev1.Service]
}

func (m *legacyServiceClient) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	if obj.GetName() == "osmosis-rpc" {
		return apierrors.NewAlreadyExists(corev1.Resource("services"), obj.GetName())
	}
	return m.mockClient.Create(ctx, obj, opts...)
}

func (m *legacyServiceClient) Get(_ context.Context, key client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
	svc := obj.(*corev1.Service)
	svc.Name, svc.Namespace = key.Name, key.Namespace
	svc.ResourceVersion = "42"
	svc.Finalizers = []string{"service.k8s.aws/resources"}
	svc.Spec.Type = corev1.ServiceTypeLoadBalancer
	svc.Spec.LoadBalancerClass = ptr("service.k8s.aws/nlb")
	return nil
}
