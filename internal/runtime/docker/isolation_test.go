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
	const v27 = `{"ApiVersion":"1.47"}`
	const v28 = `{"ApiVersion":"1.48"}`
	const plain = `"Driver":"bridge","Internal":true`
	const options = `"Options":{"` + gatewayMode4 + `":"isolated"`
	cases := []struct {
		name, version, existing string
		isolated                bool
		warning, driver         string
		kind                    core.ErrorKind
	}{
		{name: "engine 28", version: v28, isolated: true},
		{name: "later engine", version: `{"ApiVersion":"2.0"}`, isolated: true},
		{name: "engine 27", version: v27, warning: warnOldEngine},
		{name: "version refused", warning: warnOldEngine},
		{name: "existing, plain", version: v28, existing: `{` + plain + `}`,
			isolated: true, warning: warnNotIsolated},
		{name: "existing, isolated", version: v28, existing: `{` + plain + `,` + options + `}}`,
			isolated: true},
		{name: "existing, IPv6 open", version: v28,
			existing: `{` + plain + `,"EnableIPv6":true,` + options + `}}`, isolated: true,
			warning: warnNotIsolated},
		{name: "existing, option ignored by the engine", version: `{"ApiVersion":"1.45"}`,
			existing: `{` + plain + `,` + options + `}}`, warning: warnOldEngine},
		{name: "existing, macvlan", version: v28, existing: `{"Driver":"macvlan","Internal":true}`,
			isolated: true, warning: warnUnverified, driver: "macvlan"},
		{name: "existing, overlay with the option", version: v28,
			existing: `{"Driver":"overlay","Internal":true,` + options + `}}`,
			isolated: true, warning: warnUnverified, driver: "overlay"},
		{name: "existing, unknown driver", version: v28,
			existing: `{"Driver":"some-plugin","Internal":true}`,
			isolated: true, warning: warnUnverified, driver: "some-plugin"},
		{name: "existing, no driver", version: v28, existing: `{"Internal":true}`,
			isolated: true, warning: warnUnverified, driver: `""`},
		{name: "existing, macvlan on engine 27", version: v27,
			existing: `{"Driver":"macvlan","Internal":true}`,
			warning:  warnUnverified, driver: "macvlan"},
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
			checkWarning(t, log.String(), tc.warning, tc.driver)
		})
	}
}

// checkWarning wants exactly the given message, or no log at all, so that a network never gets two.
func checkWarning(t *testing.T, log, message, driver string) {
	t.Helper()
	lines := strings.Count(log, "\n")
	if message == "" {
		if lines != 0 {
			t.Errorf("unexpected log: %s", log)
		}
		return
	}
	if lines != 1 || !strings.Contains(log, `msg="`+message+`" network=n`) {
		t.Errorf("want only %q, got: %s", message, log)
	}
	if strings.Contains(log, "driver=") != (driver != "") ||
		!strings.HasSuffix(log, "driver="+driver+"\n") && driver != "" {
		t.Errorf("want driver %q, got: %s", driver, log)
	}
}
