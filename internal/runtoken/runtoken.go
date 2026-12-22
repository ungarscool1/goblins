// Package runtoken makes and checks the short-lived tokens an agent run uses with the model
// gateway in place of a provider's API key (ADR 0010). The orchestrator signs them and the
// gateway verifies them, with a key both read from a file. A workload only ever holds a token.
package runtoken

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json/v2"
	"errors"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/ungarscool1/goblins/internal/core"
)

// Skew is how far apart the clocks of the orchestrator and the gateway may be.
const Skew = 5 * time.Second

const (
	// prefix makes a token recognizable, and gives it a shape the logger redacts as a whole.
	prefix = "goblins_run1_"
	// purpose keeps a signature made with the same key for anything else from passing here.
	purpose     = "goblins model gateway run token v1\x00"
	minKeyBytes = 32
	maxToken    = 8 << 10
	// maxTokens keeps sums of limits and counts far from overflowing.
	maxTokens = 1 << 40
)

// Claims is what a token lets one run do.
type Claims struct {
	// Run identifies the run whose use is counted. It must be unique per attempt. Tokens that
	// name the same run share one count.
	Run string
	// Upstream is the only upstream the token works with.
	Upstream string
	// Models are the models the run may ask for, among those the upstream allows.
	Models []string
	// IssuedAt and ExpiresAt keep milliseconds.
	IssuedAt  time.Time
	ExpiresAt time.Time
	// MaxRunTokens limits the whole run. Zero means no limit, which the gateway accepts only
	// for an upstream without an API key.
	MaxRunTokens int64
	// MaxOutputTokens limits the answer to each request.
	MaxOutputTokens int64
	// MaxInFlight is how many requests may be with the provider at once.
	MaxInFlight int
}

// payload is Claims as signed.
type payload struct {
	Run             string   `json:"run"`
	Upstream        string   `json:"upstream"`
	Models          []string `json:"models"`
	IssuedAt        int64    `json:"iat_ms"`
	ExpiresAt       int64    `json:"exp_ms"`
	MaxRunTokens    int64    `json:"max_run_tokens"`
	MaxOutputTokens int64    `json:"max_output_tokens"`
	MaxInFlight     int      `json:"max_in_flight"`
}

// Reasons a token is refused. None says anything about the key or the token's content.
var (
	ErrInvalid = errors.New("the run token is missing, malformed or not signed by this installation")
	ErrExpired = errors.New("the run token has expired")
	ErrFuture  = errors.New("the run token is dated in the future: check the clocks")
	ErrOld     = errors.New("the run token was signed before the gateway started, or as it did")
)

// Runs appear in logs, so they hold nothing that could be mistaken for anything else.
var runRE = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/-]{0,199}$`)

func (c Claims) check() error {
	bad := func(why string) error { return core.Errorf(core.KindInvalid, "runtoken", "%s", why) }
	switch {
	case !runRE.MatchString(c.Run):
		return bad("the run needs a name of letters, digits and . _ : / -")
	case c.Upstream == "":
		return bad("an upstream is required")
	case len(c.Models) == 0 || slices.Contains(c.Models, ""):
		return bad("at least one model is required, and none may be empty")
	case !c.ExpiresAt.After(c.IssuedAt):
		return bad("the expiry must be after the time of signing")
	case c.MaxRunTokens < 0 || c.MaxRunTokens > maxTokens:
		return bad("max_run_tokens is out of range")
	case c.MaxOutputTokens < 1 || c.MaxOutputTokens > maxTokens:
		return bad("max_output_tokens is out of range")
	case c.MaxInFlight < 1:
		return bad("max_in_flight must be at least 1")
	}
	return nil
}

// ReadKey reads a signing key. Both sides must use it, so that they trim the file alike.
func ReadKey(path string) (core.Secret, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return core.Secret{}, core.Errorf(core.KindInvalid, "runtoken.key",
			"cannot read the run token key file")
	}
	key := core.NewSecret(strings.TrimSpace(string(data)))
	return key, checkKey(key)
}

func checkKey(key core.Secret) error {
	if len(key.Reveal()) < minKeyBytes {
		return core.Errorf(core.KindInvalid, "runtoken.key",
			"the run token key must have at least %d characters, chosen at random", minKeyBytes)
	}
	return nil
}

func sign(key core.Secret, body []byte) []byte {
	mac := hmac.New(sha256.New, []byte(key.Reveal()))
	mac.Write([]byte(purpose))
	mac.Write(body)
	return mac.Sum(nil)
}

// Sign makes a token. It is a credential: hand it to the run it names and nothing else.
func Sign(key core.Secret, c Claims) (core.Secret, error) {
	if err := errors.Join(checkKey(key), c.check()); err != nil {
		return core.Secret{}, err
	}
	body, err := json.Marshal(payload{Run: c.Run, Upstream: c.Upstream, Models: c.Models,
		IssuedAt: c.IssuedAt.UnixMilli(), ExpiresAt: c.ExpiresAt.UnixMilli(),
		MaxRunTokens: c.MaxRunTokens, MaxOutputTokens: c.MaxOutputTokens,
		MaxInFlight: c.MaxInFlight})
	if err != nil {
		return core.Secret{}, core.Wrap(core.KindInvalid, "runtoken.sign", err)
	}
	token := prefix + base64.RawURLEncoding.EncodeToString(append(sign(key, body), body...))
	if len(token) > maxToken {
		return core.Secret{}, core.Errorf(core.KindInvalid, "runtoken.sign",
			"too many models for one token")
	}
	return core.NewSecret(token), nil
}

// Verifier checks tokens.
type Verifier struct {
	Key core.Secret
	// NotBefore refuses tokens signed earlier. What a run used is counted in memory, so a
	// token from before a restart would start over with a full limit.
	NotBefore time.Time
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

// Verify returns what a token allows, or one of the Err values.
func (v Verifier) Verify(token string) (Claims, error) {
	rest, ok := strings.CutPrefix(token, prefix)
	if !ok || len(token) > maxToken || checkKey(v.Key) != nil {
		return Claims{}, ErrInvalid
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(rest)
	if err != nil || len(raw) <= sha256.Size {
		return Claims{}, ErrInvalid
	}
	mac, body := raw[:sha256.Size], raw[sha256.Size:]
	if !hmac.Equal(mac, sign(v.Key, body)) {
		return Claims{}, ErrInvalid
	}
	var p payload
	if err := json.Unmarshal(body, &p, json.RejectUnknownMembers(true)); err != nil {
		return Claims{}, ErrInvalid
	}
	c := Claims{Run: p.Run, Upstream: p.Upstream, Models: p.Models,
		IssuedAt: time.UnixMilli(p.IssuedAt), ExpiresAt: time.UnixMilli(p.ExpiresAt),
		MaxRunTokens: p.MaxRunTokens, MaxOutputTokens: p.MaxOutputTokens,
		MaxInFlight: p.MaxInFlight}
	if c.check() != nil {
		return Claims{}, ErrInvalid
	}
	return c, v.checkTime(c)
}

func (v Verifier) checkTime(c Claims) error {
	now := time.Now()
	if v.Now != nil {
		now = v.Now()
	}
	switch {
	case now.After(c.ExpiresAt.Add(Skew)):
		return ErrExpired
	case c.IssuedAt.After(now.Add(Skew)):
		return ErrFuture
	case c.IssuedAt.Before(v.NotBefore):
		return ErrOld
	}
	return nil
}
