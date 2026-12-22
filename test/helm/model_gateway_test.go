package helm

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/netip"
	"os"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/runtime/kubernetes"
	"github.com/ungarscool1/goblins/internal/runtime/kubernetes/fakek8s"
)

const gatewayValues = `
modelGateway:
  enabled: true
  config: |
    run_token_key_file: /run/secrets/run-token/key
    upstreams:
      hosted:
        base_url: https://api.example.com/v1
        api_key_file: /run/secrets/provider/key
        models: [some-model]
  runTokenKey: {name: goblins-run-token}
  secrets:
    env: [gateway-env]
    envKeys: {OTHER_KEY: {name: gateway-other, key: k}}
    files: {provider: {name: goblins-provider-key, items: {api-key: key}}}
secrets:
  files: {run-token: {name: goblins-run-token}}
`

func TestModelGatewayIsOffByDefault(t *testing.T) {
	for _, o := range render(t) {
		if strings.Contains(o.Raw, "model-gateway") || strings.Contains(o.Raw, "goblins-workloads-model") ||
			strings.Contains(o.Raw, "model_gateway") {
			t.Errorf("%s %s mentions the gateway", o.Kind, o.Metadata["name"])
		}
		if o.Kind == "Role" && strings.Contains(o.Raw, "networkpolicies") {
			for _, r := range o.Rules {
				if slices.Contains(r.Resources, "networkpolicies") && !slices.Equal(r.Verbs, []string{"get"}) {
					t.Errorf("verbs on network policies: %v", r.Verbs)
				}
			}
		}
	}
}

// Only the gateway's pod gets its Secrets, and it is confined like the others.
func TestModelGatewayHoldsItsKeysAlone(t *testing.T) {
	objs := renderValues(t, gatewayValues)
	gateway := find(t, objs, "Deployment", "goblins-model-gateway")
	for _, want := range []string{"runAsNonRoot: true", "allowPrivilegeEscalation: false",
		"readOnlyRootFilesystem: true", "RuntimeDefault", "automountServiceAccountToken: false",
		"replicas: 1", "type: Recreate"} {
		if !strings.Contains(gateway.Raw, want) {
			t.Errorf("the gateway lacks %s", want)
		}
	}
	for _, o := range objs {
		if ns := o.Metadata["namespace"]; strings.Contains(o.Raw, "component: model-gateway") &&
			ns != "goblins" && o.Kind != "NetworkPolicy" {
			t.Errorf("%s of the gateway is in %v", o.Kind, ns)
		}
		if o.Kind == "Role" {
			checkRole(t, o)
		}
		for _, secret := range []string{"goblins-provider-key", "gateway-env", "gateway-other"} {
			if named := strings.Contains(o.Raw, secret); named != (o.Raw == gateway.Raw) {
				t.Errorf("%s %s names %s: %v", o.Kind, o.Metadata["name"], secret, named)
			}
		}
	}
}

// What docs/model-gateway.md tells an operator to write renders.
func TestModelGatewayExampleRenders(t *testing.T) {
	doc, err := os.ReadFile("../../docs/model-gateway.md")
	if err != nil {
		t.Fatal(err)
	}
	_, rest, ok := strings.Cut(string(doc), "```yaml\n# values: model gateway\n")
	if !ok {
		t.Fatal("no example")
	}
	example, _, _ := strings.Cut(rest, "\n```")
	gateway := find(t, renderValues(t, example), "Deployment", "goblins-model-gateway")
	if !strings.Contains(gateway.Raw, "secretName: goblins-provider-key") {
		t.Errorf("gateway:\n%s", gateway.Raw)
	}
}

func TestModelGatewayRefusesUnsafeValues(t *testing.T) {
	for name, c := range map[string]struct{ values, message string }{
		"no policies": {gatewayValues + "workloads: {networkPolicies: false}\n",
			"needs workloads.networkPolicies"},
		"no configuration": {"modelGateway: {enabled: true}\n", "modelGateway.config is required"},
		"no run token key": {"modelGateway: {enabled: true, config: x}\n",
			"modelGateway.runTokenKey.name is required"},
		"shared file": {strings.Replace(gatewayValues, "run-token: {name: goblins-run-token}",
			"x: {name: goblins-provider-key}", 1), "must never have a provider key"},
		"shared variable": {strings.Replace(gatewayValues, "files: {run-token: {name: goblins-run-token}}",
			"envKeys: {X: {name: gateway-env, key: k}}", 1), "must never have a provider key"},
		"shared Secret": {gatewayValues + "existingSecret: gateway-other\n",
			"must never have a provider key"},
		"shared short form": {gatewayValues + "secretFiles: {x: goblins-provider-key}\n",
			"must never have a provider key"},
	} {
		if out := refused(t, c.values); !strings.Contains(out, c.message) {
			t.Errorf("%s: %s", name, out)
		}
	}
}

// The chart's policy and configuration are what the runtime expects, which it checks exactly.
func TestModelPolicyIsTheOneTheRuntimeExpects(t *testing.T) {
	for _, extra := range []string{"", "workloads: {namespace: elsewhere}\n"} {
		objs := renderValues(t, gatewayValues+extra)
		policy := find(t, objs, "NetworkPolicy", "goblins-workloads-model")
		var cfg struct {
			Runtimes map[string]struct {
				Options struct {
					Namespace        string `yaml:"namespace"`
					ModelGateway     string `yaml:"model_gateway"`
					GatewayNamespace string `yaml:"model_gateway_namespace"`
				} `yaml:"options"`
			} `yaml:"runtimes"`
		}
		config := find(t, objs, "ConfigMap", "g-config").Data["goblins.yaml"]
		if err := yaml.Unmarshal([]byte(config), &cfg); err != nil {
			t.Fatal(err)
		}
		o := cfg.Runtimes["k8s"].Options
		if policy.Metadata["namespace"] != o.Namespace {
			t.Errorf("policy in %v, workloads in %s", policy.Metadata["namespace"], o.Namespace)
		}
		srv := fakek8s.New(o.Namespace, "token")
		defer srv.Close()
		body, _ := json.Marshal(map[string]any{"metadata": policy.Metadata, "spec": policy.Spec})
		req, _ := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL+
			"/apis/networking.k8s.io/v1/namespaces/"+o.Namespace+"/networkpolicies",
			bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer token")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		rt, err := kubernetes.New("k8s", kubernetes.Options{Namespace: o.Namespace,
			Client:          kubernetes.ClientOptions{URL: srv.URL, Token: core.NewSecret("token")},
			NetworkPolicies: true, ModelGateway: o.ModelGateway, ModelGatewayNamespace: o.GatewayNamespace,
			Resolve: func(_ context.Context, host string) ([]netip.Addr, error) {
				if host != "goblins-model-gateway.goblins.svc" {
					t.Errorf("resolved %s", host)
				}
				return []netip.Addr{netip.MustParseAddr("10.42.0.9")}, nil
			}})
		if err != nil {
			t.Fatal(err)
		}
		if w, err := rt.CheckModelNetwork(t.Context()); len(w) != 0 || err != nil {
			t.Errorf("%q: %v, %v", extra, w, err)
		}
	}
}
