package simulation

import (
	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"

	"kwoi.dev/kwoi/internal/registry"
)

// Simulated volume provisioning (task 27): a Pending PersistentVolumeClaim is bound as if a
// provisioner had created a volume for it (no PersistentVolume object). The claim gets the
// fields and annotations the PV controller sets on binding.

const (
	annBindCompleted     = "pv.kubernetes.io/bind-completed"
	annBoundByController = "pv.kubernetes.io/bound-by-controller"
	annStorageProv       = "volume.kubernetes.io/storage-provisioner"
	annBetaStorageProv   = "volume.beta.kubernetes.io/storage-provisioner"
)

func (e *Engine) syncPVC(k key) error {
	cs := k.c.Store
	o, err := cs.Get(e.pvcs.ID, k.ns, k.name)
	if err != nil {
		return nil
	}
	obj, err := registry.DecodeStored(e.pvcs, o)
	if err != nil {
		return err
	}
	pvc := obj.(*corev1.PersistentVolumeClaim)
	if pvc.Status.Phase != corev1.ClaimPending || pvc.DeletionTimestamp != nil || pvc.Spec.VolumeName != "" {
		return nil
	}
	provisioner := ""
	if sc := pvc.Spec.StorageClassName; sc != nil && *sc != "" {
		if so, err := cs.Get(e.storageclasses.ID, "", *sc); err == nil {
			if sobj, err := registry.DecodeStored(e.storageclasses, so); err == nil {
				provisioner = sobj.(*storagev1.StorageClass).Provisioner
			}
		}
	}
	volume := "pvc-" + string(pvc.UID)
	// The PV controller binds the claim (spec, then status).
	_, err = e.reg.GuaranteedUpdate(cs, e.pvcs, k.ns, k.name, registry.WriteOptions{FieldManager: "kube-controller-manager", AllFields: true}, func(cur runtime.Object) (runtime.Object, error) {
		c := cur.(*corev1.PersistentVolumeClaim)
		if c.UID != pvc.UID || c.Spec.VolumeName != "" {
			return c, nil
		}
		if c.Annotations == nil {
			c.Annotations = map[string]string{}
		}
		c.Annotations[annBindCompleted] = "yes"
		c.Annotations[annBoundByController] = "yes"
		if provisioner != "" {
			c.Annotations[annStorageProv] = provisioner
			c.Annotations[annBetaStorageProv] = provisioner
		}
		c.Spec.VolumeName = volume
		c.Status.Phase = corev1.ClaimBound
		c.Status.AccessModes = c.Spec.AccessModes
		if q, ok := c.Spec.Resources.Requests[corev1.ResourceStorage]; ok {
			c.Status.Capacity = corev1.ResourceList{corev1.ResourceStorage: q}
		}
		return c, nil
	})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}
