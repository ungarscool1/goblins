package claude_test

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/providers"
	"github.com/ungarscool1/goblins/internal/providers/claude"
	"github.com/ungarscool1/goblins/internal/providers/contract"
	"github.com/ungarscool1/goblins/internal/providers/fake"
	"github.com/ungarscool1/goblins/internal/runtime/kubernetes"
	"github.com/ungarscool1/goblins/internal/runtime/kubernetes/fakek8s"
)

// testKey has the shape of a key and is not one.
const testKey = "sk-ant-api03-not-a-real-key-0123456789abcdefghijklmnop"

// keyAgent is billed to a key. A scenario needs a wrapper, as the adapter builds the
// environment itself; extra sets more variables, as a careless image would.
func keyAgent(t *testing.T, scenario, extra string) (*claude.Agent, *fake.ProcessRuntime) {
	t.Helper()
	exe := filepath.Join(t.TempDir(), "claude")
	script := fmt.Sprintf("#!/bin/sh\nFAKE_SCENARIO=%s %s exec %s \"$@\"\n", scenario, extra,
		filepath.Join(fakeBinDir(t), "claude"))
	if err := os.WriteFile(exe, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return claude.New("claude-api", claude.Options{Image: "img", Executable: exe,
			ConfigVolume: "config", Billing: core.BillingAPIKey, APIKey: core.NewSecret(testKey)}),
		fake.NewProcessRuntime("proc", t.TempDir(), fakeBinDir(t))
}

func TestAPIKeyContract(t *testing.T) {
	t.Parallel()
	contract.AgentProvider(t, func(t *testing.T) (core.AgentProvider, core.ExecutionRuntime, string) {
		a, rt := keyAgent(t, "ok_key", "")
		return a, rt, "echo: p"
	})
}

func TestAPIKeyIsTheOnlyCredentialOfARun(t *testing.T) {
	t.Parallel()
	a, rt := keyAgent(t, "ok_key", "")
	if _, err := a.Run(ctx, request(rt, "", "w"), func(core.AgentEvent) {}); err != nil {
		t.Fatal(err)
	}
	if got := invocations(t, rt); !strings.Contains(got, "ANTHROPIC_API_KEY=["+testKey+"]") {
		t.Fatalf("invocations:\n%s", got)
	}
	for _, spec := range rt.Specs {
		if len(spec.Secrets) != 1 || spec.Secrets["ANTHROPIC_API_KEY"].Reveal() != testKey {
			t.Fatalf("%s: secrets = %v", spec.Name, spec.Secrets)
		}
		if spec.Trust != core.TrustCredentialed {
			t.Fatalf("%s: trust = %q", spec.Name, spec.Trust)
		}
		script := strings.Join(spec.Command, " ")
		cleared, _, _ := strings.Cut(script, ";")
		for _, v := range []string{"ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL",
			"CLAUDE_CODE_OAUTH_TOKEN", "ANTHROPIC_CUSTOM_HEADERS", "ANTHROPIC_PROFILE",
			"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY"} {
			if !strings.Contains(cleared+" ", " "+v+" ") {
				t.Errorf("%s does not clear %s: %s", spec.Name, v, cleared)
			}
		}
		// Neither the pod or container definition, nor what formats a spec, shows the key.
		if strings.Contains(fmt.Sprintf("%v %+v %#v", spec.Command, spec, spec.Env), testKey) {
			t.Errorf("%s shows the key", spec.Name)
		}
	}
	if a.Info().Billing != core.BillingAPIKey {
		t.Fatalf("billing = %q", a.Info().Billing)
	}
}

// A run is kept only if the CLI says that it used this agent's own way to pay.
func TestNoRunCrossesBetweenKeyAndSubscription(t *testing.T) {
	t.Parallel()
	for _, source := range []string{"none", "oauth", "apiKeyHelper", "/login managed key"} {
		a, rt := keyAgent(t, "ok_key", fmt.Sprintf("FAKE_KEY_SOURCE=%q", source))
		res, err := a.Run(ctx, request(rt, "", "w"), func(core.AgentEvent) {})
		if !core.IsKind(err, core.KindAuthRequired) || res.Output != "" ||
			!strings.Contains(err.Error(), "instead of the configured API key") {
			t.Errorf("%s: %+v, %v", source, res, err)
		}
	}
	a, rt := keyAgent(t, "no_init", "")
	if res, err := a.Run(ctx, request(rt, "", "w"), func(core.AgentEvent) {}); err == nil ||
		res.Output != "" {
		t.Errorf("a run that never said what it used was kept: %+v", res)
	}
}

func TestKeyFailuresAreClassifiedForSomeoneWithoutALogin(t *testing.T) {
	t.Parallel()
	for scenario, want := range map[string]core.ErrorKind{
		"key_401": core.KindAuthRequired, "key_403": core.KindAuthRequired,
		"key_credit": core.KindQuotaExhausted, "key_402": core.KindQuotaExhausted,
		"key_spend_limit": core.KindQuotaExhausted, "key_429": core.KindRateLimited,
		"stderr_login": core.KindAuthRequired, "gone": core.KindNotFound,
		"crash": core.KindTransient,
	} {
		t.Run(scenario, func(t *testing.T) {
			t.Parallel()
			a, rt := keyAgent(t, scenario, "")
			res, err := a.Run(ctx, request(rt, "", "w"), func(core.AgentEvent) {})
			if !core.IsKind(err, want) {
				t.Fatalf("err = %v, want %s", err, want)
			}
			msg := strings.ToLower(core.UserMessage(err))
			if strings.Contains(msg, "log in") || strings.Contains(msg, "subscription") {
				t.Errorf("message = %q", msg)
			}
			if runs := strings.Count(invocations(t, rt), "ARGS -p"); runs != 1 {
				t.Errorf("runs = %d, want no second attempt", runs)
			}
			// A failed run was paid for too.
			if strings.HasPrefix(scenario, "key_") &&
				(res.Usage.InputTokens != 40 || res.EstimatedCostUSD != 0.5) {
				t.Errorf("usage = %+v, cost %v", res.Usage, res.EstimatedCostUSD)
			}
		})
	}
}

func TestOnlyKeyRunsReportACost(t *testing.T) {
	t.Parallel()
	a, rt := keyAgent(t, "usage", "")
	res, err := a.Run(ctx, request(rt, "", "w"), func(core.AgentEvent) {})
	if err != nil || res.EstimatedCostUSD != 0.0125 || res.Usage.InputTokens != 152 {
		t.Fatalf("result = %+v, %v", res, err)
	}
	base, subRT := setup(t, "usage")
	res, err = withScenario(t, base, "usage").Run(ctx, request(subRT, "", "w"),
		func(core.AgentEvent) {})
	if err != nil || res.EstimatedCostUSD != 0 {
		t.Fatalf("subscription result = %+v, %v", res, err)
	}
}

func TestPrintedKeyIsRemoved(t *testing.T) {
	t.Parallel()
	a, rt := keyAgent(t, "prints_key", "")
	var seen strings.Builder
	res, err := a.Run(ctx, request(rt, "", "w"), func(e core.AgentEvent) { seen.WriteString(e.Text) })
	if err != nil {
		t.Fatal(err)
	}
	if all := seen.String() + res.Output; strings.Contains(all, testKey) ||
		!strings.Contains(all, "it is [REDACTED]") {
		t.Fatalf("output = %s", all)
	}
}

func TestKeyAuthStatus(t *testing.T) {
	t.Parallel()
	for scenario, want := range map[string]core.AuthState{"ok_key": core.AuthOK,
		"other_key": core.AuthLoginRequired, "ok": core.AuthLoginRequired,
		"bedrock": core.AuthLoginRequired, "logged_out": core.AuthLoginRequired,
		"unreadable": core.AuthLoginRequired} {
		a, rt := keyAgent(t, scenario, "")
		got, err := a.AuthStatus(ctx, rt)
		if err != nil || got.State != want || strings.Contains(got.Detail, "Log in") {
			t.Errorf("%s: %+v, %v", scenario, got, err)
		}
	}
}

func TestAmbiguousBillingIsRefused(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	write := func(name, v string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(v), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	keyFile, empty := write("key", testKey+"\n"), write("empty", " \n")
	env := map[string]string{"KEY": testKey, "TOKEN": "sk-ant-oat01-not-a-real-token"}
	deps := providers.Deps{Getenv: func(k string) (string, bool) { v, ok := env[k]; return v, ok }}
	r := providers.NewRegistry()
	claude.Register(r)
	build := func(o providers.Options) (core.AgentProvider, error) {
		o["image"] = "i"
		return providers.As[core.AgentProvider](r, providers.KindAgent, "claude-cli", "c", deps, o)
	}
	for _, tc := range []struct {
		opts providers.Options
		want string
	}{
		{providers.Options{"api_key_env": "KEY"}, "billing_mode: api_key"},
		{providers.Options{"api_key_file": keyFile}, "billing_mode: api_key"},
		{providers.Options{"billing_mode": "subscription", "api_key_env": "KEY"}, "billing_mode: api_key"},
		{providers.Options{"billing_mode": "api_key"}, "needs a key"},
		{providers.Options{"billing_mode": "api_key", "api_key_env": ""}, "needs a key"},
		{providers.Options{"billing_mode": "api_key", "api_key_env": "KEY", "api_key_file": keyFile}, "not both"},
		{providers.Options{"billing_mode": "api_key", "api_key_env": "KEY", "oauth_token_env": "TOKEN"}, "oauth_token"},
		{providers.Options{"billing_mode": "api_key", "api_key_env": "KEY", "oauth_token_file": keyFile}, "oauth_token"},
		{providers.Options{"billing_mode": "api_key", "api_key_env": "KEY", "config_volume": "v"}, "session_volume"},
		{providers.Options{"billing_mode": "api_key", "api_key": testKey}, "cannot be written"},
		{providers.Options{"billing_mode": "api_key", "api_key_env": testKey}, "not a key"},
		{providers.Options{"billing_mode": "api_key", "api_key_env": "UNSET"}, "UNSET"},
		{providers.Options{"billing_mode": "api_key", "api_key_env": "TOKEN"}, "subscription token"},
		{providers.Options{"billing_mode": "api_key", "api_key_file": empty}, "empty"},
		{providers.Options{"billing_mode": "api", "api_key_env": "KEY"}, "must be subscription"},
		{providers.Options{"billing_mode": "none"}, "local ones"},
		{providers.Options{"billing_mode": true, "api_key_env": "KEY"}, "must be subscription"},
		{providers.Options{"billing_mode": nil}, "must be subscription"},
		{providers.Options{"session_volume": "v"}, "billing_mode: api_key"},
	} {
		_, err := build(tc.opts)
		if !core.IsKind(err, core.KindInvalid) || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%v: %v", tc.opts, err)
		}
		if err != nil && strings.Contains(err.Error(), testKey) {
			t.Errorf("the message shows the key: %v", err)
		}
	}
	for _, o := range []providers.Options{{"billing_mode": "api_key", "api_key_env": "KEY"},
		{"billing_mode": "api_key", "api_key_file": keyFile}} {
		a, err := build(o)
		if err != nil || a.Info().Billing != core.BillingAPIKey {
			t.Fatalf("%v: %v", o, err)
		}
		vols := a.(core.CredentialHolder).CredentialVolumes()
		if len(vols) != 1 || vols[0] != "goblins-claude-sessions" {
			t.Errorf("volumes = %v, want no login volume", vols)
		}
	}
	for _, o := range []providers.Options{{}, {"billing_mode": "subscription"}} {
		a, err := build(o)
		if err != nil || a.Info().Billing != core.BillingSubscription ||
			a.(core.CredentialHolder).CredentialVolumes()[0] != "goblins-claude-config" {
			t.Fatalf("%v: %v", o, err)
		}
	}
}

// snapshot keeps what the cluster held while each pod ran.
type snapshot struct {
	core.ExecutionRuntime
	srv           *fakek8s.Server
	pods, secrets string
}

func (s *snapshot) Create(ctx context.Context, w core.WorkloadSpec) (core.WorkloadStatus, error) {
	st, err := s.ExecutionRuntime.Create(ctx, w)
	s.pods += fmt.Sprint(s.srv.Objects("pods"))
	s.secrets += fmt.Sprint(s.srv.Objects("secrets"))
	return st, err
}

func TestKeyIsASecretReferenceOnKubernetes(t *testing.T) {
	t.Parallel()
	srv := fakek8s.New("work", "cluster-token")
	t.Cleanup(srv.Close)
	srv.Behavior = func(p fakek8s.Object) fakek8s.Result {
		if strings.Contains(fmt.Sprint(p), "--help") {
			return fakek8s.Result{Stdout: "--restricted --strict-mcp-config --tools --allowedTools " +
				"--permission-mode --output-format --resume\n"}
		}
		return fakek8s.Result{Stdout: `{"type":"system","subtype":"init","session_id":"s",` +
			`"apiKeySource":"ANTHROPIC_API_KEY"}` + "\n" +
			`{"type":"result","subtype":"success","result":"done","session_id":"s"}` + "\n"}
	}
	k8s, err := kubernetes.New("k8s", kubernetes.Options{Namespace: "work", NetworkPolicies: true,
		Client:   kubernetes.ClientOptions{URL: srv.URL, Token: core.NewSecret("cluster-token")},
		Defaults: core.Resources{MemoryBytes: 1 << 30, CPUs: 1}})
	if err != nil {
		t.Fatal(err)
	}
	rt := &snapshot{ExecutionRuntime: k8s, srv: srv}
	a := claude.New("api", claude.Options{Image: "img", Billing: core.BillingAPIKey,
		APIKey: core.NewSecret(testKey)})
	res, err := a.Run(ctx, request(rt, "", "w"), func(core.AgentEvent) {})
	if err != nil || res.Output != "done" {
		t.Fatalf("result = %+v, %v (refused: %v)", res, err, srv.Refused)
	}
	if strings.Contains(rt.pods, testKey) || !strings.Contains(rt.pods, "secretKeyRef") {
		t.Fatalf("pods = %s", rt.pods)
	}
	if !strings.Contains(rt.secrets, testKey) {
		t.Fatal("the key is not in the pod's secret")
	}
	if left := srv.Objects("secrets"); len(left) != 0 {
		t.Fatalf("secrets left: %d", len(left))
	}
}
