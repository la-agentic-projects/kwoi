# Flux CD with simulated clusters

Flux runs in a real management cluster and manages KWOI-simulated clusters remotely through
`spec.kubeConfig.secretRef`. No Flux controllers run inside the simulated clusters.
Validated by `tests/e2e/flux_test.go` and `tests/e2e/flux_scale_test.go`, see
[docs/flux.md](../../docs/flux.md).

1. Store a simulated cluster's kubeconfig as Secret (key `value`) in `flux-system`:

   ```bash
   kwoi kubeconfig cluster-00001 > cluster-00001.kubeconfig
   kubectl -n flux-system create secret generic cluster-00001-kubeconfig \
     --from-file=value=cluster-00001.kubeconfig
   ```

   The kubeconfig's server URL must be reachable from the Flux pods (in-cluster KWOI:
   `https://kwoi.kwoi-system.svc:6443/clusters/<name>`, see `deploy/kwoi.yaml`).
2. Apply `gitrepository.yaml`, then `kustomization.yaml` and/or `helmrelease.yaml`.

Flux does not create target namespaces for Kustomizations; the example repository's
`flux/app-N` overlays add the Namespace (see `examples/argocd/repo/flux/`).
