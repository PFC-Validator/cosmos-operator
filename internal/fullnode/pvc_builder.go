package fullnode

import (
	"fmt"

	cosmosv1 "github.com/bryanlabs/cosmos-operator/api/v1"
	"github.com/bryanlabs/cosmos-operator/internal/diff"
	"github.com/bryanlabs/cosmos-operator/internal/kube"
	"gopkg.in/inf.v0"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	snapshotGrowthFactor = 102
)

var (
	defaultAccessModes = []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}
)

// BuildPVCs outputs desired PVCs given the crd.
func BuildPVCs(
	crd *cosmosv1.CosmosFullNode,
	dataSources map[int32]*dataSource,
	currentPVCs []*corev1.PersistentVolumeClaim,
) []diff.Resource[*corev1.PersistentVolumeClaim] {
	base := corev1.PersistentVolumeClaim{
		TypeMeta: metav1.TypeMeta{
			APIVersion: "v1",
			Kind:       "PersistentVolumeClaim",
		},
		ObjectMeta: metav1.ObjectMeta{
			Namespace:   crd.Namespace,
			Labels:      defaultLabels(crd),
			Annotations: make(map[string]string),
		},
	}

	var pvcs []diff.Resource[*corev1.PersistentVolumeClaim]
	for i := crd.Spec.Ordinals.Start; i < crd.Spec.Ordinals.Start+crd.Spec.Replicas; i++ {
		if pvcDisabled(crd, i) {
			continue
		}

		pvc := base.DeepCopy()
		name := pvcName(crd, i)
		pvc.Name = name
		podName := instanceName(crd, i)
		pvc.Labels[kube.InstanceLabel] = podName

		var dataSource *corev1.TypedLocalObjectReference
		var existingSize resource.Quantity
		if ds, ok := dataSources[i]; ok && ds != nil {
			dataSource = ds.ref
		} else {
			for _, pvc := range currentPVCs {
				if pvc.Name == name {
					if pvc.DeletionTimestamp == nil && pvc.Status.Phase == corev1.ClaimBound {
						existingSize = pvc.Status.Capacity[corev1.ResourceStorage]
					}
					break
				}
			}
		}

		tpl := crd.Spec.VolumeClaimTemplate
		if override, ok := crd.Spec.InstanceOverrides[podName]; ok {
			if overrideTpl := override.VolumeClaimTemplate; overrideTpl != nil {
				tpl = *overrideTpl
			}
		}

		pvc.Spec = corev1.PersistentVolumeClaimSpec{
			AccessModes:      sliceOrDefault(tpl.AccessModes, defaultAccessModes),
			Resources:        pvcResources(crd, name, dataSources[i], existingSize, tpl.Resources),
			StorageClassName: ptr(tpl.StorageClassName),
			VolumeMode:       valOrDefault(tpl.VolumeMode, ptr(corev1.PersistentVolumeFilesystem)),
		}

		preserveMergeInto(pvc.Labels, tpl.Metadata.Labels)
		preserveMergeInto(pvc.Annotations, tpl.Metadata.Annotations)
		kube.NormalizeMetadata(&pvc.ObjectMeta)

		pvcs = append(pvcs, diff.Adapt(pvc, i))
		pvc.Spec.DataSource = dataSource
	}
	return pvcs
}

func pvcResources(
	crd *cosmosv1.CosmosFullNode,
	name string,
	dataSource *dataSource,
	existingSize resource.Quantity,
	tplResources corev1.ResourceRequirements,
) corev1.VolumeResourceRequirements {
	reqs := tplResources.DeepCopy()

	if dataSource != nil {
		reqs.Requests[corev1.ResourceStorage] = dataSource.size
		return toVolumeResources(*reqs)
	}

	if target, ok := pendingPVCResize(crd, name, existingSize); ok {
		if limit, set := reqs.Limits[corev1.ResourceStorage]; set && target.Cmp(limit) > 0 {
			target = limit
		}
		if target.Cmp(reqs.Requests[corev1.ResourceStorage]) > 0 {
			reqs.Requests[corev1.ResourceStorage] = target
		}
	}

	if existingSize.Cmp(reqs.Requests[corev1.ResourceStorage]) > 0 {
		reqs.Requests[corev1.ResourceStorage] = existingSize
	}

	return toVolumeResources(*reqs)
}

// Only accept a pending resize matching the configured next step for a bound
// claim. Stale status cannot authorize growth after policy or capacity changes.
func pendingPVCResize(crd *cosmosv1.CosmosFullNode, name string, current resource.Quantity) (resource.Quantity, bool) {
	heal := crd.Spec.SelfHeal
	if cosmosv1.ManagedFullNodeKind() == cosmosv1.TenantCosmosFullNodeKind ||
		heal == nil || heal.PVCAutoScale == nil || current.Sign() <= 0 {
		return resource.Quantity{}, false
	}
	pending := crd.Status.SelfHealing.PVCAutoScale[name]
	if pending == nil {
		return resource.Quantity{}, false
	}
	spec := heal.PVCAutoScale
	next, err := nextPVCCapacity(current, spec)
	if err != nil || next.Cmp(current) <= 0 || !next.Equal(pending.RequestedSize) {
		return resource.Quantity{}, false
	}
	padded := next.AsDec()
	padded.Mul(padded, inf.NewDec(snapshotGrowthFactor, 2))
	target := resource.NewDecimalQuantity(*padded, resource.DecimalSI)
	if max := spec.MaxSize; !max.IsZero() && target.Cmp(max) > 0 {
		return max.DeepCopy(), true
	}
	return *target, true
}

// toVolumeResources adapts the CRD's ResourceRequirements to the PVC-specific
// VolumeResourceRequirements that Kubernetes 1.31 requires on a PersistentVolumeClaimSpec.
//
// The CRD deliberately keeps ResourceRequirements so the user-facing API shape does not change.
// VolumeResourceRequirements simply drops the Claims field, which has no meaning for a volume.
func toVolumeResources(r corev1.ResourceRequirements) corev1.VolumeResourceRequirements {
	return corev1.VolumeResourceRequirements{
		Limits:   r.Limits,
		Requests: r.Requests,
	}
}
func pvcDisabled(crd *cosmosv1.CosmosFullNode, ordinal int32) bool {
	name := instanceName(crd, ordinal)
	disable := crd.Spec.InstanceOverrides[name].DisableStrategy
	return disable != nil && *disable == cosmosv1.DisableAll
}

func pvcName(crd *cosmosv1.CosmosFullNode, ordinal int32) string {
	name := fmt.Sprintf("pvc-%s-%d", appName(crd), ordinal)
	return kube.ToName(name)
}
