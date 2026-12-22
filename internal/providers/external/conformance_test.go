package external_test

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/providers"
	"github.com/ungarscool1/goblins/internal/providers/contract"
	"github.com/ungarscool1/goblins/internal/providers/external"
	"github.com/ungarscool1/goblins/sdk/protocol"
)

var exampleOnce = sync.OnceValues(func() (string, error) {
	dir, err := os.MkdirTemp("", "goblins-example-*")
	if err != nil {
		return "", err
	}
	bin := filepath.Join(dir, "file-provider")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	cmd.Dir = "../../../examples/external-provider"
	cmd.Stderr = os.Stderr
	return bin, cmd.Run()
})

// example builds the example provider, which is a module of its own.
func example(t *testing.T) string {
	t.Helper()
	bin, err := exampleOnce()
	if err != nil {
		t.Fatalf("the example does not build: %v", err)
	}
	return bin
}

func build[T core.Provider](t *testing.T, kind providers.Kind, opts providers.Options) (T, error) {
	t.Helper()
	r := providers.NewRegistry()
	external.Register(r)
	deps := providers.Deps{Getenv: func(k string) (string, bool) {
		v, ok := map[string]string{"HOOK": "hook-secret", "OTHER": "other-secret"}[k]
		return v, ok
	}}
	p, err := providers.As[T](r, kind, "external", "x", deps, opts)
	if err == nil {
		t.Cleanup(func() { _ = any(p).(io.Closer).Close() })
	}
	return p, err
}

func mustBuild[T core.Provider](t *testing.T, kind providers.Kind, opts providers.Options) T {
	t.Helper()
	p, err := build[T](t, kind, opts)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// file edits the example's file the way its users would.
type file struct {
	t    *testing.T
	path string
}

func (f file) edit(change func(m map[string]any)) {
	f.t.Helper()
	m := map[string]any{}
	if data, err := os.ReadFile(f.path); err == nil {
		if err := json.Unmarshal(data, &m); err != nil {
			f.t.Fatal(err)
		}
	}
	change(m)
	data, err := json.Marshal(m)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(f.path, data, 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f file) add(key string, v any) int {
	n := 0
	f.edit(func(m map[string]any) {
		list, _ := m[key].([]any)
		n = len(list) + 1
		m[key] = append(list, v)
	})
	return n
}

var alice = map[string]any{"id": "alice", "login": "alice", "type": "human"}

func (f file) issue(id, title, body string) core.IssueRef {
	now := time.Now().UTC()
	f.add("issues", map[string]any{"ref": map[string]any{"container": "OPS", "id": id},
		"title": title, "body": body, "open": true, "author": alice, "created_at": now,
		"updated_at": now})
	return core.IssueRef{Container: "OPS", ExternalID: id}
}

func trackerHarness(t *testing.T, allow ...any) contract.TrackerHarness {
	f := file{t, filepath.Join(t.TempDir(), "tickets.json")}
	tr := mustBuild[core.IssueTracker](t, providers.KindTracker, providers.Options{
		"command": example(t), "containers": []any{"OPS"}, "allow": allow,
		"settings": map[string]any{"file": f.path}})
	return contract.TrackerHarness{Tracker: tr, Container: "OPS",
		Seed: func(_ *testing.T, title, body string) core.IssueRef {
			return f.issue("1", title, body)
		},
		SeedComment: func(_ *testing.T, ref core.IssueRef, login, body string) core.Comment {
			c := core.Comment{ID: "h" + strconv.Itoa(time.Now().Nanosecond()), Body: body}
			f.add("comments", map[string]any{"id": c.ID, "body": body,
				"issue":      map[string]any{"container": "OPS", "id": ref.ExternalID},
				"author":     map[string]any{"id": login, "login": login, "type": "human"},
				"created_at": time.Now().UTC(), "updated_at": time.Now().UTC()})
			return c
		},
		Grant: func(_ *testing.T, login string, p core.Permission) {
			f.edit(func(m map[string]any) { m["permissions"] = map[string]any{login: p.String()} })
		},
	}
}

func TestExampleTracker(t *testing.T) {
	contract.IssueTracker(t, func(t *testing.T) contract.TrackerHarness {
		h := trackerHarness(t, protocol.CapCommentWrite, protocol.CapCommentEdit,
			protocol.CapLabels, protocol.CapTransitions, protocol.CapPermissions)
		if n := len(h.Tracker.Info().Capabilities); n != 5 {
			t.Fatalf("%d effective capabilities, want 5", n)
		}
		return h
	})
}

// What the operator did not allow does not exist, whatever the provider offers.
func TestExampleTrackerIsReadOnlyByDefault(t *testing.T) {
	contract.IssueTracker(t, func(t *testing.T) contract.TrackerHarness {
		h := trackerHarness(t)
		if caps := h.Tracker.Info().Capabilities; len(caps) != 0 {
			t.Fatalf("effective capabilities = %v", caps)
		}
		return h
	})
}

func TestExampleEventSource(t *testing.T) {
	contract.EventSource(t, func(t *testing.T) contract.EventSourceHarness {
		f := file{t, filepath.Join(t.TempDir(), "tickets.json")}
		f.issue("1", "T", "B")
		src := mustBuild[core.EventSource](t, providers.KindEventSource, providers.Options{
			"command": example(t), "containers": []any{"OPS"},
			"allow":    []any{protocol.CapPoll, protocol.CapWebhook},
			"settings": map[string]any{"file": f.path},
			"secrets":  []any{map[string]any{"name": "WEBHOOK_SECRET", "env": "HOOK"}}})
		body := []byte(`{"container":"OPS","id":"1"}`)
		sign := func(secret string) map[string][]string {
			mac := hmac.New(sha256.New, []byte(secret))
			mac.Write(body)
			return map[string][]string{"X-Signature": {hex.EncodeToString(mac.Sum(nil))}}
		}
		return contract.EventSourceHarness{Container: "OPS", Source: src,
			Valid:  core.WebhookRequest{Headers: sign("hook-secret"), Body: body},
			Forged: core.WebhookRequest{Headers: sign("guess"), Body: body},
			Emit:   func(*testing.T) { f.issue("2", "T2", "B2") }}
	})
}

func TestExampleNotification(t *testing.T) {
	f := file{t, filepath.Join(t.TempDir(), "notes.json")}
	contract.Notification(t, mustBuild[core.NotificationProvider](t, providers.KindNotification,
		providers.Options{"command": example(t), "settings": map[string]any{"file": f.path}}))
	f.edit(func(m map[string]any) {
		if n := len(m["notifications"].([]any)); n != 1 {
			t.Fatalf("%d notifications after a retry, want 1", n)
		}
	})
}
