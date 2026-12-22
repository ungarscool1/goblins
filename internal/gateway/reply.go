package gateway

import (
	"bytes"
	"encoding/json/v2"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/ungarscool1/goblins/internal/observability"
)

// usage is what a provider says a request used.
type usage struct{ input, cached, output int64 }

type usageReply struct {
	Usage *struct {
		Prompt     int64 `json:"prompt_tokens"`
		Completion int64 `json:"completion_tokens"`
		Total      int64 `json:"total_tokens"`
		Details    *struct {
			Cached int64 `json:"cached_tokens"`
		} `json:"prompt_tokens_details"`
	} `json:"usage"`
}

// maxReported is more than any request can use. A larger count is a mistake.
const maxReported = 1 << 40

// parseUsage reads the usage from an answer or one event of a stream. A report that cannot be
// true is no report, so the reservation stays counted.
func parseUsage(data []byte) *usage {
	if !bytes.Contains(data, []byte(`"usage"`)) {
		return nil
	}
	var r usageReply
	if json.Unmarshal(data, &r) != nil || r.Usage == nil {
		return nil
	}
	in, out, total := r.Usage.Prompt, r.Usage.Completion, r.Usage.Total
	for _, n := range []int64{in, out, total} {
		if n < 0 || n > maxReported {
			return nil
		}
	}
	// Some providers count hidden reasoning in the total only.
	u := usage{input: in, output: max(out, total-in)}
	if u.input+u.output == 0 {
		return nil
	}
	if d := r.Usage.Details; d != nil && d.Cached > 0 {
		u.cached = min(d.Cached, in)
	}
	return &u
}

// scrub removes the provider key from what the provider sent. A provider that repeats the key
// it was given, in an error for example, must not hand it to the workload.
func (u Upstream) scrub(b []byte) []byte {
	if u.APIKey.Empty() {
		return b
	}
	return bytes.ReplaceAll(b, []byte(u.APIKey.Reveal()), []byte("[REDACTED]"))
}

var errorCodeRE = regexp.MustCompile(`^[a-z][a-z0-9_.-]{0,63}$`)

// upstreamProblem turns a provider's error into one of ours. The status, the code and the
// text are what the client acts on, for example to shorten a conversation that is too long.
func (u Upstream) upstreamProblem(resp *http.Response, body []byte, now time.Time) (*problem,
	UpstreamError) {
	status := resp.StatusCode
	seen := UpstreamError{Status: status, RetryAt: retryAt(resp.Header, now)}
	message, code := "", ""
	var reply struct {
		Error struct {
			Message string `json:"message"`
			Type    any    `json:"type"`
			Code    any    `json:"code"`
		} `json:"error"`
	}
	if json.Unmarshal(body, &reply) == nil {
		message = observability.RedactText(string(u.scrub([]byte(reply.Error.Message))))
		for _, v := range []any{reply.Error.Type, reply.Error.Code} {
			s, _ := v.(string)
			if errorCodeRE.MatchString(s) && !u.holdsKey(s) {
				code = s
			}
		}
	}
	seen.Code = code
	switch {
	case status < 400 || status > 599:
		return refuse(http.StatusBadGateway, "upstream_unexpected",
			"the provider answered with HTTP "+strconv.Itoa(status)+", which is not accepted"), seen
	case status == http.StatusUnauthorized || status == http.StatusForbidden:
		// Providers show part of the key here, in a form of their own.
		message = "the provider refused the gateway's credentials"
	case message == "":
		message = "the provider answered with HTTP " + strconv.Itoa(status)
	}
	if code == "" {
		code = "upstream_error"
	}
	return refuse(status, code, truncate(message, 2000)), seen
}

func (u Upstream) holdsKey(s string) bool {
	return !u.APIKey.Empty() && strings.Contains(s, u.APIKey.Reveal())
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return strings.ToValidUTF8(s[:n], "") + "..."
}

// retryAt reads when to try again, as seconds or as a date.
func retryAt(h http.Header, now time.Time) *time.Time {
	v := h.Get("Retry-After")
	if n, err := strconv.Atoi(v); err == nil && n >= 0 && n <= 30*24*3600 {
		t := now.Add(time.Duration(n) * time.Second).UTC().Truncate(time.Second)
		return &t
	}
	if t, err := http.ParseTime(v); err == nil {
		t = t.UTC()
		return &t
	}
	return nil
}
