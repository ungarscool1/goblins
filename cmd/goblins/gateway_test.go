package main

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"
)

// lockedBuffer is a log written by the command while the test reads it.
type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func gatewayConfig(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for name, data := range map[string]string{
		"run": strings.Repeat("r", 32), "key": "CanaryBillableKey",
		"gateway.yaml": "run_token_key_file: " + dir + "/run\nupstreams:\n" +
			"  up: {base_url: 'https://api.example.com/v1', api_key_file: " + dir +
			"/key, models: [m]}\n",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(dir, "gateway.yaml")
}

func TestModelGatewayServesUntilStopped(t *testing.T) {
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	var log lockedBuffer
	ended := make(chan error, 1)
	go func() {
		ended <- run(ctx, []string{"model-gateway", "--config", gatewayConfig(t),
			"--listen", "127.0.0.1:0", "--canary-listen", "127.0.0.1:0"}, io.Discard, &log)
	}()
	ports := regexp.MustCompile(`"listen":"([^"]+)","canary":"([^"]+)"`)
	var m []string
	for i := 0; m == nil && i < 500; i++ {
		time.Sleep(10 * time.Millisecond)
		m = ports.FindStringSubmatch(log.String())
	}
	if m == nil {
		t.Fatalf("not listening: %s", log.String())
	}
	resp, err := http.Post("http://"+m[1]+"/v1/chat/completions", "application/json", nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("without a token: %d", resp.StatusCode)
	}
	c, err := net.Dial("tcp", m[2])
	if err != nil {
		t.Fatalf("canary: %v", err)
	}
	_ = c.Close()
	stop()
	if err := <-ended; err != nil {
		t.Error(err)
	}
	if strings.Contains(log.String(), "CanaryBillableKey") {
		t.Errorf("the log holds the key: %s", log.String())
	}
}

func TestModelGatewayNeedsItsConfiguration(t *testing.T) {
	for _, args := range [][]string{{"model-gateway"},
		{"model-gateway", "--config", "/does/not/exist"}} {
		if err := run(context.Background(), args, io.Discard, io.Discard); err == nil {
			t.Errorf("%v accepted", args)
		}
	}
}

// A workload that cannot reach the canary takes its network policy to be in force. If the
// canary is what failed, that is wrong, so the gateway goes down with it.
func TestModelGatewayStopsWithoutItsCanary(t *testing.T) {
	var lns [2]net.Listener
	for i := range lns {
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		lns[i] = ln
	}
	_ = lns[1].Close()
	err := serveGateway(context.Background(), http.NotFoundHandler(), lns[0], lns[1],
		slog.New(slog.DiscardHandler))
	if err == nil {
		t.Error("stopped without an error")
	}
	if _, err := net.Dial("tcp", lns[0].Addr().String()); err == nil {
		t.Error("the main port is still open")
	}
}
