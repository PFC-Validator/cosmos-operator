package fullnode

import (
	"context"
	"fmt"
	"sync"

	cosmosv1 "github.com/bryanlabs/cosmos-operator/api/v1"
	snapshotv1 "github.com/kubernetes-csi/external-snapshotter/client/v6/apis/volumesnapshot/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type mockClient[T client.Object] struct {
	mu sync.Mutex

	Object       any
	GetObjectKey client.ObjectKey
	GetObjectErr error

	ObjectList  any
	GotListOpts []client.ListOption
	ListErr     error

	CreateCount      int
	LastCreateObject T
	CreatedObjects   []T

	DeleteCount int

	PatchCount      int
	LastPatchObject client.Object
	LastPatch       client.Patch

	LastUpdateObject T
	UpdateCount      int
	UpdateErr        error
}

func (m *mockClient[T]) Get(ctx context.Context, key client.ObjectKey, obj client.Object, _ ...client.GetOption) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if ctx == nil {
		panic("nil context")
	}
	m.GetObjectKey = key
	if m.Object == nil {
		return m.GetObjectErr
	}

	switch ref := obj.(type) {
	case *corev1.ConfigMap:
		*ref = m.Object.(corev1.ConfigMap)
	case *corev1.Secret:
		*ref = m.Object.(corev1.Secret)
	case *corev1.PersistentVolumeClaim:
		*ref = m.Object.(corev1.PersistentVolumeClaim)
	case *cosmosv1.CosmosFullNode:
		*ref = m.Object.(cosmosv1.CosmosFullNode)
	case *snapshotv1.VolumeSnapshot:
		*ref = m.Object.(snapshotv1.VolumeSnapshot)
	default:
		panic(fmt.Errorf("unknown Object type: %T", m.ObjectList))
	}
	return m.GetObjectErr
}

func (m *mockClient[T]) List(ctx context.Context, list client.ObjectList, opts ...client.ListOption) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if ctx == nil {
		panic("nil context")
	}
	m.GotListOpts = opts

	if m.ObjectList == nil {
		return nil
	}

	// A caller may List several types while the mock holds only one. When the stored list is a
	// different type, leave the result empty, which is what the API returns when nothing matches.
	switch ref := list.(type) {
	case *corev1.PodList:
		if v, ok := m.ObjectList.(corev1.PodList); ok {
			*ref = v
		}
	case *corev1.PersistentVolumeClaimList:
		if v, ok := m.ObjectList.(corev1.PersistentVolumeClaimList); ok {
			*ref = v
		}
	case *corev1.ServiceList:
		if v, ok := m.ObjectList.(corev1.ServiceList); ok {
			*ref = v
		}
	case *corev1.ConfigMapList:
		if v, ok := m.ObjectList.(corev1.ConfigMapList); ok {
			*ref = v
		}
	case *corev1.SecretList:
		if v, ok := m.ObjectList.(corev1.SecretList); ok {
			*ref = v
		}
	case *corev1.ServiceAccountList:
		if v, ok := m.ObjectList.(corev1.ServiceAccountList); ok {
			*ref = v
		}
	case *rbacv1.RoleList:
		if v, ok := m.ObjectList.(rbacv1.RoleList); ok {
			*ref = v
		}
	case *rbacv1.RoleBindingList:
		if v, ok := m.ObjectList.(rbacv1.RoleBindingList); ok {
			*ref = v
		}
	default:
		panic(fmt.Errorf("unknown ObjectList type: %T", list))
	}

	return m.ListErr
}

func (m *mockClient[T]) Create(ctx context.Context, obj client.Object, opts ...client.CreateOption) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if ctx == nil {
		panic("nil context")
	}
	m.LastCreateObject = obj.(T)
	m.CreatedObjects = append(m.CreatedObjects, obj.(T))
	m.CreateCount++
	return nil
}

func (m *mockClient[T]) Delete(ctx context.Context, obj client.Object, opts ...client.DeleteOption) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if ctx == nil {
		panic("nil context")
	}
	m.DeleteCount++
	return nil
}

func (m *mockClient[T]) Update(ctx context.Context, obj client.Object, opts ...client.UpdateOption) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if ctx == nil {
		panic("nil context")
	}
	m.UpdateCount++
	m.LastUpdateObject = obj.(T)
	return m.UpdateErr
}

func (m *mockClient[T]) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
	m.mu.Lock()
	defer m.mu.Unlock()

	if ctx == nil {
		panic("nil context")
	}
	m.PatchCount++
	m.LastPatchObject = obj
	m.LastPatch = patch
	return nil
}

func (m *mockClient[T]) DeleteAllOf(ctx context.Context, obj client.Object, opts ...client.DeleteAllOfOption) error {
	panic("implement me")
}

func (m *mockClient[T]) Scheme() *runtime.Scheme {
	m.mu.Lock()
	defer m.mu.Unlock()

	scheme := runtime.NewScheme()
	if err := cosmosv1.AddToScheme(scheme); err != nil {
		panic(err)
	}
	return scheme
}

func (m *mockClient[T]) Status() client.StatusWriter {
	return &mockSubResourceWriter[T]{parent: m}
}

// GroupVersionKindFor and IsObjectNamespaced were added to client.Client in controller-runtime
// 0.15. Tests never exercise them.
func (m *mockClient[T]) GroupVersionKindFor(runtime.Object) (schema.GroupVersionKind, error) {
	panic("implement me")
}

func (m *mockClient[T]) IsObjectNamespaced(runtime.Object) (bool, error) {
	panic("implement me")
}

func (m *mockClient[T]) SubResource(string) client.SubResourceClient {
	panic("implement me")
}

// mockSubResourceWriter exists because SubResourceWriter.Create takes a different shape than
// Client.Create, so one type cannot satisfy both. Status updates delegate to the parent so existing
// assertions on UpdateCount and LastUpdateObject keep working.
type mockSubResourceWriter[T client.Object] struct {
	parent *mockClient[T]
}

func (w *mockSubResourceWriter[T]) Create(ctx context.Context, obj client.Object, subResource client.Object, opts ...client.SubResourceCreateOption) error {
	panic("implement me")
}

func (w *mockSubResourceWriter[T]) Update(ctx context.Context, obj client.Object, opts ...client.SubResourceUpdateOption) error {
	return w.parent.Update(ctx, obj)
}

func (w *mockSubResourceWriter[T]) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
	return w.parent.Patch(ctx, obj, patch)
}

func (m *mockClient[T]) RESTMapper() meta.RESTMapper {
	panic("implement me")
}
