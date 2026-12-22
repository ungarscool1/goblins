package app

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/providers/fake"
	rt "github.com/ungarscool1/goblins/internal/runtime"
)

type modelRuntime struct {
	*fake.Runtime
	warnings []string
	err      error
}

func (m modelRuntime) CheckModelNetwork(context.Context) ([]string, error) {
	return m.warnings, m.err
}

// Doctor fails on a model network that would refuse runs, and only mentions a policy that lets
// them reach more. A runtime without a gateway is left out.
func TestModelNetworksAreReported(t *testing.T) {
	offering := func(name string) *fake.Runtime {
		r := fake.NewRuntime(name)
		r.Caps = append([]core.Capability{core.CapRuntimeNetworkModel}, r.Caps...)
		return r
	}
	runtimes := map[string]core.ExecutionRuntime{
		"plain":   fake.NewRuntime("plain"),
		"unset":   modelRuntime{Runtime: fake.NewRuntime("unset")},
		"warned":  modelRuntime{Runtime: offering("warned"), warnings: []string{"policy extra"}},
		"refused": modelRuntime{Runtime: fake.NewRuntime("refused"), err: core.Errorf(core.KindInvalid, "x", "too old")},
	}
	for name, r := range runtimes { // as they are built
		runtimes[name] = rt.Guard(r, &rt.CredentialSet{})
	}
	var out strings.Builder
	problems := doctorModelNetworks(t.Context(), runtimes,
		func(f string, a ...any) { fmt.Fprintf(&out, f, a...) })
	want := "warning: runtime warned: policy extra\nruntime warned: model network ready\n"
	if out.String() != want || len(problems) != 1 ||
		!strings.Contains(problems[0].Error(), "runtime refused: model network: too old") {
		t.Errorf("out = %q, problems = %v", out.String(), problems)
	}
	var log bytes.Buffer
	logModelNetworks(t.Context(), runtimes, slog.New(slog.NewTextHandler(&log, nil)))
	if strings.Count(log.String(), "\n") != 2 || !strings.Contains(log.String(), "too old") ||
		!strings.Contains(log.String(), "policy extra") {
		t.Errorf("log = %s", log.String())
	}
}
