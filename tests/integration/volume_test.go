package integration

import (
	"context"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	storagev1 "k8s.io/api/storage/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/utils/ptr"
)

func claim(name string, class *string) *corev1.PersistentVolumeClaim {
	return &corev1.PersistentVolumeClaim{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
		Spec: corev1.PersistentVolumeClaimSpec{AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce}, StorageClassName: class,
			Resources: corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("2Gi")}}}}
}

// boundVolume creates a claim, waits until it is bound and returns its PersistentVolume.
func boundVolume(t *testing.T, cs *kubernetes.Clientset, pvc *corev1.PersistentVolumeClaim) (*corev1.PersistentVolumeClaim, *corev1.PersistentVolume) {
	t.Helper()
	ctx := context.Background()
	if _, err := cs.CoreV1().PersistentVolumeClaims("default").Create(ctx, pvc, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	var cur *corev1.PersistentVolumeClaim
	eventually(t, 5*time.Second, "claim bound", func() (bool, error) {
		var err error
		cur, err = cs.CoreV1().PersistentVolumeClaims("default").Get(ctx, pvc.Name, metav1.GetOptions{})
		return err == nil && cur.Status.Phase == corev1.ClaimBound, err
	})
	pv, err := cs.CoreV1().PersistentVolumes().Get(ctx, cur.Spec.VolumeName, metav1.GetOptions{})
	if err != nil {
		t.Fatalf("volume of a bound claim: %v", err)
	}
	return cur, pv
}

func TestPersistentVolumeProvisioningAndReclaim(t *testing.T) {
	_, rc := newCluster(t, 1)
	cs, _ := clients(t, rc)
	ctx := context.Background()

	// A StorageClass with reclaim policy Retain: the volume is Released when its claim goes.
	retain := corev1.PersistentVolumeReclaimRetain
	if _, err := cs.StorageV1().StorageClasses().Create(ctx, &storagev1.StorageClass{ObjectMeta: metav1.ObjectMeta{Name: "fast"},
		Provisioner: "csi.example.com", ReclaimPolicy: &retain}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	pvc, pv := boundVolume(t, cs, claim("data", ptr.To("fast")))
	ref := pv.Spec.ClaimRef
	if pv.Name != "pvc-"+string(pvc.UID) || ref == nil || ref.Name != "data" || ref.Namespace != "default" || ref.UID != pvc.UID || ref.Kind != "PersistentVolumeClaim" ||
		pv.Status.Phase != corev1.VolumeBound || pv.Spec.StorageClassName != "fast" || pv.Spec.PersistentVolumeReclaimPolicy != retain ||
		pv.Spec.Capacity.Storage().String() != "2Gi" || len(pv.Spec.AccessModes) != 1 || *pv.Spec.VolumeMode != corev1.PersistentVolumeFilesystem ||
		pv.Spec.CSI == nil || pv.Spec.CSI.Driver != "csi.example.com" || pv.Annotations["pv.kubernetes.io/provisioned-by"] != "csi.example.com" ||
		len(pv.Finalizers) != 1 || pv.Finalizers[0] != "kubernetes.io/pv-protection" {
		t.Fatalf("provisioned volume: %+v", pv)
	}
	if err := cs.CoreV1().PersistentVolumeClaims("default").Delete(ctx, "data", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "retained volume Released", func() (bool, error) {
		cur, err := cs.CoreV1().PersistentVolumes().Get(ctx, pv.Name, metav1.GetOptions{})
		return err == nil && cur.Status.Phase == corev1.VolumeReleased && cur.Spec.ClaimRef != nil, err
	})
	// A Released volume is not bound: deleting it is not blocked by pv-protection.
	if err := cs.CoreV1().PersistentVolumes().Delete(ctx, pv.Name, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "released volume deleted", func() (bool, error) {
		_, err := cs.CoreV1().PersistentVolumes().Get(ctx, pv.Name, metav1.GetOptions{})
		return apierrors.IsNotFound(err), err
	})

	// Without a StorageClass: simulated driver, reclaim policy Delete.
	_, pv = boundVolume(t, cs, claim("scratch", nil))
	if pv.Spec.CSI == nil || pv.Spec.CSI.Driver != "kwoi.dev/simulated" || pv.Spec.PersistentVolumeReclaimPolicy != corev1.PersistentVolumeReclaimDelete || pv.Annotations != nil {
		t.Fatalf("volume without class: %+v", pv)
	}
	// Deleting a bound volume waits for its claim (pv-protection).
	if err := cs.CoreV1().PersistentVolumes().Delete(ctx, pv.Name, metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	time.Sleep(200 * time.Millisecond)
	cur, err := cs.CoreV1().PersistentVolumes().Get(ctx, pv.Name, metav1.GetOptions{})
	if err != nil || cur.DeletionTimestamp == nil || cur.Status.Phase != corev1.VolumeBound {
		t.Fatalf("bound volume must stay while its claim exists: %v %+v", err, cur)
	}
	if err := cs.CoreV1().PersistentVolumeClaims("default").Delete(ctx, "scratch", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "volume deleted with its claim", func() (bool, error) {
		_, err := cs.CoreV1().PersistentVolumes().Get(ctx, pv.Name, metav1.GetOptions{})
		return apierrors.IsNotFound(err), err
	})

	// Claims of a deleted namespace release their volumes too.
	if _, err := cs.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "team"}}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	c := claim("logs", nil)
	c.Namespace = "team"
	if _, err := cs.CoreV1().PersistentVolumeClaims("team").Create(ctx, c, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 5*time.Second, "volume for claim in team", func() (bool, error) {
		l, err := cs.CoreV1().PersistentVolumes().List(ctx, metav1.ListOptions{})
		return err == nil && len(l.Items) == 1, err
	})
	if err := cs.CoreV1().Namespaces().Delete(ctx, "team", metav1.DeleteOptions{}); err != nil {
		t.Fatal(err)
	}
	eventually(t, 10*time.Second, "volumes of a deleted namespace deleted", func() (bool, error) {
		l, err := cs.CoreV1().PersistentVolumes().List(ctx, metav1.ListOptions{})
		return err == nil && len(l.Items) == 0, err
	})
}
