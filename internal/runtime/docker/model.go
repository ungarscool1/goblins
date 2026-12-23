package docker

import (
	"context"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"time"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/runtime"
)

const defaultModelNetwork = "goblins-model"

// checkModel validates the model gateway's options and returns its host name.
func (o *Options) checkModel() (string, error) {
	if o.ModelGateway == "" {
		return "", nil
	}
	if o.ModelNetwork == "" {
		o.ModelNetwork = defaultModelNetwork
	}
	egress := o.EgressNetwork
	if egress == "" {
		egress = defaultEgressNetwork
	}
	if o.ModelNetwork == o.Network || o.ModelNetwork == egress {
		return "", core.Errorf(core.KindInvalid, "docker.config",
			"model_network must be a network of its own, apart from network and egress_network")
	}
	host, _, err := runtime.ParseModelGateway(o.ModelGateway)
	return host, err
}

// offersModel says whether the model network can be offered, which takes an engine that isolates
// bridges. Only a yes is remembered: an engine may be away now, or upgraded later.
func (r *Runtime) offersModel() bool {
	if r.opts.ModelGateway == "" || r.isolates.Load() {
		return r.opts.ModelGateway != ""
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ok, err := r.isolatesBridges(ctx)
	r.isolates.Store(err == nil && ok)
	return err == nil && ok
}

// modelRoute is a verified model network, and the gateway on it.
type modelRoute struct {
	network string // the ID, so another network that takes the name later is not used
	address string
}

// modelRoute verifies the model network, every time, as it may have been recreated. Unlike other
// internal networks, which get a warning, one that cannot be verified is refused. Goblins does
// not create it: without the gateway on it, it would be of no use.
func (r *Runtime) modelRoute(ctx context.Context) (*modelRoute, error) {
	const op = "docker.model_network"
	isolates, err := r.isolatesBridges(ctx)
	if err != nil {
		return nil, err
	}
	if !isolates {
		return nil, core.Errorf(core.KindUnsupported, op, "the model network needs Docker "+
			"Engine 28 or later, and an engine that tells its version")
	}
	name := r.opts.ModelNetwork
	var n network
	_, err = r.call(ctx, http.MethodGet, "/networks/"+url.PathEscape(name), nil, &n)
	if core.IsKind(err, core.KindNotFound) {
		return nil, core.Errorf(core.KindInvalid, op,
			"network %s does not exist: start the model gateway, which is on it", name)
	}
	if err != nil {
		return nil, err
	}
	if n.ID == "" || n.Driver != "bridge" || !n.Internal ||
		n.Options[gatewayMode4] != isolated || n.Options[gatewayMode6] != isolated {
		return nil, core.Errorf(core.KindInvalid, op, "network %s must be an internal bridge "+
			"with gateway mode isolated for IPv4 and IPv6, or runs could reach more than the "+
			"model gateway. Recreate it: see docs/docker-runtime.md", name)
	}
	addr, err := r.gatewayAddress(ctx, n)
	if err != nil {
		return nil, err
	}
	if n.handsOut(addr) {
		return nil, core.Errorf(core.KindInvalid, op, "the engine could give the model gateway's "+
			"address, %s, to another container while the gateway is stopped, and runs would then "+
			"talk to that one. Give network %s an address range, and the gateway a fixed address "+
			"outside it: see docs/docker-runtime.md", addr, name)
	}
	return &modelRoute{network: n.ID, address: addr}, nil
}

// handsOut tells whether the engine may give an address to any container on the network, which
// is so for the whole subnet unless it has a range for that. When in doubt, it may.
func (n network) handsOut(address string) bool {
	addr, err := netip.ParseAddr(address)
	if err != nil {
		return true
	}
	reserved := false
	for _, s := range n.IPAM.Config {
		all, err := netip.ParsePrefix(s.All)
		if err != nil || !all.Contains(addr) {
			continue
		}
		dynamic, err := netip.ParsePrefix(s.Dynamic)
		if err != nil || dynamic.Contains(addr) {
			return true
		}
		reserved = true
	}
	return !reserved
}

type endpoint struct {
	NetworkID string   `json:"NetworkID"`
	IPv4      string   `json:"IPAddress"`
	IPv6      string   `json:"GlobalIPv6Address"`
	Names     []string `json:"DNSNames"`
}

type attached struct {
	HostConfig struct {
		NetworkMode string `json:"NetworkMode"`
	} `json:"HostConfig"`
	NetworkSettings struct {
		Networks map[string]endpoint `json:"Networks"`
	} `json:"NetworkSettings"`
}

// gatewayAddress asks the engine for the gateway's address on the model network. Resolving its
// name from here could give its address on another network, which runs cannot reach.
func (r *Runtime) gatewayAddress(ctx context.Context, n network) (string, error) {
	var found []string
	for _, id := range slices.Sorted(maps.Keys(n.Containers)) {
		var c attached
		_, err := r.call(ctx, http.MethodGet, "/containers/"+url.PathEscape(id)+"/json", nil, &c)
		if core.IsKind(err, core.KindNotFound) {
			continue // a run that ended meanwhile
		}
		if err != nil {
			return "", err
		}
		for _, e := range c.NetworkSettings.Networks {
			if e.NetworkID != n.ID || !slices.Contains(e.Names, r.modelHost) {
				continue
			}
			if e.IPv4 != "" {
				found = append(found, e.IPv4)
			} else if e.IPv6 != "" {
				found = append(found, e.IPv6)
			}
		}
	}
	if len(found) != 1 {
		return "", core.Errorf(core.KindTransient, "docker.model_network",
			"%d running containers are named %s on network %s, where one model gateway is needed",
			len(found), r.modelHost, r.opts.ModelNetwork)
	}
	return found[0], nil
}

// confine puts a workload on the model network only. It gets the gateway's address as a hosts
// entry, and no DNS: Docker's own resolver answers for containers on the same network, and has
// nowhere to forward other names.
func (m *modelRoute) confine(hc *hostConfig, host string) {
	hc.NetworkMode = m.network
	hc.ExtraHosts = []string{host + ":" + m.address}
	hc.DNS = []string{"127.0.0.1"}
}

// checkAttached refuses to start a container that is on another network too. One may exist from
// an earlier attempt, and somebody may have connected it.
func (r *Runtime) checkAttached(ctx context.Context, name string, m *modelRoute) error {
	if m == nil {
		return nil
	}
	var c attached
	_, err := r.call(ctx, http.MethodGet, "/containers/"+url.PathEscape(name)+"/json", nil, &c)
	if err != nil {
		return err
	}
	if c.HostConfig.NetworkMode != m.network || len(c.NetworkSettings.Networks) != 1 {
		return core.Errorf(core.KindForbidden, "docker.model_network",
			"workload %s would not be on the model network only", name)
	}
	return nil
}

// CheckModelNetwork implements core.ModelNetworkChecker.
func (r *Runtime) CheckModelNetwork(ctx context.Context) ([]string, error) {
	if r.opts.ModelGateway == "" {
		return nil, nil
	}
	_, err := r.modelRoute(ctx)
	return nil, err
}
