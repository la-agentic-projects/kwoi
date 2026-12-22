#!/usr/bin/env python3
"""Split `sveltosctl register cluster --pullmode` output for a KWOI-simulated cluster.

Simulated clusters run no containers, so the real sveltos-applier runs in the management
cluster and reaches the simulated cluster through --kubeconfig (hybrid pull mode, task 13):

  <out>/sim.yaml     registration objects for the simulated cluster (Namespace, RBAC, Secret
                     with the management-cluster kubeconfig, rewritten to the in-cluster URL);
                     the applier Deployment is left out
  <out>/applier.yaml the applier Deployment for namespace kwoi-pull of the management cluster,
                     with --kubeconfig pointing at Secret <cluster>-sim-kubeconfig

usage: sveltos-pullmode.py <registration.yaml> <cluster> <out-dir>
"""
import base64
import re
import sys

MGMT_URL = "https://kubernetes.default.svc:443"


def main():
    reg, cluster, out = sys.argv[1:4]
    docs = [d for d in open(reg).read().split("\n---") if d.strip()]
    sim, dep = [], None
    for d in docs:
        if re.search(r"^kind: Deployment", d, re.M):
            dep = d
            continue
        if re.search(r"^kind: Secret", d, re.M):
            m = re.search(r"(kubeconfig: )(\S+)", d)
            kc = base64.b64decode(m.group(2)).decode()
            kc = re.sub(r"server: \S+", "server: " + MGMT_URL, kc)
            d = d.replace(m.group(2), base64.b64encode(kc.encode()).decode())
        sim.append(d.strip("\n"))
    if dep is None:
        sys.exit("no applier Deployment in " + reg)

    dep = dep.strip("\n")
    dep = re.sub(r"^(\s*)name: sveltos-applier-manager$", r"\1name: sveltos-applier-" + cluster, dep, count=1, flags=re.M)
    dep = dep.replace("namespace: projectsveltos", "namespace: kwoi-pull")
    # Each applier needs its own selector when several run in one namespace.
    dep = re.sub(r"^(\s*)app.kubernetes.io/name: sveltos-applier$", r"\1app.kubernetes.io/name: sveltos-applier\n\1kwoi.dev/cluster: " + cluster, dep, flags=re.M)
    dep = re.sub(r"serviceAccountName: \S+", "serviceAccountName: default\n      automountServiceAccountToken: false", dep)
    # The applier image pinned by sveltosctl v1.19.0 does not know --watch-namespaces (empty here).
    dep = re.sub(r"\n\s*- --watch-namespaces=\s*(?=\n)", "", dep)
    dep = dep.replace("- --cluster-type=sveltos", "- --cluster-type=sveltos\n        - --kubeconfig=/etc/kwoi/kubeconfig")
    # NAMESPACE is where the applier finds its Secret in the (simulated) managed cluster.
    dep = re.sub(r"- name: NAMESPACE\n(\s*)valueFrom:\n\s*fieldRef:\n\s*fieldPath: metadata.namespace",
                 r"- name: NAMESPACE\n\1value: projectsveltos", dep)
    dep = dep.replace("        name: controller\n",
                      "        name: controller\n        volumeMounts:\n        - name: sim-kubeconfig\n"
                      "          mountPath: /etc/kwoi\n          readOnly: true\n", 1)
    dep = dep.replace("\n      containers:", "\n      volumes:\n      - name: sim-kubeconfig\n        secret:\n"
                      "          secretName: " + cluster + "-sim-kubeconfig\n      containers:", 1)
    for needle in ("--kubeconfig=/etc/kwoi/kubeconfig", "value: projectsveltos", "secretName: " + cluster + "-sim-kubeconfig",
                   "mountPath: /etc/kwoi", "automountServiceAccountToken: false"):
        if needle not in dep:
            sys.exit("applier Deployment layout changed, missing: " + needle)

    open(out + "/sim.yaml", "w").write("\n---\n".join(sim) + "\n")
    open(out + "/applier.yaml", "w").write(dep + "\n")


if __name__ == "__main__":
    main()
