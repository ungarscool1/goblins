package runtime

import (
	"net/netip"
	"net/url"
	"regexp"
	"strconv"

	"github.com/ungarscool1/goblins/internal/core"
)

var hostName = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)

// ParseModelGateway splits the URL of the model gateway, such as http://model-gateway:8080. The
// host has to be a name: workloads have no DNS, and get it as a hosts entry.
func ParseModelGateway(raw string) (host string, port int, err error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "http" || raw != "http://"+u.Host {
		return "", 0, core.Errorf(core.KindInvalid, "runtime.config",
			"model_gateway must be like http://model-gateway:8080, with nothing after the port")
	}
	host = u.Hostname()
	if _, err := netip.ParseAddr(host); err == nil || !hostName.MatchString(host) {
		return "", 0, core.Errorf(core.KindInvalid, "runtime.config",
			"model_gateway needs a lower case host name, not an address")
	}
	port, err = strconv.Atoi(u.Port())
	if err != nil || port < 1 || port > 65535 {
		return "", 0, core.Errorf(core.KindInvalid, "runtime.config",
			"model_gateway needs a port, such as 8080")
	}
	return host, port, nil
}
