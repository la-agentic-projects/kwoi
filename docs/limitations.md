# Limitations

KWOI is a test simulator, not a Kubernetes distribution:

- no RBAC (any valid token of a cluster, including ServiceAccount tokens, is admin)
- no admission webhooks; ValidatingAdmissionPolicies and MutatingAdmissionPolicies are stored
  but not evaluated
- custom resources are validated against their CRD schema, but `x-kubernetes-validations`
  (CEL) rules are not evaluated; no conversion webhooks, no `scale` subresource
- CronJobs never create Jobs; HorizontalPodAutoscaler, PodDisruptionBudget and Ingress are
  stored without status
- no container execution, logs and exec are not real
- Jobs complete (or fail, with `--pod-failure-rate` or the `pod-failure` scenario) after
  `--job-pod-duration`, so Argo CD hooks and Helm hook Jobs finish, but their commands do not run.
  Charts that rely on what a Job produces, e.g. certificates or Secrets, must be adapted.
  Example kube-prometheus-stack: turn off the admission-webhook certgen Job
  (`prometheusOperator.admissionWebhooks.enabled=false`, `patch.enabled=false`, `tls.enabled=false`);
  see [examples/argocd/stack/applicationsets.yaml](../examples/argocd/stack/applicationsets.yaml)
- Volumes are simulated: PersistentVolumeClaims are bound to PersistentVolumes created as if a
  provisioner had made them, and nothing is stored in them

See [compatibility.md](compatibility.md) for details.
