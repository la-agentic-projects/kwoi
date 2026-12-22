#!/usr/bin/env python3
"""Argo CD + podinfo capacity on KWOK clusters (one kube-apiserver + etcd + controller-manager +
scheduler + kwok controller per cluster, `kwokctl --runtime docker`), measured the same way as
KWOI's TestGitOpsStack: clusters are added in steps, a step passes when every podinfo
Application is Synced (sync operation Succeeded); peaks of the Argo CD application controller
(kubelet summary of the kind node), the sum of all KWOK containers (docker stats) and the
VM's minimum available memory and swap are recorded. Stops when the VM has less than
--min-free available or uses more than 1 GiB swap.

Needs the e2e environment (kind cluster kwoi-mgmt with Argo CD, scripts/e2e-argocd.sh setup)
and kwokctl. Argo CD reaches each KWOK API server through its published port on the kind
network gateway (TLS verification off, client certificate from kwokctl's kubeconfig).

usage: scripts/kwok-argocd-capacity.py [--steps 10,20,...] [--min-free-gib 4] [--keep]
"""
import argparse
import concurrent.futures as cf
import datetime as dt
import json
import os
import re
import subprocess
import sys
import time

CTX = "kind-kwoi-mgmt"
NODE = "kwoi-mgmt-control-plane"
NS = "argocd"
PREFIX = "kcap"
LABEL = "kwoi.dev/stack"
ROOT = os.path.join(os.path.dirname(os.path.abspath(__file__)), "..")


def sh(*args, check=True, inp=None):
    r = subprocess.run(args, capture_output=True, text=True, input=inp)
    if check and r.returncode != 0:
        raise RuntimeError(f"{' '.join(args)}: {r.stderr.strip()}")
    return r.stdout


def kubectl(*args, **kw):
    return sh("kubectl", "--context", CTX, *args, **kw)


def gateway():
    out = sh("docker", "network", "inspect", "kind", "-f", "{{range .IPAM.Config}}{{.Gateway}} {{end}}").split()
    return next(ip for ip in out if re.match(r"^\d+\.\d+\.\d+\.\d+$", ip))


def create_cluster(name, gw):
    # explicit port: kwokctl picks a random free port, which races when clusters are created in parallel
    port = 33000 + int(name.rsplit("-", 1)[1])
    sh("kwokctl", "create", "cluster", "--name", name, "--runtime", "docker", "--wait", "5m", "--kube-apiserver-port", str(port))
    sh("kwokctl", "scale", "node", "--name", name, "--replicas", "1")
    kc = sh("kwokctl", "get", "kubeconfig", "--name", name)
    get = lambda k: re.search(rf"{k}: (\S+)", kc).group(1)
    cfg = {"tlsClientConfig": {"insecure": True, "certData": get("client-certificate-data"), "keyData": get("client-key-data")}}
    secret = {"apiVersion": "v1", "kind": "Secret",
              "metadata": {"name": name, "namespace": NS, "labels": {"argocd.argoproj.io/secret-type": "cluster", LABEL: "true"}},
              "stringData": {"name": name, "server": f"https://{gw}:{port}", "config": json.dumps(cfg)}}
    kubectl("apply", "-f", "-", inp=json.dumps(secret))


def summary():
    return json.loads(kubectl("get", "--raw", f"/api/v1/nodes/{NODE}/proxy/stats/summary"))


def vm_memory():
    """MemAvailable and used swap of the whole container VM (the kind node shows the VM's
    /proc/meminfo). The kubelet's node summary only covers the kind container, not the KWOK
    containers next to it."""
    m = {}
    for line in sh("docker", "exec", NODE, "cat", "/proc/meminfo").splitlines():
        k, v = line.split(":", 1)
        m[k] = int(v.split()[0]) / 1024
    return m["MemAvailable"], m["SwapTotal"] - m["SwapFree"]


def sample(peaks):
    s = summary()
    avail, swap = vm_memory()
    peaks["vmAvailableMinMiB"] = min(peaks.get("vmAvailableMinMiB", 1e12), avail)
    peaks["vmSwapUsedMaxMiB"] = max(peaks.get("vmSwapUsedMaxMiB", 0), swap)
    if swap > 1024:  # swapping distorts every measurement; treat like a full VM
        avail = min(avail, 0)
    ctrl = 0.0
    for p in s["pods"]:
        if p["podRef"]["namespace"] == NS and p["podRef"]["name"].startswith("argocd-application-controller"):
            ctrl += sum(c["memory"].get("workingSetBytes", 0) for c in p["containers"]) / 2**20
        if p["podRef"]["namespace"] == NS:
            for c in p["containers"]:
                cpu = c.get("cpu", {}).get("usageNanoCores", 0) / 1e9
                if p["podRef"]["name"].startswith("argocd-application-controller"):
                    peaks["controllerPeakCores"] = max(peaks.get("controllerPeakCores", 0), cpu)
    peaks["controllerPeakMiB"] = max(peaks.get("controllerPeakMiB", 0), ctrl)
    kw = 0.0
    out = sh("docker", "stats", "--no-stream", "--format", "{{.Name}} {{.MemUsage}}", check=False)
    for line in out.splitlines():
        if not line.startswith(f"kwok-{PREFIX}-"):
            continue
        used = line.split()[1]
        num, unit = re.match(r"([\d.]+)(\w+)", used).groups()
        kw += float(num) * {"B": 1 / 2**20, "KiB": 1 / 1024, "kB": 1 / 1024, "MiB": 1, "MB": 1, "GiB": 1024, "GB": 1024}[unit]
    peaks["kwokPeakMiB"] = max(peaks.get("kwokPeakMiB", 0), kw)
    return avail


def app_status():
    apps = json.loads(kubectl("-n", NS, "get", "applications", "-l", f"{LABEL}=true", "-o", "json"))["items"]
    synced = sum(1 for a in apps if a.get("status", {}).get("sync", {}).get("status") == "Synced"
                 and a.get("status", {}).get("operationState", {}).get("phase") == "Succeeded")
    healthy = sum(1 for a in apps if a.get("status", {}).get("health", {}).get("status") == "Healthy")
    return len(apps), synced, healthy


def cleanup():
    for n in ("stack-podinfo", "stack-kps", "stack-eso", "stack-cert-manager"):
        kubectl("-n", NS, "delete", "applicationset", n, "--ignore-not-found", check=False)
    names = kubectl("-n", NS, "get", "applications", "-l", f"{LABEL}=true", "-o", "name", check=False).split()
    for n in names:
        kubectl("-n", NS, "patch", n, "--type", "merge", "-p", '{"metadata":{"finalizers":null}}', check=False)
    kubectl("-n", NS, "delete", "applications", "-l", f"{LABEL}=true", "--wait=false", check=False)
    kubectl("-n", NS, "delete", "secret", "-l", f"{LABEL}=true", check=False)
    clusters = [c for c in sh("kwokctl", "get", "clusters", check=False).split() if c.startswith(PREFIX + "-")]
    with cf.ThreadPoolExecutor(8) as ex:
        list(ex.map(lambda c: sh("kwokctl", "delete", "cluster", "--name", c, check=False), clusters))


def main():
    ap = argparse.ArgumentParser()
    ap.add_argument("--steps", default=",".join(str(i) for i in range(10, 210, 10)))
    ap.add_argument("--min-free-gib", type=float, default=4)
    ap.add_argument("--step-timeout", type=int, default=1200)
    ap.add_argument("--settle", type=int, default=120)
    ap.add_argument("--keep", action="store_true")
    a = ap.parse_args()
    steps = [int(s) for s in a.steps.split(",")]
    min_free = a.min_free_gib * 1024
    cleanup()
    kubectl("apply", "-f", os.path.join(ROOT, "examples", "argocd", "stack", "applicationsets.yaml"))
    for n in ("stack-kps", "stack-eso", "stack-cert-manager"):
        kubectl("-n", NS, "delete", "applicationset", n)
    gw = gateway()
    run = {"tool": "argocd", "spokes": "kwok", "kwokctl": sh("kwokctl", "--version").strip(),
           "kubernetes": "v1.36.1 (kwokctl default images)", "apps": ["podinfo"],
           "argocd": kubectl("-n", NS, "get", "sts", "argocd-application-controller", "-o",
                             "jsonpath={.spec.template.spec.containers[0].image}"),
           "started": dt.datetime.now(dt.timezone.utc).strftime("%Y-%m-%dT%H:%M:%SZ"), "steps": []}
    out = os.path.join(ROOT, "docs", "benchmarks", "results",
                       dt.datetime.now(dt.timezone.utc).strftime("%Y%m%dT%H%M%SZ") + "-kwok-argocd-podinfo-max.json")
    prev = 0
    try:
        for n in steps:
            st = {"clusters": n, "applications": n, "success": False}
            run["steps"].append(st)
            peaks = {}
            t0 = time.time()
            stop = ""
            names = [f"{PREFIX}-{i:04d}" for i in range(prev, n)]
            with cf.ThreadPoolExecutor(4) as ex:
                futs = {ex.submit(create_cluster, c, gw): c for c in names}
                for f in cf.as_completed(futs):
                    f.result()
                    if sample(peaks) < min_free:
                        stop = f"emergency stop while creating clusters: VM available {peaks['vmAvailableMinMiB']:.0f} MiB"
                        for g in futs:
                            g.cancel()
                        break
            st["createSeconds"] = round(time.time() - t0)
            prev = n
            t1 = time.time()
            while not stop:
                time.sleep(15)
                avail = sample(peaks)
                total, synced, healthy = app_status()
                st.update(synced=synced, healthy=healthy)
                if avail < min_free:
                    stop = f"emergency stop: VM available {avail:.0f} MiB"
                elif synced >= n:
                    st["allSyncedSeconds"] = round(time.time() - t1)
                    break
                elif time.time() - t1 > a.step_timeout:
                    stop = f"timeout: {synced}/{n} synced after {a.step_timeout}s"
                print(f"  {n} clusters: {synced}/{n} synced, controller {peaks['controllerPeakMiB']:.0f} MiB, "
                      f"kwok {peaks['kwokPeakMiB']:.0f} MiB, VM available {avail:.0f} MiB", flush=True)
            end = time.time() + (0 if stop else a.settle)
            while time.time() < end and not stop:
                time.sleep(15)
                if sample(peaks) < min_free:
                    stop = f"emergency stop during settle: VM available {peaks['vmAvailableMinMiB']:.0f} MiB"
            _, st["synced"], st["healthy"] = app_status()
            st.update({k: round(v, 2) for k, v in peaks.items()})
            st["success"], st["stopReason"] = not stop, stop
            print(f"step {n} clusters: synced {st.get('synced')}/{n}, healthy {st.get('healthy')}, created in {st['createSeconds']}s, "
                  f"synced in {st.get('allSyncedSeconds')}s; controller peak {peaks.get('controllerPeakMiB', 0):.0f} MiB / "
                  f"{peaks.get('controllerPeakCores', 0):.2f} cores; KWOK containers {peaks.get('kwokPeakMiB', 0):.0f} MiB; "
                  f"VM available min {peaks.get('vmAvailableMinMiB', 0):.0f} MiB {stop}", flush=True)
            if stop:
                run["stopReason"] = f"at {n} clusters: {stop}"
                break
    finally:
        json.dump(run, open(out, "w"), indent=2)
        print(f"result written to {out}")
        if not a.keep:
            cleanup()


if __name__ == "__main__":
    sys.exit(main())
