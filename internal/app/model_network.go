package app

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"time"

	"github.com/ungarscool1/goblins/internal/core"
)

// checkModelNetworks reports on every runtime that is set up with a model gateway.
func checkModelNetworks(ctx context.Context, runtimes map[string]core.ExecutionRuntime,
	report func(runtime string, warnings []string, err error)) {
	for _, name := range slices.Sorted(maps.Keys(runtimes)) {
		c, ok := runtimes[name].(core.ModelNetworkChecker)
		if !ok {
			continue
		}
		cctx, cancel := context.WithTimeout(ctx, 30*time.Second)
		warnings, err := c.CheckModelNetwork(cctx)
		cancel()
		if err != nil || runtimes[name].Info().Has(core.CapRuntimeNetworkModel) {
			report(name, warnings, err)
		}
	}
}

// doctorModelNetworks prints the state of each model network, and returns those that would
// refuse runs. Another policy that allows more is only a warning.
func doctorModelNetworks(ctx context.Context, runtimes map[string]core.ExecutionRuntime,
	out func(format string, args ...any)) []error {
	var problems []error
	checkModelNetworks(ctx, runtimes, func(name string, warnings []string, err error) {
		for _, w := range warnings {
			out("warning: runtime %s: %s\n", name, w)
		}
		if err != nil {
			problems = append(problems, fmt.Errorf("runtime %s: model network: %s", name,
				core.UserMessage(err)))
			return
		}
		out("runtime %s: model network ready\n", name)
	})
	return problems
}

// logModelNetworks logs the same at startup. It stops nothing: the gateway may start later, other
// agents do not need it, and every run on this network is checked again.
func logModelNetworks(ctx context.Context, runtimes map[string]core.ExecutionRuntime,
	log *slog.Logger) {
	checkModelNetworks(ctx, runtimes, func(name string, warnings []string, err error) {
		for _, w := range warnings {
			log.Warn(w, "runtime", name)
		}
		if err != nil {
			log.Warn("runs on the model network are refused for now", "runtime", name,
				"reason", core.UserMessage(err))
		}
	})
}
