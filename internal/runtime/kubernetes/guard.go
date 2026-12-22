package kubernetes

import (
	"fmt"

	"github.com/ungarscool1/goblins/internal/core"
)

const (
	defaultGuardImage = "alpine:3.22"
	guardName         = "network-guard"
	guardAttempts     = 120
)

// isolationScript waits until the API server, which every pod can otherwise reach, is not
// reachable.
var isolationScript = fmt.Sprintf(`i=0
while nc -z -w 1 "$KUBERNETES_SERVICE_HOST" "$KUBERNETES_SERVICE_PORT" 2>/dev/null; do
  i=$((i+1))
  if [ "$i" -ge %d ]; then echo "network isolation is not in force"; exit 1; fi
  sleep 0.5
done`, guardAttempts)

// modelGuardScript wants three passes in a row, within a minute, where the gateway's port
// answers, its canary port does not and the API server does not. The first proves that the
// network is up, so that the others are refused rather than not ready, and that nc works.
const modelGuardScript = `: "${KUBERNETES_SERVICE_HOST:?}" "${KUBERNETES_SERVICE_PORT:?}"
answers() { nc -z -w 1 "$1" "$2" 2>/dev/null; }
end=$(($(date +%s) + 60))
passes=0
why="it did not hold for three checks in a row"
while [ "$(date +%s)" -lt "$end" ]; do
  if ! answers "$GATEWAY" "$GATEWAY_PORT"; then
    passes=0; why="the model gateway does not answer"
  elif answers "$GATEWAY" "$CANARY_PORT"; then
    passes=0; why="the canary port of the gateway answers"
  elif answers "$KUBERNETES_SERVICE_HOST" "$KUBERNETES_SERVICE_PORT"; then
    passes=0; why="the API server answers"
  else
    passes=$((passes+1))
    if [ "$passes" -ge 3 ]; then exit 0; fi
  fi
  sleep 0.5
done
echo "the model network policy is not in force: $why"
exit 1`

// guard holds a pod until its network policy is in force. Some policy controllers, such as
// kube-router in k3s, program a new pod's rules a moment after it starts, in which its main
// container could reach out. The guard runs first, in the pod's network, and fails the pod if
// the policy never applies.
func (r *Runtime) guard(script string, res *resources) containerSpec {
	f := false
	return containerSpec{Name: guardName, Image: r.o.GuardImage,
		Command: []string{"sh", "-c", script}, ImagePullPolicy: r.o.PullPolicy,
		Resources: res, TerminationMessagePolicy: "FallbackToLogsOnError",
		SecurityContext: containerSecurity{AllowPrivilegeEscalation: &f, Privileged: &f,
			ReadOnlyRoot: true, Capabilities: dropAll}}
}

// guardFailure is the error of a pod whose main container never started because of its guard.
func guardFailure(p pod) error {
	for _, cs := range p.Status.InitContainerStatuses {
		if t := cs.State.Terminated; cs.Name == guardName && t != nil && t.ExitCode != 0 {
			return core.Errorf(core.KindUnsupported, "kubernetes.guard",
				"the workload was not started, as its network guard failed: %s", t.Message)
		}
	}
	return nil
}
