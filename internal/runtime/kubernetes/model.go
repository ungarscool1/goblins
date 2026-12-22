package kubernetes

import (
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/netip"
	"reflect"
	"slices"
	"strconv"

	"github.com/ungarscool1/goblins/internal/core"
	rt "github.com/ungarscool1/goblins/internal/runtime"
)

const (
	policyModel       = "goblins-workloads-model"
	defaultCanaryPort = 8081
)

// checkModel validates the model gateway's options and returns its host name and port.
func (o *Options) checkModel() (host string, port int, err error) {
	if o.ModelGateway == "" {
		return "", 0, nil
	}
	if host, port, err = rt.ParseModelGateway(o.ModelGateway); err != nil {
		return "", 0, err
	}
	if o.ModelCanaryPort == 0 {
		o.ModelCanaryPort = defaultCanaryPort
	}
	if o.Resolve == nil {
		o.Resolve = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}
	switch {
	case !o.NetworkPolicies:
		err = core.Errorf(core.KindInvalid, "kubernetes.config",
			"model_gateway needs network_policies: true, or workloads could reach anything")
	case o.ModelGatewayNamespace == "":
		err = core.Errorf(core.KindInvalid, "kubernetes.config",
			"model_gateway needs model_gateway_namespace, which its network policy names")
	case o.ModelCanaryPort == port:
		err = core.Errorf(core.KindInvalid, "kubernetes.config",
			"model_canary_port must not be the port of model_gateway")
	}
	return host, port, err
}

// modelPolicy is the spec the model network's policy must have: the gateway's port, no DNS, and
// nothing else. The chart creates it.
func (r *Runtime) modelPolicy() map[string]any {
	labels := func(kv ...string) map[string]any {
		m := map[string]any{}
		for pair := range slices.Chunk(kv, 2) {
			m[pair[0]] = pair[len(pair)-1]
		}
		return map[string]any{"matchLabels": m}
	}
	return map[string]any{
		"podSelector": labels(labelManaged, managedBy, labelNetwork, string(core.NetworkModel)),
		"policyTypes": []any{"Ingress", "Egress"},
		"egress": []any{map[string]any{
			"to": []any{map[string]any{
				"namespaceSelector": labels("kubernetes.io/metadata.name", r.o.ModelGatewayNamespace),
				"podSelector": labels("app.kubernetes.io/name", "goblins",
					"app.kubernetes.io/component", "model-gateway")}},
			"ports": []any{map[string]any{"protocol": "TCP", "port": float64(r.modelPort)}}}}}
}

// checkModelPolicy refuses a missing policy, and one with any difference: whether a change is
// harmless is not for Goblins to guess.
func (r *Runtime) checkModelPolicy(ctx context.Context) error {
	var found struct {
		Spec map[string]any `json:"spec"`
	}
	err := r.c.call(ctx, http.MethodGet, r.policiesPath()+"/"+policyModel, nil, &found)
	if core.IsKind(err, core.KindNotFound) {
		return core.Errorf(core.KindInvalid, "kubernetes.model_network", "network policy %s is "+
			"missing: apply the chart with modelGateway.enabled", policyModel)
	}
	if err != nil {
		return err
	}
	// The API server leaves out an empty list, which allows nothing here.
	if in, ok := found.Spec["ingress"].([]any); ok && len(in) == 0 {
		delete(found.Spec, "ingress")
	}
	if want := r.modelPolicy(); !reflect.DeepEqual(found.Spec, want) {
		expected, _ := json.Marshal(want)
		return core.Errorf(core.KindInvalid, "kubernetes.model_network", "network policy %s is "+
			"not the expected one: apply the chart again, or check model_gateway and "+
			"model_gateway_namespace. Its spec must be %s", policyModel, expected)
	}
	return nil
}

// gatewayAddress resolves the gateway here, as workloads on the model network have no DNS.
func (r *Runtime) gatewayAddress(ctx context.Context) (string, error) {
	addrs, err := r.o.Resolve(ctx, r.modelHost)
	if err != nil || len(addrs) == 0 {
		return "", core.Errorf(core.KindTransient, "kubernetes.model_network",
			"the model gateway %s cannot be resolved: it may not be ready", r.modelHost)
	}
	for _, a := range addrs {
		if a.Unmap().Is4() {
			return a.Unmap().String(), nil
		}
	}
	return addrs[0].String(), nil
}

// prepareModel checks what the model network needs before a run, and returns the gateway's
// address. The policy is read every time, as it can be changed at any moment.
func (r *Runtime) prepareModel(ctx context.Context, spec core.WorkloadSpec) (string, error) {
	if err := r.checkModelPolicy(ctx); err != nil {
		return "", err
	}
	labels, _ := kubeLabels(spec.Labels)
	r.logOtherPolicies(r.otherPolicies(ctx, labels, false))
	return r.gatewayAddress(ctx)
}

// confineModel gives a pod the gateway's name and no DNS, and holds it behind the guard.
func (r *Runtime) confineModel(s *podSpec, gateway string, res *resources) {
	s.HostAliases = []hostAlias{{IP: gateway, Hostnames: []string{r.modelHost}}}
	s.DNSPolicy, s.DNSConfig = "None", &dnsConfig{Nameservers: []string{"127.0.0.1"}}
	g := r.guard(modelGuardScript, res)
	g.Env = []envVar{{Name: "GATEWAY", Value: gateway},
		{Name: "GATEWAY_PORT", Value: strconv.Itoa(r.modelPort)},
		{Name: "CANARY_PORT", Value: strconv.Itoa(r.o.ModelCanaryPort)}}
	s.InitContainers = append(s.InitContainers, g)
}

// CheckModelNetwork implements core.ModelNetworkChecker.
func (r *Runtime) CheckModelNetwork(ctx context.Context) ([]string, error) {
	if r.o.ModelGateway == "" {
		return nil, nil
	}
	labels, _ := kubeLabels(nil)
	warnings := r.otherPolicies(ctx, labels, true)
	if err := r.checkModelPolicy(ctx); err != nil {
		return warnings, err
	}
	_, err := r.gatewayAddress(ctx)
	return warnings, err
}
