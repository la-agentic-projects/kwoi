# README quick start, recorded with the installed kwoi (brew install --cask kwoi).
# Record from the repository root: vhs docs/demo/quickstart.tape
# Needs: kwoi, kubectl, port 6443 free. Runs in a throwaway HOME, so ~/.kwoi and
# ~/.kube are not touched.
Output docs/demo/quickstart.gif
Require kwoi
Require kubectl
Source docs/demo/common.tape
Set Height 600

Hide
Type "set +m; export HOME=$(mktemp -d) && cd $HOME && clear"
Enter
Sleep 500ms
Show

Type "# 1. Start the simulator" Enter
Type "kwoi serve > kwoi.log 2>&1 &" Enter
Sleep 1500ms
Type "# 2. Create a cluster and use it with kubectl" Enter
Type "kwoi create cluster demo" Enter
Sleep 1s
Type "kwoi kubeconfig demo > demo.kubeconfig && export KUBECONFIG=$PWD/demo.kubeconfig" Enter
Sleep 500ms
Type "kubectl get nodes" Enter
Sleep 2s
Type "kubectl create deployment hello --image=nginx --replicas=3" Enter
Sleep 3s
Type "kubectl get pods        # Running and Ready, without running a container" Enter
Sleep 4s
Type "clear" Enter
Type "# 3. Go big" Enter
Type "kwoi create clusters --replicas 1000" Enter
Sleep 2s
Type "kwoi get clusters | head -6" Enter
Sleep 4s
Type "kwoi delete clusters --all" Enter
Sleep 3s

Hide
Type "kill $!; wait" Enter
Sleep 1s
