package fullnode

import (
	"context"
	"fmt"

	cosmosv1 "github.com/bryanlabs/cosmos-operator/api/v1"
	"github.com/bryanlabs/cosmos-operator/internal/diff"
	"github.com/bryanlabs/cosmos-operator/internal/kube"
	corev1 "k8s.io/api/core/v1"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// ServiceControl creates or updates Services.
type ServiceControl struct {
	client Client
}

func NewServiceControl(client Client) ServiceControl {
	return ServiceControl{
		client: client,
	}
}

// Reconcile creates or updates services.
// Some services, like P2P, reserve public addresses of which should not change.
// Therefore, services are never deleted unless the CRD itself is deleted.
func (sc ServiceControl) Reconcile(ctx context.Context, log kube.Logger, crd *cosmosv1.CosmosFullNode) kube.ReconcileError {
	var svcs corev1.ServiceList
	if err := sc.client.List(ctx, &svcs,
		client.InNamespace(crd.Namespace),
		client.MatchingFields{kube.ControllerOwnerField: crd.Name},
	); err != nil {
		return kube.TransientError(fmt.Errorf("list existing services: %w", err))
	}

	current := ptrSlice(svcs.Items)
	want := BuildServices(crd)
	diffed := diff.New(current, want)

	for _, svc := range diffed.Creates() {
		log.Info("Creating service", "svcName", svc.Name)
		if err := ctrl.SetControllerReference(crd, svc, sc.client.Scheme()); err != nil {
			return kube.TransientError(fmt.Errorf("set controller reference on service %q: %w", svc.Name, err))
		}
		if err := sc.client.Create(ctx, svc); kube.IsAlreadyExists(err) {
			// Legacy Services without an owner reference are absent from the indexed list.
			var live corev1.Service
			if err := sc.client.Get(ctx, client.ObjectKeyFromObject(svc), &live); err != nil {
				return kube.TransientError(fmt.Errorf("read existing service %q: %w", svc.Name, err))
			}
			svc.OwnerReferences = live.OwnerReferences
			if err := ctrl.SetControllerReference(crd, svc, sc.client.Scheme()); err != nil {
				return kube.TransientError(fmt.Errorf("adopt service %q: %w", svc.Name, err))
			}
			if err := sc.updateService(ctx, svc, &live); err != nil {
				return err
			}
		} else if err != nil {
			return kube.TransientError(fmt.Errorf("create service %q: %w", svc.Name, err))
		}
	}

	existing := make(map[string]*corev1.Service, len(current))
	for _, svc := range current {
		existing[svc.Name] = svc
	}

	for _, svc := range diffed.Updates() {
		log.Info("Updating service", "svcName", svc.Name)
		if err := sc.updateService(ctx, svc, existing[svc.Name]); err != nil {
			return err
		}
	}
	return nil
}

func (sc ServiceControl) updateService(ctx context.Context, svc, live *corev1.Service) kube.ReconcileError {
	svc.ResourceVersion = live.ResourceVersion
	svc.Finalizers = live.Finalizers
	// Other controllers may assign an immutable class. It is only valid on LoadBalancer Services.
	if svc.Spec.Type == corev1.ServiceTypeLoadBalancer {
		svc.Spec.LoadBalancerClass = live.Spec.LoadBalancerClass
	}
	if err := sc.client.Update(ctx, svc); err != nil {
		return kube.TransientError(fmt.Errorf("update service %q: %w", svc.Name, err))
	}
	return nil
}
