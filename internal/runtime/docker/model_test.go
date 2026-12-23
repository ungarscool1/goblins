package docker

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/ungarscool1/goblins/internal/core"
)

const isolatedNet = `{"Id":"net1","Driver":"bridge","Internal":true,"Options":{"` + gatewayMode4 +
	`":"isolated","` + gatewayMode6 + `":"isolated"},"IPAM":{"Config":[` + ipv6Subnet +
	`,{"Subnet":"172.30.0.0/24","IPRange":"172.30.0.128/25"}]},` +
	`"Containers":{"gw":{},"other":{},"gone":{}}}`

const ipv6Subnet = `{"Subnet":"fd00:30::/64"}`

// modelEngine is an engine with a model network. Empty fields are what a working one has.
type modelEngine struct {
	version, network, gateway string // answers, as JSON
	workload                  string // the created container
	created                   containerCreate
	started                   bool
}

func (e *modelEngine) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	answer := func(set, def string) {
		if set == "" {
			set = def
		}
		if code, ok := map[string]int{"403": 403, "404": 404, "500": 500}[set]; ok {
			w.WriteHeader(code)
			return
		}
		_, _ = io.WriteString(w, set)
	}
	switch req.URL.Path {
	case "/version":
		answer(e.version, `{"ApiVersion":"1.48"}`)
	case "/networks/models":
		answer(e.network, isolatedNet)
	case "/containers/gw/json":
		answer(e.gateway, `{"NetworkSettings":{"Networks":{
			"default":{"NetworkID":"net0","IPAddress":"10.0.0.9","DNSNames":["model-gateway"]},
			"models":{"NetworkID":"net1","IPAddress":"172.30.0.2","DNSNames":["x","model-gateway"]}}}}`)
	case "/containers/other/json":
		answer("", `{"NetworkSettings":{"Networks":{
			"models":{"NetworkID":"net1","IPAddress":"172.30.0.3","DNSNames":["a-run"]}}}}`)
	case "/containers/create":
		_ = json.NewDecoder(req.Body).Decode(&e.created)
	case "/containers/w/start":
		e.started = true
	case "/containers/w/json":
		answer(e.workload, `{"State":{"Status":"created"},"HostConfig":{"NetworkMode":"net1"},
			"NetworkSettings":{"Networks":{"models":{}}}}`)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (e *modelEngine) runtime(t *testing.T) *Runtime {
	t.Helper()
	r := engineStub(t, e.ServeHTTP)
	r.opts.ModelGateway, r.opts.ModelNetwork = "http://model-gateway:8080", "models"
	r.modelHost = "model-gateway"
	return r
}

var modelSpec = core.WorkloadSpec{Name: "w", Image: "i", Command: []string{"c"},
	Network: core.NetworkModel, Trust: core.TrustCredentialed}

func TestModelWorkloadsGetTheGatewayAndNothingElse(t *testing.T) {
	e := &modelEngine{}
	r := e.runtime(t)
	if !r.Info().Has(core.CapRuntimeNetworkModel) {
		t.Error("the capability is not offered")
	}
	if _, err := r.Create(t.Context(), modelSpec); err != nil {
		t.Fatal(err)
	}
	hc := e.created.HostConfig
	// By its ID, so that a network taking the name afterwards is not joined instead.
	if hc.NetworkMode != "net1" || !slices.Equal(hc.ExtraHosts, []string{"model-gateway:172.30.0.2"}) ||
		!slices.Equal(hc.DNS, []string{"127.0.0.1"}) || !e.started {
		t.Fatalf("host config = %+v, started = %v", hc, e.started)
	}
	if w, err := r.CheckModelNetwork(t.Context()); len(w) != 0 || err != nil {
		t.Errorf("check: %v, %v", w, err)
	}
}

// Whatever cannot be verified is refused, where other internal networks get a warning.
func TestUnverifiedModelNetworksAreRefused(t *testing.T) {
	replace := func(old, with string) string { return strings.Replace(isolatedNet, old, with, 1) }
	none := `{"NetworkSettings":{"Networks":{"models":{"NetworkID":"net1","IPAddress":"172.30.0.2",
		"DNSNames":["impostor"]}}}}`
	for name, c := range map[string]struct {
		engine modelEngine
		kind   core.ErrorKind
	}{
		"engine 27":           {modelEngine{version: `{"ApiVersion":"1.47"}`}, core.KindUnsupported},
		"version refused":     {modelEngine{version: "403"}, core.KindUnsupported},
		"no version endpoint": {modelEngine{version: "404"}, core.KindUnsupported},
		"no version told":     {modelEngine{version: "{}"}, core.KindUnsupported},
		"engine failing":      {modelEngine{version: "500"}, core.KindTransient},
		"no network":          {modelEngine{network: "404"}, core.KindInvalid},
		"not internal":        {modelEngine{network: replace("true", "false")}, core.KindInvalid},
		"macvlan":             {modelEngine{network: replace("bridge", "macvlan")}, core.KindInvalid},
		"overlay":             {modelEngine{network: replace("bridge", "overlay")}, core.KindInvalid},
		"no driver told":      {modelEngine{network: replace(`"Driver":"bridge",`, "")}, core.KindInvalid},
		"IPv4 not isolated":   {modelEngine{network: replace(gatewayMode4, "x")}, core.KindInvalid},
		"IPv6 not isolated":   {modelEngine{network: replace(gatewayMode6, "x")}, core.KindInvalid},
		"no gateway":          {modelEngine{gateway: none}, core.KindTransient},
		"no address range": {modelEngine{network: replace(`,"IPRange":"172.30.0.128/25"`, "")},
			core.KindInvalid},
		"gateway in the range": {modelEngine{network: replace(".128/25", ".0/25")}, core.KindInvalid},
		"unreadable range":     {modelEngine{network: replace(".128/25", "")}, core.KindInvalid},
		"no subnet told":       {modelEngine{network: replace("IPAM", "x")}, core.KindInvalid},
		"gateway on no subnet": {modelEngine{network: replace("172.30.0.0/24", "10.9.0.0/24")}, core.KindInvalid},
		"gateway over IPv6 only": {modelEngine{gateway: `{"NetworkSettings":{"Networks":{"models":{
			"NetworkID":"net1","GlobalIPv6Address":"fd00:30::2","DNSNames":["model-gateway"]}}}}`},
			core.KindInvalid},
		"also on another network": {modelEngine{workload: `{"State":{"Status":"created"},
			"HostConfig":{"NetworkMode":"net1"},"NetworkSettings":{"Networks":{"models":{},"bridge":{}}}}`},
			core.KindForbidden},
		"left from a normal network": {modelEngine{workload: `{"State":{"Status":"created"},
			"HostConfig":{"NetworkMode":"bridge"},"NetworkSettings":{"Networks":{"bridge":{}}}}`},
			core.KindForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			e := &c.engine
			_, err := e.runtime(t).Create(t.Context(), modelSpec)
			if !core.IsKind(err, c.kind) || e.started {
				t.Errorf("err = %v, started = %v", err, e.started)
			}
		})
	}
}

func TestModelNetworkIsOnlyOfferedWhenItCanBe(t *testing.T) {
	old := &modelEngine{version: `{"ApiVersion":"1.47"}`}
	r := old.runtime(t)
	if r.Info().Has(core.CapRuntimeNetworkModel) {
		t.Error("offered on an engine that cannot isolate")
	}
	old.version = ""
	if !r.Info().Has(core.CapRuntimeNetworkModel) {
		t.Error("not offered after the engine was upgraded")
	}
	r = engineStub(t, func(http.ResponseWriter, *http.Request) { t.Error("the engine was called") })
	if _, err := r.Create(t.Context(), modelSpec); !core.IsKind(err, core.KindUnsupported) {
		t.Errorf("without a gateway: %v", err)
	}
	if w, err := r.CheckModelNetwork(t.Context()); w != nil || err != nil {
		t.Errorf("check without a gateway: %v, %v", w, err)
	}
}

func TestModelNetworkIsNoOtherNetwork(t *testing.T) {
	for _, o := range []Options{{Network: "n", ModelNetwork: "n"}, {EgressNetwork: "n", ModelNetwork: "n"},
		{ModelNetwork: defaultNetwork}, {ModelNetwork: defaultEgressNetwork}} {
		o.ModelGateway = "http://model-gateway:8080"
		if _, err := New("d", o); !core.IsKind(err, core.KindInvalid) {
			t.Errorf("%+v: %v", o, err)
		}
	}
}
