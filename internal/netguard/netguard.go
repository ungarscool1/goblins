// Package netguard connects to hosts named by configuration without letting DNS steer the
// connection inside the network. The egress proxy and the model gateway share it.
package netguard

import (
	"context"
	"errors"
	"net"
	"net/netip"
	"slices"
	"time"
)

// Dialer connects to a host only if every address it resolves to is acceptable.
type Dialer struct {
	// AllowPrivate accepts private, loopback and link-local addresses.
	AllowPrivate bool
	// Lookup resolves a host name; by default, the system resolver.
	Lookup func(ctx context.Context, host string) ([]netip.Addr, error)
	// Net makes the connections; by default, one that gives up after ten seconds.
	Net *net.Dialer
}

// Refusal is a destination the policy refuses, as opposed to one that cannot be reached.
type Refusal struct{ Why string }

func (r Refusal) Error() string { return r.Why }

// Dial resolves the host and connects to an address it checked, never to the name again, so
// a second DNS answer cannot change where the connection goes.
func (d Dialer) Dial(ctx context.Context, host string, port int) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	lookup, dialer := d.Lookup, d.Net
	if lookup == nil {
		lookup = func(ctx context.Context, host string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
		}
	}
	if dialer == nil {
		dialer = &net.Dialer{Timeout: 10 * time.Second}
	}
	addrs, err := lookup(ctx, host)
	if err != nil || len(addrs) == 0 {
		return nil, errors.New("cannot resolve the destination: " + errText(err))
	}
	for _, a := range addrs {
		if !d.AllowPrivate && !Public(a) {
			return nil, Refusal{"the destination resolves to a private address"}
		}
	}
	// IPv4 first, each address briefly: a host with no IPv6 route must not spend the client's
	// patience on an address it cannot reach.
	slices.SortStableFunc(addrs, func(a, b netip.Addr) int {
		return boolInt(a.Unmap().Is6()) - boolInt(b.Unmap().Is6())
	})
	var last error
	for _, a := range addrs {
		actx, stop := context.WithTimeout(ctx, 3*time.Second)
		c, err := dialer.DialContext(actx, "tcp", netip.AddrPortFrom(a.Unmap(),
			uint16(port)).String())
		stop()
		if err == nil {
			return c, nil
		}
		last = err
	}
	return nil, errors.New("cannot connect to the destination: " + errText(last))
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func errText(err error) string {
	if err == nil {
		return "no address"
	}
	return err.Error()
}

// Public reports whether an address is on the public internet: not loopback, private,
// link-local (which holds cloud metadata services), shared, multicast or unspecified.
func Public(a netip.Addr) bool {
	a = a.Unmap()
	if a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() || a.IsLinkLocalMulticast() ||
		a.IsMulticast() || a.IsUnspecified() || a.IsInterfaceLocalMulticast() {
		return false
	}
	for _, p := range nonPublic {
		if p.Contains(a) {
			return false
		}
	}
	return true
}

var nonPublic = []netip.Prefix{
	netip.MustParsePrefix("100.64.0.0/10"), // carrier-grade NAT, also used inside clusters
	netip.MustParsePrefix("192.0.0.0/24"),
	netip.MustParsePrefix("198.18.0.0/15"),
	netip.MustParsePrefix("0.0.0.0/8"),
	netip.MustParsePrefix("240.0.0.0/4"),
	netip.MustParsePrefix("64:ff9b::/96"), // NAT64 can map back to private IPv4
}
