#!/bin/sh
# Installs the chart, with the model gateway, on two throwaway k3s clusters in Docker, and runs
# the Kubernetes integration tests against them. One cluster enforces network policies and the
# other ignores them. It uses no credentials, touches no other cluster, and removes both.
set -eu
cd "$(dirname "$0")/../.."
k3s_image="${K3S_IMAGE:-rancher/k3s:v1.33.5-k3s1}"
id="goblins-k3s-$$"
dir="$(mktemp -d)"
cleanup() {
  docker rm -f -v "$id-enforcing" "$id-ignoring" >/dev/null 2>&1 || true
  docker image rm "goblins:$id" >/dev/null 2>&1 || true
  rm -rf "$dir"
}
trap cleanup EXIT
trap 'exit 1' INT TERM

# Every command names its cluster's own file, and the default one is none.
export KUBECONFIG=/dev/null
kube() { cluster="$1"; shift; kubectl --kubeconfig "$dir/$cluster.yaml" "$@"; }

start() {
  cluster="$1"; shift
  docker run -d --privileged --name "$id-$cluster" -p 127.0.0.1::6443 "$k3s_image" server \
    --disable traefik --disable metrics-server "$@" >/dev/null
}

install() {
  cluster="$1"
  until docker exec "$id-$cluster" cat /etc/rancher/k3s/k3s.yaml >"$dir/$cluster.raw" 2>/dev/null; do
    sleep 1
  done
  address="$(docker port "$id-$cluster" 6443/tcp | head -1)"
  (umask 077 && sed "s#https://127.0.0.1:6443#https://$address#" "$dir/$cluster.raw" >"$dir/$cluster.yaml")
  until kube "$cluster" get serviceaccount default >/dev/null 2>&1; do sleep 1; done
  docker save "goblins:$id" alpine:3.22 | docker exec -i "$id-$cluster" ctr images import - >/dev/null
  # Log every name the cluster's DNS is asked for.
  kube "$cluster" -n kube-system create configmap coredns-custom --from-literal=log.override=log >/dev/null
  kube "$cluster" create namespace goblins >/dev/null
  kube "$cluster" -n goblins create secret generic goblins-run-token \
    --from-literal=run-token-key="$(openssl rand -hex 32)" >/dev/null
  kube "$cluster" -n goblins create secret generic goblins-provider-key \
    --from-literal=api-key=not-a-real-key >/dev/null
  helm install goblins deploy/helm/goblins --kubeconfig "$dir/$cluster.yaml" --namespace goblins \
    --values test/k3s/values.yaml --set "image.tag=$id" --wait --timeout 4m >/dev/null
  kube "$cluster" -n goblins create token goblins --duration 2h >"$dir/$cluster.token"
  kube "$cluster" config view --raw -o 'jsonpath={.clusters[0].cluster.certificate-authority-data}' |
    openssl base64 -d -A >"$dir/$cluster.ca"
  echo "$cluster cluster ready"
}

check() {
  cluster="$1"; shift
  GOBLINS_K8S_URL="https://$(docker port "$id-$cluster" 6443/tcp | head -1)" \
    GOBLINS_K8S_TOKEN_FILE="$dir/$cluster.token" GOBLINS_K8S_CA_FILE="$dir/$cluster.ca" \
    GOBLINS_K8S_NAMESPACE=goblins-workloads GOBLINS_K8S_THROWAWAY="$dir/$cluster.yaml" \
    GOBLINS_K8S_NODE="$id-$cluster" GOBLINS_K8S_ENFORCES="$([ "$cluster" = enforcing ] && echo yes || echo no)" \
    "$dir/integration.test" -test.v -test.timeout 15m "$@"
}

docker pull -q alpine:3.22 >/dev/null
docker build -q -t "goblins:$id" . >/dev/null
go test -c -tags kubernetes -o "$dir/integration.test" ./test/integration
start enforcing
start ignoring --disable-network-policy
install enforcing &
first=$!
install ignoring
wait "$first"
check ignoring -test.run '^TestModelGuardWithoutEnforcement$' >"$dir/ignoring.log" 2>&1 &
second=$!
failed=0
check enforcing -test.run "${RUN:-Kubernetes|Model}" || failed=1
wait "$second" || failed=1
cat "$dir/ignoring.log"
exit "$failed"
