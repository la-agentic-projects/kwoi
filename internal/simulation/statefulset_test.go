package simulation

import (
	"encoding/json"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
)

// The template of a StatefulSet created on kind v1.37; kube-controller-manager named its
// ControllerRevision db-5595d6fd5.
const kindStatefulSetTemplate = `{"metadata": {"labels": {"app": "db"}}, "spec": {"containers": [{"image": "nginx:latest", "imagePullPolicy": "IfNotPresent", "name": "c", "resources": {}, "terminationMessagePath": "/dev/termination-log", "terminationMessagePolicy": "File"}], "dnsPolicy": "ClusterFirst", "restartPolicy": "Always", "schedulerName": "default-scheduler", "securityContext": {}, "terminationGracePeriodSeconds": 30}}`

func TestStatefulSetRevisionHashMatchesControllerManager(t *testing.T) {
	var tmpl corev1.PodTemplateSpec
	if err := json.Unmarshal([]byte(kindStatefulSetTemplate), &tmpl); err != nil {
		t.Fatal(err)
	}
	data, err := dsRevisionData(&appsv1.DaemonSet{Spec: appsv1.DaemonSetSpec{Template: tmpl}})
	if err != nil {
		t.Fatal(err)
	}
	if h := hashControllerRevision(data, 0); h != "5595d6fd5" {
		t.Fatalf("hash %s, kube-controller-manager: 5595d6fd5", h)
	}
	if hashControllerRevision(data, 1) == "5595d6fd5" {
		t.Fatal("collision count must change the hash")
	}
	// The stored data decodes back to the template.
	got, err := revisionTemplate(&appsv1.ControllerRevision{Data: rawExt(data)})
	if err != nil || got.Spec.Containers[0].Image != "nginx:latest" || got.Labels["app"] != "db" {
		t.Fatalf("decoded template: %v %+v", err, got)
	}
	if !strings.Contains(string(data), `"$patch":"replace"`) {
		t.Fatalf("revision data %s", data)
	}
}

func TestStatefulSetOrdinal(t *testing.T) {
	for name, want := range map[string]int{"db-0": 0, "db-12": 12, "db-01": -1, "db-x": -1, "db": -1, "dbx-1": -1, "db--1": -1, "db-1-2": -1} {
		if got := stsOrdinal("db", name); got != want {
			t.Errorf("stsOrdinal(db, %s) = %d, want %d", name, got, want)
		}
	}
	if got := stsOrdinal("db-1", "db-1-2"); got != 2 {
		t.Errorf("nested name: %d", got)
	}
}

func rawExt(b []byte) runtime.RawExtension { return runtime.RawExtension{Raw: b} }
