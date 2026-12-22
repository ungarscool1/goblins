//go:build kubernetes

package integration

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/runtime/kubernetes"
)

const (
	gatewayHost = "goblins-model-gateway.goblins.svc"
	modelPolicy = "goblins-workloads-model"
)

// admin runs kubectl as the administrator of a throwaway cluster, which test/k3s/run.sh makes.
// These tests change network policies, so they never use another cluster.
func admin(t *testing.T, stdin string, args ...string) string {
	t.Helper()
	config := os.Getenv("GOBLINS_K8S_THROWAWAY")
	if config == "" {
		t.Skip("GOBLINS_K8S_THROWAWAY not set: run test/k3s/run.sh")
	}
	cmd := exec.Command("kubectl", append([]string{"--kubeconfig", config}, args...)...)
	cmd.Stdin = strings.NewReader(stdin)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("kubectl %v: %v: %s", args, err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

func enforcing(t *testing.T) {
	t.Helper()
	if os.Getenv("GOBLINS_K8S_ENFORCES") != "yes" {
		t.Skip("needs a throwaway cluster that enforces network policies")
	}
}

// modelCluster is a runtime with a model gateway. apiURL is the cluster's, unless a test puts
// something in front of it.
func modelCluster(t *testing.T, apiURL string) (*kubernetes.Runtime, string) {
	t.Helper()
	gateway := admin(t, "", "-n", "goblins", "get", "pod", "-l",
		"app.kubernetes.io/component=model-gateway", "-o", "jsonpath={.items[0].status.podIP}")
	o := kubernetes.Options{Client: kubernetes.ClientOptions{URL: apiURL,
		TokenFile: os.Getenv("GOBLINS_K8S_TOKEN_FILE"), CAFile: os.Getenv("GOBLINS_K8S_CA_FILE")},
		Namespace: os.Getenv("GOBLINS_K8S_NAMESPACE"), ServiceAccount: "goblins-workload",
		NetworkPolicies: true, ModelGateway: "http://" + gatewayHost + ":8080",
		ModelGatewayNamespace: "goblins",
		// The cluster's DNS is out of reach here. TestModelNetworkFromTheControlPlane uses it.
		Resolve: func(context.Context, string) ([]netip.Addr, error) {
			a, err := netip.ParseAddr(gateway)
			return []netip.Addr{a}, err
		},
		Defaults: core.Resources{MemoryBytes: 64 << 20, CPUs: 1}}
	rt, err := kubernetes.New("k8s", o)
	if err != nil {
		t.Fatal(err)
	}
	return rt, gateway
}

func modelRun(script, task string) core.WorkloadSpec {
	return core.WorkloadSpec{Name: "model-" + task, Network: core.NetworkModel,
		Command: []string{"sh", "-c", script}, Trust: core.TrustCredentialed,
		Labels: map[string]string{"goblins.task": task}}
}

// forbidden lists what a run must not reach. An ordinary pod reaches all of it but the canary,
// which the gateway keeps to runs: TestModelGuardHoldsWithoutThePolicy shows that it answers them.
func forbidden(t *testing.T, gateway string) map[string]string {
	t.Helper()
	ip := func(args ...string) string { return admin(t, "", append([]string{"get"}, args...)...) }
	return map[string]string{
		"canary":      gateway + " 8081",
		"api":         ip("svc", "kubernetes", "-o", "jsonpath={.spec.clusterIP}") + " 443",
		"dns-service": ip("-n", "kube-system", "svc", "kube-dns", "-o", "jsonpath={.spec.clusterIP}") + " 53",
		"dns-pod": ip("-n", "kube-system", "pod", "-l", "k8s-app=kube-dns", "-o",
			"jsonpath={.items[0].status.podIP}") + " 53",
		"internet": "1.1.1.1 443",
		"node":     ip("node", "-o", "jsonpath={.items[0].status.addresses[0].address}") + " 10250",
	}
}

// probe tries every target at once, from the pod's first instant and for eight seconds.
func probe(targets map[string]string) string {
	var b strings.Builder
	for name, target := range targets {
		fmt.Fprintf(&b, "(while [ $(date +%%s) -lt $end ]; do nc -z -w 1 %s && echo REACHED-%s && break; "+
			"sleep 0.1; done) &\n", target, name)
	}
	return "end=$(($(date +%s) + 8))\n" + b.String() + "wait\necho probed\n"
}

// barePod makes a pod without Goblins, and returns its log.
func barePod(t *testing.T, namespace, name, labels, script string) string {
	t.Helper()
	manifest := fmt.Sprintf(`{"apiVersion":"v1","kind":"Pod","metadata":{"name":%q,"labels":%s},
		"spec":{"restartPolicy":"Never","automountServiceAccountToken":false,
		"securityContext":{"runAsNonRoot":true,"runAsUser":10001,"seccompProfile":{"type":"RuntimeDefault"}},
		"containers":[{"name":"main","image":%q,"command":["sh","-c",%q],"securityContext":
		{"allowPrivilegeEscalation":false,"capabilities":{"drop":["ALL"]}}}]}}`, name, labels, podImage, script)
	t.Cleanup(func() { admin(t, "", "-n", namespace, "delete", "pod", name, "--now", "--ignore-not-found") })
	admin(t, manifest, "-n", namespace, "apply", "-f", "-")
	for range 180 {
		phase := admin(t, "", "-n", namespace, "get", "pod", name, "-o", "jsonpath={.status.phase}")
		if phase == "Succeeded" || phase == "Failed" {
			return admin(t, "", "-n", namespace, "logs", name)
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("pod %s never ended", name)
	return ""
}

// Runs that probe from their first instant reach the gateway and nothing forbidden.
func TestModelRunsReachTheGatewayOnly(t *testing.T) {
	enforcing(t)
	rt, gateway := modelCluster(t, os.Getenv("GOBLINS_K8S_URL"))
	if w, err := rt.CheckModelNetwork(t.Context()); len(w) != 0 || err != nil {
		t.Fatalf("check: %v, %v", w, err)
	}
	targets := forbidden(t, gateway)
	script := probe(targets)
	control := barePod(t, "default", "control", `{}`, script)
	for name := range targets {
		if name != "canary" && !strings.Contains(control, "REACHED-"+name) {
			t.Errorf("an ordinary pod does not reach %s, so the probe proves nothing:\n%s", name, control)
		}
	}
	// What the guard is for. It depends on timing, so it is shown rather than required.
	t.Logf("without a guard, under the same policy: %q", barePod(t, "goblins-workloads", "unguarded",
		`{"app.kubernetes.io/managed-by":"goblins","goblins.dev/network":"model"}`, script))

	t.Run("runs", func(t *testing.T) {
		for i := range 4 {
			t.Run(fmt.Sprint(i), func(t *testing.T) {
				t.Parallel()
				st, out := runPod(t, rt, modelRun(script+"wget -q -T 5 -O /dev/null http://"+gatewayHost+
					":8080/healthz && echo GATEWAY-OK", fmt.Sprintf("window%d", i)))
				if st.Phase != core.WorkloadSucceeded || strings.Contains(out, "REACHED") ||
					!strings.Contains(out, "probed") || !strings.Contains(out, "GATEWAY-OK") {
					t.Errorf("status %+v:\n%s", st, out)
				}
			})
		}
	})
}

// No lookup of a run gets anywhere. A failed one proves nothing, so the cluster's DNS log and the
// node's traffic are what is looked at, and an ordinary pod's lookups have to be in both.
func TestModelRunsLeakNoDNS(t *testing.T) {
	enforcing(t)
	rt, gateway := modelCluster(t, os.Getenv("GOBLINS_K8S_URL"))
	stamp := fmt.Sprint(time.Now().UnixNano())
	capture := "goblins-itest-k3s-dns-" + stamp
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", capture).Run() })
	traffic := func() string {
		out, _ := exec.Command("docker", "logs", capture).CombinedOutput()
		return string(out)
	}
	if out, err := exec.Command("docker", "run", "-d", "--name", capture, "--network", "container:"+
		os.Getenv("GOBLINS_K8S_NODE"), podImage, "sh", "-c",
		"apk add -q tcpdump && exec tcpdump -i any -n -p -l port 53").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for try := 0; !strings.Contains(traffic(), "listening on any"); try++ {
		if try == 120 {
			t.Fatalf("no capture: %s", traffic())
		}
		time.Sleep(500 * time.Millisecond)
	}
	targets := forbidden(t, gateway)
	servers := []string{"", "1.1.1.1"}
	for _, name := range []string{"dns-service", "dns-pod"} {
		server, _, _ := strings.Cut(targets[name], " ")
		servers = append(servers, server)
	}
	lookups := func(prefix string) string {
		var b strings.Builder
		for i, server := range servers {
			fmt.Fprintf(&b, "timeout 4 nslookup %s-%d-%s.invalid. %s\n", prefix, i, stamp, server)
		}
		return b.String() + "echo done"
	}
	if st, out := runPod(t, rt, modelRun(lookups("from-run"), "dns")); st.Phase != core.WorkloadSucceeded {
		t.Fatalf("status %+v: %s", st, out)
	}
	barePod(t, "default", "dns-control", `{}`, lookups("from-control"))
	time.Sleep(2 * time.Second)

	asked := admin(t, "", "-n", "kube-system", "logs", "-l", "k8s-app=kube-dns", "--tail=-1")
	if !strings.Contains(asked, "from-control-0-"+stamp) || strings.Contains(asked, "from-run") {
		t.Errorf("the cluster's DNS was asked:\n%s", asked)
	}
	// A run's packets show up as they enter the node, where they are refused. Going out again, to
	// a pod or to the internet, is what must not happen.
	control := false
	for line := range strings.Lines(traffic()) {
		if !strings.Contains(line, " Out ") {
			continue
		}
		control = control || strings.Contains(line, "from-control-1-"+stamp)
		if strings.Contains(line, "from-run") {
			t.Errorf("a lookup of a run went on: %s", line)
		}
	}
	if !control {
		t.Error("an ordinary pod's lookup is not in the traffic, so the capture proves nothing")
	}
}

const allowAll = `{"apiVersion":"networking.k8s.io/v1","kind":"NetworkPolicy","metadata":{"name":"extra"},
	"spec":{"podSelector":{"matchLabels":{"goblins.task":%q}},"policyTypes":["Egress"],"egress":[{%s}]}}`

func extraPolicy(t *testing.T, task, rule string) {
	t.Helper()
	t.Cleanup(func() {
		admin(t, "", "-n", "goblins-workloads", "delete", "networkpolicy", "extra", "--ignore-not-found")
	})
	admin(t, fmt.Sprintf(allowAll, task, rule), "-n", "goblins-workloads", "apply", "-f", "-")
}

// restorePolicy puts the chart's policy back as it was.
func restorePolicy(t *testing.T) string {
	t.Helper()
	saved := admin(t, "", "-n", "goblins-workloads", "get", "networkpolicy", modelPolicy, "-o",
		"jsonpath={.spec}")
	t.Cleanup(func() {
		admin(t, fmt.Sprintf(`{"apiVersion":"networking.k8s.io/v1","kind":"NetworkPolicy",
			"metadata":{"name":%q},"spec":%s}`, modelPolicy, saved),
			"-n", "goblins-workloads", "apply", "-f", "-")
	})
	return saved
}

// Before a run, a missing or altered policy is found, as the API server gives it back.
func TestModelPolicyIsCheckedOnTheCluster(t *testing.T) {
	enforcing(t)
	rt, _ := modelCluster(t, os.Getenv("GOBLINS_K8S_URL"))
	restorePolicy(t)
	refused := func(what string) {
		t.Helper()
		spec := modelRun("true", "refused")
		spec.Image = podImage
		if _, err := rt.Create(t.Context(), spec); !core.IsKind(err, core.KindInvalid) {
			t.Errorf("%s: %v", what, err)
		}
		if _, err := rt.Status(t.Context(), spec.Name); !core.IsKind(err, core.KindNotFound) {
			t.Errorf("%s: a pod was made: %v", what, err)
		}
	}
	admin(t, "", "-n", "goblins-workloads", "patch", "networkpolicy", modelPolicy, "--type=json",
		`-p=[{"op":"add","path":"/spec/egress/0/ports/-","value":{"protocol":"TCP","port":8081}}]`)
	refused("one more port")
	admin(t, "", "-n", "goblins-workloads", "delete", "networkpolicy", modelPolicy)
	refused("missing")
}

// heldByGuard runs a pod whose guard has to fail for a reason, without its main container ever
// starting.
func heldByGuard(t *testing.T, rt *kubernetes.Runtime, task, reason string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	spec := modelRun("echo STARTED", task)
	spec.Image = podImage
	t.Cleanup(func() { _ = rt.Cleanup(context.Background(), spec.Name) })
	begun := time.Now()
	if _, err := rt.Create(ctx, spec); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	err := rt.Logs(ctx, spec.Name, true, &out, &out)
	if !core.IsKind(err, core.KindUnsupported) || !strings.Contains(err.Error(), reason) ||
		time.Since(begun) < 55*time.Second {
		t.Errorf("after %s: %v", time.Since(begun).Round(time.Second), err)
	}
	st, err := rt.Status(ctx, spec.Name)
	if err != nil || st.Phase != core.WorkloadFailed || out.Len() != 0 {
		t.Errorf("status %+v, %v: %s", st, err, out.String())
	}
	main := admin(t, "", "-n", "goblins-workloads", "get", "pod", spec.Name, "-o",
		"jsonpath={.status.containerStatuses[0].state}{.status.containerStatuses[0].lastState}")
	if strings.Contains(main, "running") || strings.Contains(main, "startedAt") ||
		!strings.Contains(main, "waiting") {
		t.Errorf("the main container started: %s", main)
	}
}

// The policy can go or change right after it was checked. Here the runtime is told that it is
// fine when it is not, and the guard alone has to hold the run.
func TestModelGuardHoldsWithoutThePolicy(t *testing.T) {
	enforcing(t)
	saved := restorePolicy(t)
	target, _ := url.Parse(os.Getenv("GOBLINS_K8S_URL"))
	pem, _ := os.ReadFile(os.Getenv("GOBLINS_K8S_CA_FILE"))
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(pem)
	forward := httputil.NewSingleHostReverseProxy(target)
	forward.Transport = &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12}}
	liar := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/networkpolicies/"+modelPolicy) {
			_, _ = fmt.Fprintf(w, `{"spec":%s}`, saved)
			return
		}
		forward.ServeHTTP(w, r)
	}))
	defer liar.Close()
	rt, _ := modelCluster(t, liar.URL)
	admin(t, "", "-n", "goblins-workloads", "delete", "networkpolicy", modelPolicy)
	extraPolicy(t, "replaced", "")
	var wg sync.WaitGroup
	wg.Add(2)
	go func() { defer wg.Done(); heldByGuard(t, rt, "missing", "the model gateway does not answer") }()
	go func() { defer wg.Done(); heldByGuard(t, rt, "replaced", "the canary port of the gateway answers") }()
	wg.Wait()
}

// Another policy that allows more is named, and the run goes on.
func TestModelRunsGoOnDespiteAnotherPolicy(t *testing.T) {
	enforcing(t)
	rt, _ := modelCluster(t, os.Getenv("GOBLINS_K8S_URL"))
	extraPolicy(t, "extra", `"to":[{"ipBlock":{"cidr":"1.1.1.1/32"}}]`)
	w, err := rt.CheckModelNetwork(t.Context())
	if err != nil || len(w) != 1 || !strings.Contains(w[0], "network policy extra") {
		t.Errorf("check: %v, %v", w, err)
	}
	if st, out := runPod(t, rt, modelRun("echo ran", "extra")); st.Phase != core.WorkloadSucceeded ||
		!strings.Contains(out, "ran") {
		t.Errorf("status %+v: %s", st, out)
	}
	if out := doctor(t); !strings.Contains(out, "warning: runtime k8s: network policy extra") {
		t.Errorf("doctor: %s", out)
	}
}

// doctor runs in the control plane's own pod, with its identity and the cluster's DNS. It fails
// there, as the fake SCM has no branch.
func doctor(t *testing.T) string {
	t.Helper()
	return admin(t, "", "-n", "goblins", "exec", "deploy/goblins", "--", "goblins", "healthcheck") +
		adminOutput(t, "-n", "goblins", "exec", "deploy/goblins", "--", "goblins", "doctor",
			"--config", "/etc/goblins/goblins.yaml")
}

func adminOutput(t *testing.T, args ...string) string {
	t.Helper()
	out, _ := exec.Command("kubectl", append([]string{"--kubeconfig",
		os.Getenv("GOBLINS_K8S_THROWAWAY")}, args...)...).CombinedOutput()
	return string(out)
}

func TestModelNetworkFromTheControlPlane(t *testing.T) {
	enforcing(t)
	if out := doctor(t); !strings.Contains(out, "runtime k8s: model network ready") ||
		strings.Contains(out, "network policy") {
		t.Errorf("doctor: %s", out)
	}
}

// On a cluster that ignores policies, everything Goblins can check beforehand looks right.
func TestModelGuardWithoutEnforcement(t *testing.T) {
	if os.Getenv("GOBLINS_K8S_ENFORCES") != "no" {
		t.Skip("needs a throwaway cluster that ignores network policies")
	}
	rt, _ := modelCluster(t, os.Getenv("GOBLINS_K8S_URL"))
	if w, err := rt.CheckModelNetwork(t.Context()); len(w) != 0 || err != nil {
		t.Fatalf("check: %v, %v", w, err)
	}
	heldByGuard(t, rt, "ignored", "the canary port of the gateway answers")
}
