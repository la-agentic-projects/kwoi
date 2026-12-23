# Real components next to the simulation

Evaluated in task 24 (ADRs 0018–0023). Everything here is opt-in; without it every simulated
cluster is fully simulated.

## Mixed fleets (ADR 0022)
Register real clusters and simulated clusters in the same Argo CD, Flux or Sveltos instance.
Nothing to configure in KWOI.

## Real kube-scheduler for selected pods (ADR 0019, task 28)
KWOI's scheduler binds only pods for `default-scheduler`. Give pods another `schedulerName` and
run kube-scheduler with a profile of that name against the simulated cluster; the simulated
kubelet takes over once the pod is bound. One scheduler per simulated cluster that needs it.

```bash
kwoi kubeconfig c1 > sched/kubeconfig
cat > sched/config.yaml <<'YAML'
apiVersion: kubescheduler.config.k8s.io/v1
kind: KubeSchedulerConfiguration
clientConnection: {kubeconfig: /etc/kwoi/kubeconfig}
leaderElection: {leaderElect: false}
profiles: [{schedulerName: real-scheduler}]
YAML
docker run -d --name c1-scheduler --network host -v $PWD/sched:/etc/kwoi:ro \
  registry.k8s.io/kube-scheduler:v1.37.0 kube-scheduler --config /etc/kwoi/config.yaml --secure-port 0
kubectl --kubeconfig sched/kubeconfig run p --image=nginx \
  --overrides='{"spec":{"schedulerName":"real-scheduler"}}'
```

`--network host` lets the container reach a KWOI listening on 127.0.0.1 (verified with
OrbStack on macOS; on Docker Desktop use a reachable address that is in KWOI's certificate).
Verified 2026-12-23: the scheduler's informers sync without errors, its pods are bound
(`Scheduled ... reported by real-scheduler`) and evaluated with the real plugins (resource
fit: `0/3 nodes are available: 3 Insufficient cpu`), pods for unknown schedulers stay Pending.
Simulated nodes report a fixed capacity (8 CPUs, 32Gi memory, 110 pods), against which the
real scheduler evaluates requests; nodes created by hand can carry any capacity.

## KWOK for selected nodes (ADR 0021, task 29)
Nodes created with the annotation `kwok.x-k8s.io/node` are left to the KWOK controller: KWOI
writes no node status, applies no lifecycle rules to them and runs no simulated kubelet for
pods bound to them (scheduling, DaemonSets, ReplicaSets and pod GC stay KWOI's, as they are
control-plane work). The annotation counts when the node is created; deleting the node ends
it. KWOK v0.8 needs stages:

```bash
B=https://raw.githubusercontent.com/kubernetes-sigs/kwok/v0.8.0/kustomize/stage
for f in node/fast/node-initialize node/heartbeat-with-lease/node-heartbeat-with-lease \
         pod/fast/pod-ready pod/fast/pod-complete pod/fast/pod-delete; do
  curl -sfL "$B/$f.yaml"; echo ---; done > kwok/stages.yaml
kwoi kubeconfig c1 > kwok/kubeconfig
docker run -d --name c1-kwok --network host -v $PWD/kwok:/etc/kwok:ro registry.k8s.io/kwok/kwok:v0.8.0 \
  --kubeconfig /etc/kwok/kubeconfig --config /etc/kwok/stages.yaml \
  --manage-nodes-with-annotation-selector=kwok.x-k8s.io/node=fake --node-lease-duration-seconds=40
kubectl --kubeconfig kwok/kubeconfig apply -f - <<'YAML'
apiVersion: v1
kind: Node
metadata: {name: kwok-node-0, annotations: {kwok.x-k8s.io/node: fake}, labels: {type: kwok}}
spec: {taints: [{key: kwok.x-k8s.io/node, value: fake, effect: NoSchedule}]}
YAML
```

Verified 2026-12-23: KWOK runs without errors, renews the node's Lease, sets the node Ready;
a Deployment pinned to the node (nodeSelector `type: kwok` plus the toleration) became 3/3
with pod IPs from KWOK's CIDR (`10.0.0.x`), while pods on simulated nodes kept KWOI's
(`10.244.x`). Without `--node-lease-duration-seconds` KWOK writes no Lease; the `fast` node
stage sets conditions only (no addresses or nodeInfo).
