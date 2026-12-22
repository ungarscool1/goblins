package runtoken

import (
	"encoding/base64"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/observability"
)

var (
	start = time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	key   = core.NewSecret(strings.Repeat("k", 32))
)

func claims() Claims {
	return Claims{Run: "task-1/plan.2", Upstream: "up", Models: []string{"m1", "m2"},
		IssuedAt: start, ExpiresAt: start.Add(time.Hour), MaxRunTokens: 1000,
		MaxOutputTokens: 100, MaxInFlight: 1}
}

func mustSign(t *testing.T, k core.Secret, c Claims) string {
	t.Helper()
	tok, err := Sign(k, c)
	if err != nil {
		t.Fatal(err)
	}
	return tok.Reveal()
}

func at(d time.Duration) Verifier {
	return Verifier{Key: key, NotBefore: start.Add(-time.Minute),
		Now: func() time.Time { return start.Add(d) }}
}

func TestTokenCarriesItsClaims(t *testing.T) {
	got, err := at(0).Verify(mustSign(t, key, claims()))
	if err != nil {
		t.Fatal(err)
	}
	got.IssuedAt, got.ExpiresAt = got.IssuedAt.UTC(), got.ExpiresAt.UTC()
	if !reflect.DeepEqual(got, claims()) {
		t.Fatalf("got %+v", got)
	}
}

func TestAlteredAndForeignTokensAreRefused(t *testing.T) {
	good := mustSign(t, key, claims())
	for i := range len(good) {
		b := []byte(good)
		if b[i] == 'A' {
			b[i] = 'B'
		} else {
			b[i] = 'A'
		}
		if _, err := at(0).Verify(string(b)); !errors.Is(err, ErrInvalid) {
			t.Fatalf("character %d altered: %v", i, err)
		}
	}
	raw, _ := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(good, prefix))
	richer := strings.Replace(string(raw), `"max_run_tokens":1000`, `"max_run_tokens":9000`, 1)
	for name, tok := range map[string]string{
		"empty":        "",
		"prefix only":  prefix,
		"other key":    mustSign(t, core.NewSecret(strings.Repeat("x", 32)), claims()),
		"raised limit": prefix + base64.RawURLEncoding.EncodeToString([]byte(richer)),
		"no signature": prefix + base64.RawURLEncoding.EncodeToString(raw[32:]),
		"extended":     good + "AAAA",
		"huge":         good + strings.Repeat("A", maxToken),
	} {
		if _, err := at(0).Verify(tok); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := (Verifier{}).Verify(good); !errors.Is(err, ErrInvalid) {
		t.Errorf("a verifier without a key accepted a token: %v", err)
	}
}

func TestTimes(t *testing.T) {
	tok := mustSign(t, key, claims())
	for d, want := range map[time.Duration]error{
		-Skew - time.Second:            ErrFuture,
		-Skew:                          nil,
		time.Hour + Skew:               nil,
		time.Hour + Skew + time.Second: ErrExpired,
	} {
		if _, err := at(d).Verify(tok); !errors.Is(err, want) {
			t.Errorf("at %s: %v, want %v", d, err, want)
		}
	}
	v := at(0)
	v.NotBefore = start.Add(time.Millisecond)
	if _, err := v.Verify(tok); !errors.Is(err, ErrOld) {
		t.Errorf("signed before the start: %v", err)
	}
}

func TestSignRefusesIncompleteClaims(t *testing.T) {
	for name, change := range map[string]func(*Claims){
		"no run":         func(c *Claims) { c.Run = "" },
		"run with space": func(c *Claims) { c.Run = "a b" },
		"no upstream":    func(c *Claims) { c.Upstream = "" },
		"no models":      func(c *Claims) { c.Models = nil },
		"empty model":    func(c *Claims) { c.Models = []string{""} },
		"no expiry":      func(c *Claims) { c.ExpiresAt = time.Time{} },
		"negative limit": func(c *Claims) { c.MaxRunTokens = -1 },
		"huge limit":     func(c *Claims) { c.MaxRunTokens = maxTokens + 1 },
		"no output":      func(c *Claims) { c.MaxOutputTokens = 0 },
		"no in flight":   func(c *Claims) { c.MaxInFlight = 0 },
	} {
		c := claims()
		change(&c)
		if _, err := Sign(key, c); core.KindOf(err) != core.KindInvalid {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := Sign(core.NewSecret("short"), claims()); err == nil {
		t.Error("signed with a short key")
	}
}

func TestReadKey(t *testing.T) {
	path := filepath.Join(t.TempDir(), "key")
	if _, err := ReadKey(path); err == nil {
		t.Error("read a missing file")
	}
	if err := os.WriteFile(path, []byte("tiny\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadKey(path); err == nil || strings.Contains(err.Error(), "tiny") {
		t.Errorf("short key: %v", err)
	}
	if err := os.WriteFile(path, []byte(key.Reveal()+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := ReadKey(path); err != nil || got.Reveal() != key.Reveal() {
		t.Errorf("read key: %v", err)
	}
}

// A token that ends up in free text is removed whole, not left without its first part only.
func TestTheLoggerRedactsTokens(t *testing.T) {
	tok := mustSign(t, key, claims())
	got := observability.RedactText("failed with " + tok + " today")
	if len(got) > len("failed with [REDACTED]- today") {
		t.Errorf("redacted to %q", got)
	}
}
