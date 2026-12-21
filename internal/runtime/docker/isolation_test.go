package docker

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strings"
	"testing"

	"github.com/ungarscool1/goblins/internal/core"
)

type createdNetwork struct {
	Internal bool
	Options  map[string]string
}

// networkHandler is an engine that refuses to tell an empty version, and has a network already
// unless existing is empty.
func networkHandler(version, existing string, created *createdNetwork) http.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request) {
		switch {
		case req.URL.Path == "/version" && version == "":
			w.WriteHeader(http.StatusForbidden)
		case req.URL.Path == "/version":
			_, _ = io.WriteString(w, version)
		case req.URL.Path == "/networks/create":
			_ = json.NewDecoder(req.Body).Decode(created)
			if existing != "" {
				w.WriteHeader(http.StatusConflict)
			}
		default:
			_, _ = io.WriteString(w, existing)
		}
	}
}

func TestInternalNetworksAreIsolatedWhereTheEngineCan(t *testing.T) {
	const v28 = `{"ApiVersion":"1.48"}`
	const plain = `"Driver":"bridge","Internal":true`
	const options = `"Options":{"` + gatewayMode4 + `":"isolated"`
	cases := []struct {
		name, version, existing string
		isolated, warns         bool
		kind                    core.ErrorKind
	}{
		{name: "engine 28", version: v28, isolated: true},
		{name: "later engine", version: `{"ApiVersion":"2.0"}`, isolated: true},
		{name: "engine 27", version: `{"ApiVersion":"1.47"}`, warns: true},
		{name: "version refused", warns: true},
		{name: "existing, plain", version: v28, existing: `{` + plain + `}`,
			isolated: true, warns: true},
		{name: "existing, isolated", version: v28, existing: `{` + plain + `,` + options + `}}`,
			isolated: true},
		{name: "existing, IPv6 open", version: v28,
			existing: `{` + plain + `,"EnableIPv6":true,` + options + `}}`, isolated: true, warns: true},
		{name: "existing, option ignored by the engine", version: `{"ApiVersion":"1.45"}`,
			existing: `{` + plain + `,` + options + `}}`, warns: true},
		{name: "existing, not a bridge", version: v28,
			existing: `{"Driver":"macvlan","Internal":true}`, isolated: true},
		{name: "existing, not internal", version: v28,
			existing: `{"Driver":"bridge","Internal":false}`, isolated: true, kind: core.KindInvalid},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var created createdNetwork
			r := engineStub(t, networkHandler(tc.version, tc.existing, &created))
			var log bytes.Buffer
			r.opts.Log = slog.New(slog.NewTextHandler(&log, nil))
			err := r.ensureInternal(t.Context(), "n", nil)
			if tc.kind == "" && err != nil || tc.kind != "" && !core.IsKind(err, tc.kind) {
				t.Fatalf("err = %v", err)
			}
			both := created.Options[gatewayMode4] == isolated && created.Options[gatewayMode6] == isolated
			if !created.Internal || both != tc.isolated {
				t.Errorf("created %+v", created)
			}
			warned := strings.Contains(log.String(), "can reach services on the Docker host")
			if warned != tc.warns {
				t.Errorf("warned = %v: %s", warned, log.String())
			}
		})
	}
}
