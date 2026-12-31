# GitOps sneak peek: simulated clusters registered in a real Argo CD.
# Record from the repository root after `scripts/e2e.sh setup`:
#   vhs docs/demo/gitops.tape
# Uses its own copy of the kind kubeconfig, so the current kubectl context is not changed.
# Removes the Applications, cluster Secrets and clusters it created at the end.
Output docs/demo/gitops.gif
Require kwoi
Require kubectl
Require kind
Set Height 680
Source docs/demo/common.tape

Hide
Type "set +m; export REPO=http://git-server.kwoi-e2e.svc:8080/cgi-bin/git/repo KWOI_DATA_DIR=$PWD/.e2e/data KUBECONFIG=$(mktemp) && kind get kubeconfig --name kwoi-mgmt > $KUBECONFIG && cd $(mktemp -d) && clear"
Enter
Sleep 2s
Show

Type "# Argo CD runs in kind, KWOI next to it. Create three clusters ..." Enter
Type "kwoi create clusters --replicas 3" Enter
Sleep 1500ms
Type "# ... register them in Argo CD ..." Enter
Type "kwoi argocd clusters | kubectl apply -f -" Enter
Sleep 2s
Type "# ... and deploy an app to each one" Enter
Type "kwoi argocd apps --apps-per-cluster 1 --repo $REPO | kubectl apply -f -" Enter
Sleep 2s
Type "kubectl -n argocd wait applications --all --for=jsonpath='{.status.health.status}'=Healthy" Enter
Wait+Screen@3m /(condition met[\s\S]*){3}/
Sleep 1s
Type "clear" Enter
Type "kubectl -n argocd get applications" Enter
Sleep 3s
Type "# The app runs in the simulated cluster (reached through the setup's port-forward)" Enter
Type "kwoi kubeconfig cluster-00000 --server-url https://127.0.0.1:16444 > c0.kubeconfig" Enter
Sleep 500ms
Type "kubectl --kubeconfig c0.kubeconfig -n app-0 get deployments,pods" Enter
Sleep 5s

Hide
Type "for c in cluster-00000 cluster-00001 cluster-00002; do kubectl -n argocd delete application $c-app-0; kubectl -n argocd delete secret kwoi-$c; kwoi delete cluster $c; done" Enter
Sleep 15s
