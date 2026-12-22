//go:build docker

package integration

import (
	"context"
	"encoding/json"
	"net/netip"
	"os/exec"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/runtime/docker"
)

// hostPort is below the ports that Linux gives to outgoing connections, one of which could hold it.
const hostPort = "19107"

// hostListener serves on every address of the Docker host, as an SSH server or a database
// there would. On Docker Desktop, that host is its virtual machine.
func hostListener(t *testing.T, stamp string) string {
	t.Helper()
	name := "goblins-itest-listener-" + stamp
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", name).Run() })
	// Without an address, nc serves IPv4 and IPv6 on one socket. Two would compete for the port.
	dockerCLI(t, "run", "-d", "--name", name, "--network", "host", testImage,
		"nc", "-lk", "-p", hostPort, "-e", "echo", "ON-THE-HOST")
	return name
}

// bridgeAddresses are the addresses the host has, or would by default have, on a network.
func bridgeAddresses(t *testing.T, listener, network string) []string {
	t.Helper()
	var nw []struct {
		ID   string `json:"Id"`
		IPAM struct {
			Config []struct{ Subnet string }
		}
	}
	if err := json.Unmarshal([]byte(dockerCLI(t, "network", "inspect", network)), &nw); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, c := range nw[0].IPAM.Config {
		out = append(out, netip.MustParsePrefix(c.Subnet).Masked().Addr().Next().String())
	}
	fields := strings.Fields(dockerCLI(t, "exec", listener, "ip", "addr", "show", "br-"+nw[0].ID[:12]))
	for i, f := range fields {
		if f == "inet" || f == "inet6" {
			addr, _, _ := strings.Cut(fields[i+1], "/")
			if strings.HasPrefix(addr, "fe80:") {
				addr += "%eth0"
			}
			out = append(out, addr)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

func reachesHost(container, addr string) bool {
	out, _ := exec.Command("docker", "exec", container, "nc", "-w", "2", addr, hostPort).Output()
	return strings.Contains(string(out), "ON-THE-HOST")
}

func skipBeforeEngine28(t *testing.T) {
	t.Helper()
	major, _, _ := strings.Cut(dockerCLI(t, "version", "--format", "{{.Server.Version}}"), ".")
	if n, err := strconv.Atoi(major); err != nil || n < 28 {
		t.Skipf("Docker Engine %s cannot isolate a bridge from its host", major)
	}
}

// Nothing on an internal network reaches what listens on the Docker host: neither an agent
// behind the egress proxy, nor a check with services, nor the services.
func TestInternalNetworksDoNotReachTheHost(t *testing.T) {
	engine(t) // skips without an engine
	skipBeforeEngine28(t)
	stamp := strings.ReplaceAll(time.Now().Format("150405.000"), ".", "")
	egress := "goblins-itest-isolated-" + stamp
	r, err := docker.New("docker", docker.Options{Host: engineHost(), PullMissing: true,
		EgressProxy: "http://proxy:3128", EgressNetwork: egress})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = exec.Command("docker", "network", "rm", egress).Run() })
	listener := hostListener(t, stamp)

	// Without this, a listener that never started would pass for isolation.
	control := "goblins-itest-control-" + stamp
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", control).Run() })
	dockerCLI(t, "run", "-d", "--name", control, testImage, "sleep", "120")
	gateway := dockerCLI(t, "inspect", "-f", "{{.NetworkSettings.Networks.bridge.Gateway}}", control)
	for try := 0; !reachesHost(control, gateway); try++ {
		if try == 10 {
			t.Fatalf("the host's listener is not reachable at %s from an ordinary bridge: %s %s",
				gateway, dockerCLI(t, "inspect", "-f", "{{json .State}}", listener),
				dockerCLI(t, "logs", listener))
		}
		time.Sleep(500 * time.Millisecond)
	}

	agent, check := "goblins-itest-agent-"+stamp, "goblins-itest-check-"+stamp
	sleep := []string{"sleep", "120"}
	for _, spec := range []core.WorkloadSpec{
		{Name: agent, Network: core.NetworkEgress},
		{Name: check, Network: core.NetworkNone,
			Services: []core.Service{{Name: "db", Image: testImage, Command: sleep}}},
	} {
		spec.Image, spec.Command = testImage, sleep
		t.Cleanup(func() { _ = r.Cleanup(context.Background(), spec.Name) })
		if _, err := r.Create(t.Context(), spec); err != nil {
			t.Fatal(err)
		}
	}
	for container, network := range map[string]string{
		agent: egress, check: check + "-services", check + "-svc-db": check + "-services",
	} {
		for _, addr := range bridgeAddresses(t, listener, network) {
			if reachesHost(container, addr) {
				t.Errorf("%s reaches the host at %s", container, addr)
			}
		}
	}
}
