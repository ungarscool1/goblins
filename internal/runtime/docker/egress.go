package docker

import (
	"context"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/runtime"
)

const defaultEgressNetwork = "goblins-egress"

func (r *Runtime) egressNetwork() string {
	if r.opts.EgressProxy == "" {
		return r.opts.Network
	}
	if r.opts.EgressNetwork != "" {
		return r.opts.EgressNetwork
	}
	return defaultEgressNetwork
}

func (r *Runtime) proxyEnv(n core.NetworkPolicy) []string {
	if n != core.NetworkEgress {
		return nil
	}
	return runtime.ProxyEnv(r.opts.EgressProxy)
}

// ensureEgress makes sure the network egress workloads join exists. Behind a proxy it has to
// be internal, with no route out, or the proxy would only be a suggestion; one that exists and
// is not internal is refused rather than used.
func (r *Runtime) ensureEgress(ctx context.Context) error {
	if r.opts.EgressProxy == "" {
		return r.ensureNetwork(ctx)
	}
	r.mu.Lock()
	ok := r.netOK
	r.mu.Unlock()
	if ok {
		return nil
	}
	if err := r.ensureInternal(ctx, r.egressNetwork(), nil); err != nil {
		return err
	}
	r.mu.Lock()
	r.netOK = true
	r.mu.Unlock()
	return nil
}
