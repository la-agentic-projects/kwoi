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
