//go:build docker

package integration

import (
	"context"
	"fmt"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/runtime/docker"
)

// modelNetwork creates a network with options and a stand-in for the gateway on it, as the
// operator's deployment does. The stand-in is also on the default bridge, as the real one is on
// the control plane's network.
func modelNetwork(t *testing.T, stamp string, options ...string) (*docker.Runtime, string) {
	t.Helper()
	network, gateway := "goblins-itest-model-"+stamp, "goblins-itest-gateway-"+stamp
	t.Cleanup(func() {
		_ = exec.Command("docker", "rm", "-f", gateway).Run()
		_ = exec.Command("docker", "network", "rm", network).Run()
	})
	prefix := addressPrefix()
	dockerCLI(t, append(append([]string{"network", "create", "--subnet", prefix + ".0/24",
		"--ip-range", prefix + ".128/25"}, options...), network)...)
	dockerCLI(t, "run", "-d", "--name", gateway, testImage,
		"nc", "-lk", "-p", "8080", "-e", "echo", "THE-GATEWAY")
	dockerCLI(t, "network", "connect", "--ip", prefix+".2", "--alias", "model-gateway",
		network, gateway)
	r, err := docker.New("docker", docker.Options{Host: engineHost(), PullMissing: true,
		ModelGateway: "http://model-gateway:8080", ModelNetwork: network})
	if err != nil {
		t.Fatal(err)
	}
	return r, network
}

const mode4, mode6 = "com.docker.network.bridge.gateway_mode_ipv4=isolated",
	"com.docker.network.bridge.gateway_mode_ipv6=isolated"

// inside runs a shell command in a container and returns what it prints, whether it fails or not.
func inside(container, script string) string {
	out, _ := exec.Command("docker", "exec", container, "sh", "-c", script).CombinedOutput()
	return string(out)
}

func waitFor(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for range 120 {
		if ok() {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	t.Fatalf("%s: still not after a minute", what)
}

// dnsWatch captures DNS on every interface of the Docker host: bridges, containers' links, its way
// out and its loopback, where the engine's own lookups would show.
func dnsWatch(t *testing.T, stamp string) func() string {
	t.Helper()
	name := "goblins-itest-dns-" + stamp
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", name).Run() })
	dockerCLI(t, "run", "-d", "--name", name, "--network", "host", testImage, "sh", "-c",
		"apk add -q tcpdump && exec tcpdump -i any -n -p -l port 53")
	seen := func() string {
		out, _ := exec.Command("docker", "logs", name).CombinedOutput()
		return string(out)
	}
	waitFor(t, "the DNS capture is running", func() bool {
		return strings.Contains(seen(), "listening on any")
	})
	return seen
}

// A run on the model network reaches the gateway by name, and nothing else: not the host, over
// either protocol, nor the internet, nor any resolver.
func TestModelNetworkReachesTheGatewayOnly(t *testing.T) {
	engine(t) // skips without an engine
	skipBeforeEngine28(t)
	stamp := strings.ReplaceAll(time.Now().Format("150405.000"), ".", "")
	r, network := modelNetwork(t, stamp, "--internal", "--ipv6", "-o", mode4, "-o", mode6)
	if w, err := r.CheckModelNetwork(t.Context()); len(w) != 0 || err != nil {
		t.Fatalf("check: %v, %v", w, err)
	}
	listener := hostListener(t, stamp)
	queries := dnsWatch(t, stamp)

	name := "goblins-itest-model-run-" + stamp
	t.Cleanup(func() { _ = r.Cleanup(context.Background(), name) })
	if _, err := r.Create(t.Context(), core.WorkloadSpec{Name: name, Image: testImage,
		Command: []string{"sleep", "300"}, Network: core.NetworkModel,
		Trust: core.TrustCredentialed}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the gateway answers by name", func() bool {
		return strings.Contains(inside(name, "nc -w 2 model-gateway 8080"), "THE-GATEWAY")
	})

	// The control has the same probes succeed, or they would prove nothing.
	control := "goblins-itest-model-control-" + stamp
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", control).Run() })
	dockerCLI(t, "run", "-d", "--name", control, testImage, "sleep", "300")
	bridge := dockerCLI(t, "inspect", "-f", "{{.NetworkSettings.Networks.bridge.Gateway}}", control)
	waitFor(t, "an ordinary container reaches the host", func() bool {
		return reachesHost(control, bridge)
	})
	other := dockerCLI(t, "inspect", "-f", "{{.NetworkSettings.Networks.bridge.IPAddress}}",
		"goblins-itest-gateway-"+stamp)
	const reach = "nc -z -w 3 %s && echo REACHED"
	for _, target := range []string{"1.1.1.1 443", other + " 8080"} {
		if got := inside(control, fmt.Sprintf(reach, target)); !strings.Contains(got, "REACHED") {
			t.Errorf("control does not reach %s", target)
		}
		if got := inside(name, fmt.Sprintf(reach, target)); strings.Contains(got, "REACHED") {
			t.Errorf("a run reaches %s", target)
		}
	}
	addrs := append(bridgeAddresses(t, listener, network), bridge)
	for _, addr := range addrs {
		if reachesHost(name, addr) {
			t.Errorf("a run reaches the host at %s", addr)
		}
	}

	// On an isolated bridge the host has no address, so the first one goes to a container, here the
	// gateway. What a run sends there stays between the two, and is no lookup that got out.
	onNetwork := dockerCLI(t, "inspect", "-f", fmt.Sprintf(
		"{{with index .NetworkSettings.Networks %q}}{{.IPAddress}} {{.GlobalIPv6Address}}{{end}}", network),
		"goblins-itest-gateway-"+stamp)
	servers := []string{"", "127.0.0.11", "1.1.1.1"}
	for _, addr := range addrs {
		if !slices.Contains(strings.Fields(onNetwork), addr) {
			servers = append(servers, addr)
		}
	}
	lookups := func(container, prefix string) {
		for i, server := range servers {
			inside(container, fmt.Sprintf("timeout 4 nslookup %s-%d-%s.invalid %s", prefix, i, stamp,
				server))
		}
	}
	lookups(name, "from-run")
	lookups(control, "from-control")
	waitFor(t, "a control's lookup shows in the capture", func() bool {
		return strings.Contains(queries(), "from-control-0-"+stamp)
	})
	for line := range strings.Lines(queries()) {
		if strings.Contains(line, "from-run") {
			t.Errorf("a lookup of a run got out: %s", line)
		}
	}
}

// Real networks that are not isolated bridges, and a container that is on another network.
func TestUnsafeModelNetworksAreRefused(t *testing.T) {
	engine(t)
	skipBeforeEngine28(t)
	stamp := strings.ReplaceAll(time.Now().Format("150405.000"), ".", "")
	create := func(r *docker.Runtime, name string) error {
		t.Cleanup(func() { _ = r.Cleanup(context.Background(), name) })
		_, err := r.Create(t.Context(), core.WorkloadSpec{Name: name, Image: testImage,
			Command: []string{"sleep", "60"}, Network: core.NetworkModel, Trust: core.TrustCredentialed})
		return err
	}
	for i, options := range [][]string{
		{"--internal"},
		{"--internal", "-o", mode4},
		{"--internal", "-o", mode6},
		{},
	} {
		r, _ := modelNetwork(t, fmt.Sprintf("%s-%d", stamp, i), options...)
		name := fmt.Sprintf("goblins-itest-refused-%s-%d", stamp, i)
		if err := create(r, name); !core.IsKind(err, core.KindInvalid) {
			t.Errorf("%v: %v", options, err)
		}
		if _, err := r.Status(t.Context(), name); !core.IsKind(err, core.KindNotFound) {
			t.Errorf("%v: a container was created: %v", options, err)
		}
	}

	r, network := modelNetwork(t, stamp, "--internal", "-o", mode4, "-o", mode6)
	id := dockerCLI(t, "network", "inspect", "-f", "{{.Id}}", network)
	for name, args := range map[string][]string{
		"goblins-itest-elsewhere-" + stamp: {"--network", "bridge"},
		"goblins-itest-both-" + stamp:      {"--network", id},
	} {
		t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", name).Run() })
		dockerCLI(t, append(append([]string{"create", "--name", name}, args...), testImage, "sleep",
			"60")...)
		if strings.Contains(name, "both") {
			dockerCLI(t, "network", "connect", "bridge", name)
		}
		if err := create(r, name); !core.IsKind(err, core.KindForbidden) {
			t.Errorf("%s: %v", name, err)
		}
		if st, err := r.Status(t.Context(), name); err != nil || st.Phase != core.WorkloadPending {
			t.Errorf("%s was started: %+v, %v", name, st, err)
		}
	}
}
