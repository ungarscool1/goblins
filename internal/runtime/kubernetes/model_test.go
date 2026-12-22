package kubernetes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"strings"
	"testing"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/runtime/kubernetes/fakek8s"
)

func resolveTo(addrs ...string) func(context.Context, string) ([]netip.Addr, error) {
	return func(_ context.Context, host string) ([]netip.Addr, error) {
		if host != "gw.goblins.svc" || len(addrs) == 0 {
			return nil, errors.New("no such host")
		}
		var out []netip.Addr
		for _, a := range addrs {
			out = append(out, netip.MustParseAddr(a))
		}
		return out, nil
	}
}

func modelOptions(o *Options) {
	o.ModelGateway, o.ModelGatewayNamespace = "http://gw.goblins.svc:8080", "goblins"
	o.Resolve = resolveTo("fd00::9", "10.42.0.9")
	o.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
}

// apply creates or replaces a network policy, as an administrator would.
func apply(t *testing.T, srv *fakek8s.Server, name, spec string) {
	t.Helper()
	send := func(method, path, body string) int {
		req, _ := http.NewRequestWithContext(t.Context(), method, srv.URL+
			"/apis/networking.k8s.io/v1/namespaces/goblins-work/networkpolicies"+path,
			strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	send(http.MethodDelete, "/"+name, "")
	if spec == "" {
		return
	}
	body := `{"metadata":{"name":"` + name + `"},"spec":` + spec + `}`
	if code := send(http.MethodPost, "", body); code != http.StatusCreated {
		t.Fatalf("policy %s: %d", name, code)
	}
}

// goodPolicy is written out, rather than taken from the code it checks. The chart's is compared
// with the code by test/helm.
const goodPolicy = `{"podSelector":{"matchLabels":{"app.kubernetes.io/managed-by":"goblins",
	"goblins.dev/network":"model"}},"policyTypes":["Ingress","Egress"],"egress":[{"to":[
	{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"goblins"}},
	"podSelector":{"matchLabels":{"app.kubernetes.io/name":"goblins",
	"app.kubernetes.io/component":"model-gateway"}}}],"ports":[{"protocol":"TCP","port":8080}]}]}`

func modelWorkload(name string) core.WorkloadSpec {
	return core.WorkloadSpec{Name: name, Image: "i", Command: []string{"ok"},
		Network: core.NetworkModel, Trust: core.TrustCredentialed,
		Labels:  map[string]string{"goblins.task": "t1"},
		Secrets: map[string]core.Secret{"TOKEN": core.NewSecret("run-token-value")}}
}

func TestModelPodsAreGuardedAndHaveNoDNS(t *testing.T) {
	r, srv := newRuntime(t, modelOptions)
	apply(t, srv, policyModel, strings.Replace(goodPolicy, `"egress"`, `"ingress":[],"egress"`, 1))
	if _, err := r.Create(t.Context(), modelWorkload("w")); err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(srv.Objects("pods")["w"])
	var p pod
	if err := json.Unmarshal(raw, &p); err != nil {
		t.Fatal(err)
	}
	s := p.Spec
	if s.DNSPolicy != "None" || len(s.DNSConfig.Nameservers) != 1 ||
		s.DNSConfig.Nameservers[0] != "127.0.0.1" || len(s.HostAliases) != 1 ||
		s.HostAliases[0].IP != "10.42.0.9" || s.HostAliases[0].Hostnames[0] != "gw.goblins.svc" ||
		p.Metadata.Labels[labelNetwork] != "model" {
		t.Errorf("pod = %s", raw)
	}
	if len(s.InitContainers) != 1 {
		t.Fatalf("init containers = %+v", s.InitContainers)
	}
	g := s.InitContainers[0]
	env := map[string]string{}
	for _, e := range g.Env {
		env[e.Name] = e.Value
	}
	if g.Name != guardName || g.RestartPolicy != "" || len(env) != 3 ||
		env["GATEWAY"] != "10.42.0.9" || env["GATEWAY_PORT"] != "8080" || env["CANARY_PORT"] != "8081" {
		t.Errorf("guard = %+v", g)
	}
	// Reading policies is all Goblins does to them: a missing one is not made up for.
	if n := len(srv.Objects("networkpolicies")); n != 1 {
		t.Errorf("%d policies", n)
	}
}

func TestModelPolicyMustBeExactlyTheExpectedOne(t *testing.T) {
	change := func(old, with string) string {
		if !strings.Contains(goodPolicy, old) {
			t.Fatalf("the policy has no %s", old)
		}
		return strings.Replace(goodPolicy, old, with, 1)
	}
	for name, policy := range map[string]string{
		"missing":           "",
		"another port":      change("8080", "8081"),
		"one more port":     change(`"port":8080}`, `"port":8080},{"protocol":"TCP","port":8081}`),
		"a range of ports":  change(`"port":8080`, `"port":8080,"endPort":9000`),
		"UDP":               change(`"TCP"`, `"UDP"`),
		"every port":        change(`,"ports":[{"protocol":"TCP","port":8080}]`, ""),
		"DNS as well":       change(`"egress":[`, `"egress":[{"ports":[{"protocol":"UDP","port":53}]},`),
		"everything":        change(`"egress":[`, `"egress":[{},`),
		"another namespace": change(`"kubernetes.io/metadata.name":"goblins"`, `"kubernetes.io/metadata.name":"x"`),
		"every namespace": change(`{"matchLabels":{"kubernetes.io/metadata.name":"goblins"}}`,
			"{}"),
		"any pod": change(`{"matchLabels":{"app.kubernetes.io/name":"goblins",
	"app.kubernetes.io/component":"model-gateway"}}`, "{}"),
		"ingress only":    change(`["Ingress","Egress"]`, `["Ingress"]`),
		"egress only":     change(`["Ingress","Egress"]`, `["Egress"]`),
		"ingress allowed": change(`"egress":[`, `"ingress":[{}],"egress":[`),
		"narrower selector": change(`"goblins.dev/network":"model"}`,
			`"goblins.dev/network":"model"},"matchExpressions":[{"key":"x","operator":"Exists"}]`),
		"other pods":   change(`"goblins.dev/network":"model"`, `"goblins.dev/network":"none"`),
		"nothing else": `{"podSelector":{}}`,
	} {
		t.Run(name, func(t *testing.T) {
			r, srv := newRuntime(t, modelOptions)
			apply(t, srv, policyModel, policy)
			_, err := r.Create(t.Context(), modelWorkload("w"))
			if !core.IsKind(err, core.KindInvalid) || !strings.Contains(err.Error(), policyModel) {
				t.Errorf("err = %v", err)
			}
			if len(srv.Objects("pods"))+len(srv.Objects("secrets")) != 0 {
				t.Error("something was created anyway")
			}
			if _, err := r.CheckModelNetwork(t.Context()); err == nil {
				t.Error("doctor finds nothing wrong")
			}
		})
	}
}

// The policy is read before every run, as it may change between two.
func TestModelPolicyIsCheckedEveryTime(t *testing.T) {
	r, srv := newRuntime(t, modelOptions)
	apply(t, srv, policyModel, goodPolicy)
	if _, err := r.Create(t.Context(), modelWorkload("first")); err != nil {
		t.Fatal(err)
	}
	apply(t, srv, policyModel, "")
	if _, err := r.Create(t.Context(), modelWorkload("second")); !core.IsKind(err, core.KindInvalid) {
		t.Fatalf("after the policy was deleted: %v", err)
	}
}

func TestOtherPoliciesOnlyWarn(t *testing.T) {
	const out = `"policyTypes":["Egress"],"egress":[{"ports":[{"port":443}]}]`
	expr := func(e string) string {
		return `{"podSelector":{"matchExpressions":[` + e + `]},` + out + `}`
	}
	for name, c := range map[string]struct {
		policy string
		// Whether it is named for a run of task t1, and by doctor, which knows no task.
		run, doctor bool
	}{
		"every pod":  {`{"podSelector":{},` + out + `}`, true, true},
		"no types":   {`{"podSelector":{},"egress":[{}]}`, true, true},
		"ingress":    {`{"podSelector":{},"policyTypes":["Ingress"],"ingress":[{}]}`, true, true},
		"matching":   {`{"podSelector":{"matchLabels":{"goblins.dev/network":"model"}},` + out + `}`, true, true},
		"In":         {expr(`{"key":"goblins.dev/network","operator":"In","values":["none","model"]}`), true, true},
		"NotIn":      {expr(`{"key":"goblins.dev/network","operator":"NotIn","values":["none"]}`), true, true},
		"NotIn, key": {expr(`{"key":"team","operator":"NotIn","values":["a"]}`), true, true},
		"Exists":     {expr(`{"key":"goblins.dev/network","operator":"Exists"}`), true, true},
		"no such":    {expr(`{"key":"team","operator":"DoesNotExist"}`), true, true},
		"this task":  {`{"podSelector":{"matchLabels":{"goblins.task":"t1"}},` + out + `}`, true, true},
		"other task": {`{"podSelector":{"matchLabels":{"goblins.task":"t2"}},` + out + `}`, false, true},
		"other task, NotIn": {expr(`{"key":"goblins.task","operator":"NotIn","values":["t1"]}`),
			false, true},

		"denies": {`{"podSelector":{},"policyTypes":["Ingress","Egress"]}`, false, false},
		"rule without its type": {`{"podSelector":{},"policyTypes":["Ingress"],"egress":[{}]}`,
			false, false},
		"other network": {`{"podSelector":{"matchLabels":{"goblins.dev/network":"egress"}},` + out + `}`,
			false, false},
		"not In":        {expr(`{"key":"goblins.dev/network","operator":"In","values":["none"]}`), false, false},
		"NotIn, listed": {expr(`{"key":"goblins.dev/network","operator":"NotIn","values":["model"]}`), false, false},
		"not Exists":    {expr(`{"key":"team","operator":"Exists"}`), false, false},
		"exists":        {expr(`{"key":"goblins.dev/network","operator":"DoesNotExist"}`), false, false},
		"both have to match": {`{"podSelector":{"matchLabels":{"goblins.dev/network":"model"},
			"matchExpressions":[{"key":"team","operator":"Exists"}]},` + out + `}`, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			r, srv := newRuntime(t, modelOptions)
			var log bytes.Buffer
			r.o.Log = slog.New(slog.NewTextHandler(&log, nil))
			apply(t, srv, policyModel, goodPolicy)
			apply(t, srv, "extra", c.policy)
			for _, w := range []string{"w1", "w2"} {
				if _, err := r.Create(t.Context(), modelWorkload(w)); err != nil {
					t.Fatalf("the run was refused: %v", err)
				}
			}
			// Once, although two runs started.
			want := 0
			if c.run {
				want = 1
			}
			if n := strings.Count(log.String(), "network policy extra"); n != want ||
				strings.Count(log.String(), "\n") != want {
				t.Errorf("want %d lines, got: %s", want, log.String())
			}
			warnings, err := r.CheckModelNetwork(t.Context())
			if err != nil || (len(warnings) == 1) != c.doctor || len(warnings) > 1 {
				t.Errorf("doctor: %q, %v", warnings, err)
			}
		})
	}
}

func TestModelRunsNeedAResolvedGateway(t *testing.T) {
	r, srv := newRuntime(t, modelOptions)
	apply(t, srv, policyModel, goodPolicy)
	r.o.Resolve = resolveTo()
	if _, err := r.Create(t.Context(), modelWorkload("w")); !core.IsKind(err, core.KindTransient) ||
		len(srv.Objects("pods")) != 0 {
		t.Fatalf("err = %v", err)
	}
	r.o.Resolve = resolveTo("::ffff:10.42.0.7")
	if a, err := r.gatewayAddress(t.Context()); a != "10.42.0.7" || err != nil {
		t.Errorf("mapped address: %s, %v", a, err)
	}
	r.o.Resolve = resolveTo("fd00::9")
	if a, err := r.gatewayAddress(t.Context()); a != "fd00::9" || err != nil {
		t.Errorf("IPv6 only: %s, %v", a, err)
	}
}

// A pod its guard holds back is an error that says why, not one with an empty log.
func TestFailedGuardIsReported(t *testing.T) {
	r, srv := newRuntime(t, modelOptions)
	srv.Behavior = func(fakek8s.Object) fakek8s.Result {
		return fakek8s.Result{GuardFails: "the canary port of the gateway answers"}
	}
	apply(t, srv, policyModel, goodPolicy)
	if st := run(t, r, modelWorkload("w")); st.Phase != core.WorkloadFailed || st.ExitCode == 0 {
		t.Errorf("status = %+v", st)
	}
	err := r.Logs(t.Context(), "w", true, io.Discard, io.Discard)
	if !core.IsKind(err, core.KindUnsupported) || !strings.Contains(err.Error(), "canary port") {
		t.Errorf("err = %v", err)
	}
	// A cluster reports the guard's end before the pod's.
	var p pod
	if err := json.Unmarshal([]byte(`{"status":{"phase":"Pending","initContainerStatuses":[
		{"name":"network-guard","state":{"terminated":{"exitCode":1}}}]}}`), &p); err != nil {
		t.Fatal(err)
	}
	if st := r.status(p); st.Phase != core.WorkloadFailed || st.ExitCode == 0 {
		t.Errorf("status while the pod is still pending = %+v", st)
	}
}

func TestModelNetworkConfiguration(t *testing.T) {
	r, _ := newRuntime(t, nil)
	if r.Info().Has(core.CapRuntimeNetworkModel) {
		t.Error("offered without a gateway")
	}
	if _, err := r.Create(t.Context(), modelWorkload("w")); !core.IsKind(err, core.KindUnsupported) {
		t.Errorf("a run without a gateway: %v", err)
	}
	if w, err := r.CheckModelNetwork(t.Context()); w != nil || err != nil {
		t.Errorf("check without a gateway: %v, %v", w, err)
	}
	r, _ = newRuntime(t, modelOptions)
	if !r.Info().Has(core.CapRuntimeNetworkModel) {
		t.Error("not offered with a gateway")
	}
	for name, mod := range map[string]func(*Options){
		"no policies":  func(o *Options) { o.NetworkPolicies = false },
		"no namespace": func(o *Options) { o.ModelGatewayNamespace = "" },
		"same port":    func(o *Options) { o.ModelCanaryPort = 8080 },
		"an address":   func(o *Options) { o.ModelGateway = "http://10.0.0.1:8080" },
	} {
		o := Options{Client: ClientOptions{URL: "https://c:6443", Token: core.NewSecret("t")},
			Namespace: "n", NetworkPolicies: true}
		modelOptions(&o)
		mod(&o)
		if _, err := New("k", o); !core.IsKind(err, core.KindInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
