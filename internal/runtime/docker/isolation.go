package docker

import (
	"context"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/ungarscool1/goblins/internal/core"
)

const (
	gatewayMode4 = "com.docker.network.bridge.gateway_mode_ipv4"
	gatewayMode6 = "com.docker.network.bridge.gateway_mode_ipv6"
	isolated     = "isolated"
	// isolatingAPI is the 1.x API of Docker Engine 28, the first that can isolate a bridge.
	isolatingAPI = 48
)

// One of these is logged for an internal network that is not known to be isolated from the host.
const (
	warnOldEngine = "workloads on this network can reach services on the Docker host: " +
		"isolating it needs Docker Engine 28 or later"
	warnNotIsolated = "workloads on this network can reach services on the Docker host: " +
		"it was created without an isolated gateway and has to be recreated"
	warnUnverified = "cannot verify that this network is isolated from the Docker host: " +
		"that is only known for bridge networks"
)

type network struct {
	ID       string            `json:"Id"`
	Driver   string            `json:"Driver"`
	Internal bool              `json:"Internal"`
	IPv6     bool              `json:"EnableIPv6"`
	Options  map[string]string `json:"Options"`
	IPAM     struct {
		Config []subnet `json:"Config"`
	} `json:"IPAM"`
	// Containers are the running ones, by ID.
	Containers map[string]struct{} `json:"Containers"`
}

// subnet is a range of addresses, and the part of it given to containers that ask for none.
type subnet struct {
	All     string `json:"Subnet"`
	Dynamic string `json:"IPRange"`
}

// hostReachable tells whether the host has an address on a bridge network, which makes whatever
// listens on all of the host's addresses reachable from it.
func (n network) hostReachable() bool {
	return n.Options[gatewayMode4] != isolated || n.IPv6 && n.Options[gatewayMode6] != isolated
}

// ensureInternal makes sure an internal network exists. Internal only means no route out: the
// host keeps an address on the bridge unless the gateway mode is isolated. Where that cannot be
// had, the network is used as it is and a warning says so, since refusing would stop
// installations that work today.
func (r *Runtime) ensureInternal(ctx context.Context, name string, labels map[string]string) error {
	isolates, err := r.isolatesBridges(ctx)
	if err != nil {
		return err
	}
	all := map[string]string{"goblins.managed": "true"}
	maps.Copy(all, labels)
	body := map[string]any{"Name": name, "Driver": "bridge", "Internal": true,
		"CheckDuplicate": true, "Labels": all}
	if isolates {
		body["Options"] = map[string]string{gatewayMode4: isolated, gatewayMode6: isolated}
	}
	_, err = r.call(ctx, http.MethodPost, "/networks/create", body, nil)
	if core.IsKind(err, core.KindConflict) {
		return r.checkInternal(ctx, name, isolates)
	}
	if err == nil && !isolates {
		r.opts.Log.Warn(warnOldEngine, "network", name)
	}
	return err
}

// checkInternal looks at a network that was there already, such as the one Compose creates. It may
// use any driver, and the gateway mode says nothing about the others, whatever the engine.
func (r *Runtime) checkInternal(ctx context.Context, name string, isolates bool) error {
	var n network
	if _, err := r.call(ctx, http.MethodGet, "/networks/"+url.PathEscape(name), nil, &n); err != nil {
		return err
	}
	if !n.Internal {
		return core.Errorf(core.KindInvalid, "docker.network",
			"network %s must be internal, or workloads on it could reach anything", name)
	}
	switch {
	case n.Driver != "bridge":
		r.opts.Log.Warn(warnUnverified, "network", name, "driver", n.Driver)
	case !isolates:
		r.opts.Log.Warn(warnOldEngine, "network", name)
	case n.hostReachable():
		r.opts.Log.Warn(warnNotIsolated, "network", name)
	}
	return nil
}

// isolatesBridges asks for the engine's version, as engines before 27 ignore a gateway mode they
// do not know, and still list it among the network's options. An engine that will not say, such
// as one behind a stricter proxy, counts as one that cannot.
func (r *Runtime) isolatesBridges(ctx context.Context) (bool, error) {
	var v struct {
		API string `json:"ApiVersion"`
	}
	_, err := r.call(ctx, http.MethodGet, "/version", nil, &v)
	if core.IsKind(err, core.KindForbidden) || core.IsKind(err, core.KindNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	major, minor, _ := strings.Cut(v.API, ".")
	ma, _ := strconv.Atoi(major)
	mi, _ := strconv.Atoi(minor)
	return ma > 1 || ma == 1 && mi >= isolatingAPI, nil
}
