package runtime

import (
	"context"
	"testing"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/providers/fake"
)

func TestParseModelGateway(t *testing.T) {
	host, port, err := ParseModelGateway("http://model-gateway.goblins.svc:8080")
	if err != nil || host != "model-gateway.goblins.svc" || port != 8080 {
		t.Fatalf("%s %d %v", host, port, err)
	}
	for _, bad := range []string{"", "model-gateway:8080", "https://model-gateway:8080",
		"http://model-gateway", "http://model-gateway:0", "http://model-gateway:70000",
		"http://10.0.0.1:8080", "http://[::1]:8080", "http://Model:8080", "http://a_b:8080",
		"http://u:p@model-gateway:8080", "http://model-gateway:8080/v1", "http://:8080",
		"http://model-gateway:8080?x=1"} {
		if _, _, err := ParseModelGateway(bad); !core.IsKind(err, core.KindInvalid) {
			t.Errorf("%q: %v", bad, err)
		}
	}
}

// Only a runtime that says it enforces the model network gets workloads asking for it, and
// services, which would put the workload on a second network, never go with it.
func TestModelNetworkIsRefusedWhereNotOffered(t *testing.T) {
	spec := core.WorkloadSpec{Name: "w", Image: "i", Command: []string{"c"},
		Network: core.NetworkModel}
	r := fake.NewRuntime("r")
	if _, err := r.Create(context.Background(), spec); !core.IsKind(err, core.KindUnsupported) {
		t.Errorf("without the capability: %v", err)
	}
	r.Caps = append([]core.Capability{core.CapRuntimeNetworkModel, core.CapRuntimeServices},
		r.Caps...)
	if _, err := r.Create(context.Background(), spec); err != nil {
		t.Errorf("with the capability: %v", err)
	}
	spec.Name, spec.Services = "s", []core.Service{{Name: "db", Image: "i"}}
	if _, err := r.Create(context.Background(), spec); !core.IsKind(err, core.KindInvalid) {
		t.Errorf("with services: %v", err)
	}
}
