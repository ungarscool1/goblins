package driver

import (
	"context"
	"encoding/json/v2"
	"io"
	"net/http"
	"time"

	"github.com/ungarscool1/goblins/internal/core"
)

// report is the part of the model gateway's usage report that explains a refusal.
type report struct {
	LimitReached  bool `json:"limit_reached"`
	UpstreamError *struct {
		Status  int        `json:"status"`
		RetryAt *time.Time `json:"retry_at"`
	} `json:"upstream_error"`
}

func (r report) retryAt() time.Time {
	if r.UpstreamError == nil || r.UpstreamError.RetryAt == nil {
		return time.Time{}
	}
	return *r.UpstreamError.RetryAt
}

// gatewayTimeout is short: the gateway answers this from memory.
const gatewayTimeout = 15 * time.Second

// ask reads the run's report, which also shows that the gateway is there and takes the token.
func (c Config) ask(ctx context.Context) (report, error) {
	limited, cancel := context.WithTimeout(ctx, gatewayTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(limited, http.MethodGet, c.Gateway+"/goblins/v1/usage", nil)
	if err != nil {
		return report{}, core.Errorf(core.KindInvalid, op, "the model gateway's address is not valid")
	}
	req.Header.Set("Authorization", "Bearer "+c.Token.Reveal())
	res, err := direct.Do(req)
	if ctx.Err() != nil {
		return report{}, context.Cause(ctx)
	}
	if err != nil {
		return report{}, core.Errorf(core.KindTransient, op, "the model gateway cannot be reached: %v",
			err)
	}
	defer func() { _ = res.Body.Close() }()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized:
		return report{}, core.Errorf(core.KindUnauthorized, op,
			"the model gateway rejects this run's token")
	default:
		return report{}, core.Errorf(core.KindTransient, op, "the model gateway answered %d",
			res.StatusCode)
	}
	var r report
	b, err := io.ReadAll(io.LimitReader(res.Body, 1<<20))
	if err == nil {
		err = json.Unmarshal(b, &r)
	}
	if err != nil {
		return report{}, core.Errorf(core.KindTransient, op, "the model gateway's report is not valid")
	}
	return r, nil
}

// direct ignores proxy settings and redirects, so the token goes to the gateway and nowhere else.
var direct = &http.Client{Transport: &http.Transport{},
	CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
