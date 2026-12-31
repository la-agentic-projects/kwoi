package simulation

import (
	"fmt"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"

	"kwoi.dev/kwoi/internal/registry"
)

// Simulated volume provisioning (task 27): a Pending PersistentVolumeClaim is bound as if a
// provisioner had created a volume for it. The claim gets the fields and annotations the PV
// controller sets on binding. With Config.PersistentVolumes, a PersistentVolume pvc-<uid> is
// created first, like a dynamic provisioner does (CSI source, nothing is stored), and is
// reclaimed when the claim is deleted: deleted (reclaim policy Delete) or Released (Retain).

const (
	annBindCompleted     = "pv.kubernetes.io/bind-completed"
	annBoundByController = "pv.kubernetes.io/bound-by-controller"
	annStorageProv       = "volume.kubernetes.io/storage-provisioner"
	annBetaStorageProv   = "volume.beta.kubernetes.io/storage-provisioner"
	annProvisionedBy     = "pv.kubernetes.io/provisioned-by"
	pvProtection         = "kubernetes.io/pv-protection"
	// simulatedDriver is the CSI driver of volumes for claims without a known provisioner.
	simulatedDriver = "kwoi.dev/simulated"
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
	reclaim := corev1.PersistentVolumeReclaimDelete
	if sc := pvc.Spec.StorageClassName; sc != nil && *sc != "" {
		if so, err := cs.Get(e.storageclasses.ID, "", *sc); err == nil {
			if sobj, err := registry.DecodeStored(e.storageclasses, so); err == nil {
				class := sobj.(*storagev1.StorageClass)
				provisioner = class.Provisioner
				if class.ReclaimPolicy != nil {
					reclaim = *class.ReclaimPolicy
				}
			}
		}
	}
	volume := "pvc-" + string(pvc.UID)
	if e.cfg.PersistentVolumes {
		if err := e.provisionVolume(k, pvc, fmt.Sprint(o.RV), volume, provisioner, reclaim); err != nil {
			return err
		}
	}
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

// provisionVolume creates the PersistentVolume of a claim, bound to it, as a dynamic
// provisioner and the PV controller would (kind's local-path provisioner for reference).
func (e *Engine) provisionVolume(k key, pvc *corev1.PersistentVolumeClaim, claimRV, name, provisioner string, reclaim corev1.PersistentVolumeReclaimPolicy) error {
	driver := provisioner
	if driver == "" {
		driver = simulatedDriver
	}
	mode := corev1.PersistentVolumeFilesystem
	if pvc.Spec.VolumeMode != nil {
		mode = *pvc.Spec.VolumeMode
	}
	pv := &corev1.PersistentVolume{
		ObjectMeta: metav1.ObjectMeta{Name: name, Finalizers: []string{pvProtection}},
		Spec: corev1.PersistentVolumeSpec{
			AccessModes:                   pvc.Spec.AccessModes,
			PersistentVolumeReclaimPolicy: reclaim,
			VolumeMode:                    &mode,
			PersistentVolumeSource:        corev1.PersistentVolumeSource{CSI: &corev1.CSIPersistentVolumeSource{Driver: driver, VolumeHandle: name}},
			ClaimRef: &corev1.ObjectReference{Kind: "PersistentVolumeClaim", APIVersion: "v1", Namespace: pvc.Namespace, Name: pvc.Name,
				UID: pvc.UID, ResourceVersion: claimRV},
		},
		Status: corev1.PersistentVolumeStatus{Phase: corev1.VolumeBound, LastPhaseTransitionTime: ptrTime(metav1.NewTime(e.reg.Now().Truncate(1e9)))},
	}
	if provisioner != "" {
		pv.Annotations = map[string]string{annProvisionedBy: provisioner}
	}
	if pvc.Spec.StorageClassName != nil {
		pv.Spec.StorageClassName = *pvc.Spec.StorageClassName
	}
	if q, ok := pvc.Spec.Resources.Requests[corev1.ResourceStorage]; ok {
		pv.Spec.Capacity = corev1.ResourceList{corev1.ResourceStorage: q}
	}
	_, err := e.reg.Create(k.c.Store, e.pvs, pv, registry.WriteOptions{FieldManager: "kube-controller-manager"})
	if apierrors.IsAlreadyExists(err) {
		return nil // a retry after the claim update conflicted
	}
	return err
}

func ptrTime(t metav1.Time) *metav1.Time { return &t }

// syncPV reclaims a bound volume whose claim is gone (the PV controller and the provisioner:
// reclaim policy Delete deletes a provisioned volume, otherwise it is Released) and removes
// the pv-protection finalizer of a deleted volume that is no longer bound
// (kube-controller-manager's pv-protection controller).
func (e *Engine) syncPV(k key) error {
	cs := k.c.Store
	o, err := cs.Get(e.pvs.ID, "", k.name)
	if err != nil {
		return nil
	}
	obj, err := registry.DecodeStored(e.pvs, o)
	if err != nil {
		return err
	}
	pv := obj.(*corev1.PersistentVolume)
	claimGone := false
	if ref := pv.Spec.ClaimRef; ref != nil && ref.UID != "" {
		claimGone = true
		if co, err := cs.Get(e.pvcs.ID, ref.Namespace, ref.Name); err == nil && co.UID == ref.UID {
			claimGone = false
		}
	}
	if claimGone && pv.Status.Phase == corev1.VolumeBound {
		provisioned := pv.Annotations[annProvisionedBy] != "" || pv.Spec.CSI != nil && pv.Spec.CSI.Driver == simulatedDriver
		if pv.Spec.PersistentVolumeReclaimPolicy == corev1.PersistentVolumeReclaimDelete && provisioned {
			if pv.DeletionTimestamp == nil {
				if _, _, err := e.reg.Delete(cs, e.pvs, "", pv.Name, registry.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
					return err
				}
			}
		} else {
			_, err := e.reg.GuaranteedUpdate(cs, e.pvs, "", pv.Name, registry.WriteOptions{FieldManager: "kube-controller-manager", Subresource: "status"}, func(cur runtime.Object) (runtime.Object, error) {
				c := cur.(*corev1.PersistentVolume)
				c.Status.Phase = corev1.VolumeReleased
				c.Status.LastPhaseTransitionTime = ptrTime(metav1.NewTime(e.reg.Now().Truncate(1e9)))
				return c, nil
			})
			if err != nil && !apierrors.IsNotFound(err) {
				return err
			}
			return nil // the status update triggers another sync
		}
	}
	if pv.DeletionTimestamp != nil && (claimGone || pv.Status.Phase != corev1.VolumeBound) {
		_, err := e.reg.GuaranteedUpdate(cs, e.pvs, "", pv.Name, registry.WriteOptions{FieldManager: "kube-controller-manager"}, func(cur runtime.Object) (runtime.Object, error) {
			c := cur.(*corev1.PersistentVolume)
			var fs []string
			for _, f := range c.Finalizers {
				if f != pvProtection {
					fs = append(fs, f)
				}
			}
			c.Finalizers = fs
			return c, nil
		})
		if apierrors.IsNotFound(err) {
			return nil
		}
		return err
	}
	return nil
}
