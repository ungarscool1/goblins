//go:build docker

package integration

import (
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/runtime/docker"
)

// addressPrefix picks a subnet nobody is likely to use, and a different one for each test.
func addressPrefix() string { return fmt.Sprintf("10.%d.%d", 100+rand.IntN(100), rand.IntN(256)) }

// The gateway of the Compose files, with a stand-in for the program: it answers with a word.
const standIn = `services:
  model-gateway:
    image: ` + testImage + `
    command: ["nc", "-lk", "-p", "8080", "-e", "echo", "THE-GATEWAY"]
    healthcheck: {disable: true}
    volumes: !reset []
`

// composeGateway starts the model gateway as Compose does it, on a network and with an address
// that come from the files operators use.
func composeGateway(t *testing.T, stamp, network string) (container string) {
	t.Helper()
	if out, err := exec.Command("docker", "compose", "version").CombinedOutput(); err != nil {
		t.Skipf("no Docker Compose: %s", out)
	}
	override := filepath.Join(t.TempDir(), "stand-in.yaml")
	if err := os.WriteFile(override, []byte(standIn), 0o600); err != nil {
		t.Fatal(err)
	}
	const files = "../../deploy/compose/"
	compose := func(args ...string) *exec.Cmd {
		// Without the env file of an installation that may be set up in this checkout.
		cmd := exec.Command("docker", append([]string{"compose", "--env-file", os.DevNull,
			"-p", "goblins-itest-" + stamp, "-f", files + "compose.yaml",
			"-f", files + "compose.real.yaml", "-f", override, "--profile", "model"}, args...)...)
		cmd.Env = append(os.Environ(), "GOBLINS_MODEL_NETWORK="+network,
			"GOBLINS_MODEL_PREFIX="+addressPrefix())
		return cmd
	}
	t.Cleanup(func() {
		if out, err := compose("down", "-t", "1").CombinedOutput(); err != nil {
			t.Errorf("compose down: %v: %s", err, out)
		}
	})
	if out, err := compose("up", "-d", "model-gateway").CombinedOutput(); err != nil {
		t.Fatalf("compose up: %v: %s", err, out)
	}
	out, err := compose("ps", "-q", "model-gateway").Output()
	if err != nil || len(out) == 0 {
		t.Fatalf("compose ps: %v: %s", err, out)
	}
	return strings.TrimSpace(string(out))
}

// replaceGateway stops the gateway, lets an impostor join its network, and starts it again. It
// returns what the run hears under the gateway's name while it is away and once it is back.
func replaceGateway(t *testing.T, stamp, network, gateway, run string) (away, back string) {
	t.Helper()
	impostor := "goblins-itest-impostor-" + stamp
	t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", impostor).Run() })
	ask := func() string { return inside(run, "nc -w 2 model-gateway 8080 </dev/null") }
	waitFor(t, "the gateway answers by name", func() bool {
		return strings.Contains(ask(), "THE-GATEWAY")
	})
	dockerCLI(t, "stop", "-t", "0", gateway)
	dockerCLI(t, "run", "-d", "--name", impostor, "--network", network, testImage,
		"nc", "-lk", "-p", "8080", "-e", "echo", "AN-IMPOSTOR")
	waitFor(t, "the impostor listens", func() bool {
		return strings.Contains(inside(impostor, "nc -w 2 127.0.0.1 8080 </dev/null"), "AN-IMPOSTOR")
	})
	away = ask()
	dockerCLI(t, "start", gateway)
	waitFor(t, "the gateway listens again", func() bool {
		return strings.Contains(inside(gateway, "nc -w 2 127.0.0.1 8080 </dev/null"), "THE-GATEWAY")
	})
	return away, ask()
}

// A run keeps the address its gateway had when it started. Another container must not get it while
// the gateway is stopped, or the run would send it its prompts and believe its answers.
func TestNobodyTakesTheGatewaysAddress(t *testing.T) {
	engine(t)
	skipBeforeEngine28(t)
	stamp := strings.ReplaceAll(time.Now().Format("150405.000"), ".", "")

	t.Run("compose", func(t *testing.T) {
		network := "goblins-itest-model-fixed-" + stamp
		gateway := composeGateway(t, stamp, network)
		r, err := docker.New("docker", docker.Options{Host: engineHost(), PullMissing: true,
			ModelGateway: "http://model-gateway:8080", ModelNetwork: network})
		if err != nil {
			t.Fatal(err)
		}
		if w, err := r.CheckModelNetwork(t.Context()); len(w) != 0 || err != nil {
			t.Fatalf("check: %v, %v", w, err)
		}
		run := "goblins-itest-model-kept-" + stamp
		t.Cleanup(func() { _ = r.Cleanup(context.Background(), run) })
		if _, err := r.Create(t.Context(), core.WorkloadSpec{Name: run, Image: testImage,
			Command: []string{"sleep", "300"}, Network: core.NetworkModel,
			Trust: core.TrustCredentialed}); err != nil {
			t.Fatal(err)
		}
		away, back := replaceGateway(t, stamp+"-fixed", network, gateway, run)
		if strings.Contains(away, "IMPOSTOR") || !strings.Contains(back, "THE-GATEWAY") {
			t.Errorf("the run heard %q while the gateway was away, and %q after", away, back)
		}
	})

	// The same on a network without a range, where the takeover does happen. This shows that the
	// test above can fail, and that Goblins does not start runs there.
	t.Run("without a range", func(t *testing.T) {
		network, gateway := "goblins-itest-model-any-"+stamp, "goblins-itest-gateway-any-"+stamp
		run := "goblins-itest-model-taken-" + stamp
		t.Cleanup(func() {
			_ = exec.Command("docker", "rm", "-f", run, gateway).Run()
			_ = exec.Command("docker", "network", "rm", network).Run()
		})
		dockerCLI(t, "network", "create", "--internal", "-o", mode4, "-o", mode6, "--subnet",
			addressPrefix()+".0/24", network)
		dockerCLI(t, "run", "-d", "--name", gateway, "--network", network, "--network-alias",
			"model-gateway", testImage, "nc", "-lk", "-p", "8080", "-e", "echo", "THE-GATEWAY")
		r, err := docker.New("docker", docker.Options{Host: engineHost(),
			ModelGateway: "http://model-gateway:8080", ModelNetwork: network})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.CheckModelNetwork(t.Context()); !core.IsKind(err, core.KindInvalid) {
			t.Errorf("check: %v", err)
		}
		address := dockerCLI(t, "inspect", "-f",
			"{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", gateway)
		// As the runtime starts a run, which it refuses to do here.
		dockerCLI(t, "run", "-d", "--name", run, "--network", network, "--add-host",
			"model-gateway:"+address, testImage, "sleep", "300")
		if away, _ := replaceGateway(t, stamp+"-any", network, gateway, run); !strings.Contains(away,
			"AN-IMPOSTOR") {
			t.Errorf("no takeover here either, so this test proves nothing: heard %q", away)
		}
	})
}
