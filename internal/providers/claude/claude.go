// Package claude runs the Claude Code CLI under a subscription login or, for an agent that
// opts in, an API key (docs/adr/0011). It never falls back from one to the other.
//
// Security model (docs/adr/0004): the CLI holds credentials, so it is
// started in restricted mode, with no command-running tools and with file tools
// confined to the workspace. The adapter refuses to run a CLI that cannot do this.
package claude

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/providers"
	"github.com/ungarscool1/goblins/internal/providers/agentcli"
	rt "github.com/ungarscool1/goblins/internal/runtime"
)

const (
	typeName        = "claude-cli"
	configMount     = "/claude-config"
	maxStderr       = 64 << 10
	preflightWindow = 2 * time.Minute
)

// requiredFlags must all appear in `claude --help`; each one is load-bearing for
// the security model or for the protocol.
var requiredFlags = []string{"--restricted", "--strict-mcp-config", "--tools", "--allowedTools", "--permission-mode", "--output-format", "--resume"}

// billingEnv lists variables that could make the CLI bill an API account, or route
// around the subscription. They are unset in every subscription run, whatever the image
// or an operator's Dockerfile sets.
var billingEnv = []string{
	"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL", "CLAUDE_API_KEY",
	"CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX", "CLAUDE_CODE_USE_FOUNDRY", "CLAUDE_CODE_API_KEY_HELPER_TTL_MS",
}

// Options configures the adapter.
type Options struct {
	Image        string
	Executable   string
	ConfigVolume string
	OAuthToken   core.Secret // optional, from `claude setup-token`
	// Billing is subscription unless set. With api, runs authenticate with APIKey only, and
	// ConfigVolume holds sessions but no login.
	Billing          core.Billing
	APIKey           core.Secret
	ResourceDefaults core.Resources
	// MCPServers are tools installed in the image and allow-listed by the operator. A stage
	// gets only those it names; repository MCP configuration is ignored either way.
	MCPServers map[string]MCPServer
}

// Agent implements core.AgentProvider.
type Agent struct {
	name string
	opts Options

	mu       sync.Mutex
	verified map[string]bool
}

// New returns an agent.
func New(name string, o Options) *Agent {
	if o.Executable == "" {
		o.Executable = "claude"
	}
	if o.Billing == "" {
		o.Billing = core.BillingSubscription
	}
	if o.ConfigVolume == "" {
		o.ConfigVolume = o.defaultVolume()
	}
	return &Agent{name: name, opts: o, verified: map[string]bool{}}
}

// Register adds the adapter to a registry.
func Register(r *providers.Registry) {
	r.Register(providers.KindAgent, typeName, func(name string, deps providers.Deps, opts providers.Options) (any, error) {
		o, err := credentials(deps, opts)
		if err != nil {
			return nil, err
		}
		if opts.String("image") == "" {
			return nil, core.Errorf(core.KindInvalid, "claude.config", "image is required")
		}
		mcp, err := mcpServers(opts)
		if err != nil {
			return nil, err
		}
		o.Image, o.Executable, o.MCPServers = opts.String("image"), opts.String("executable"), mcp
		o.ResourceDefaults = core.Resources{MemoryBytes: int64(opts.Int("memory_mb", 4096)) << 20,
			CPUs: float64(opts.Int("cpus", 2)), PIDs: int64(opts.Int("pids", 512))}
		return New(name, o), nil
	})
}

// Info implements core.Provider.
func (a *Agent) Info() core.ProviderInfo {
	return core.ProviderInfo{Kind: core.ProviderAgent, Type: typeName, Name: a.name, ContractVersion: core.ContractVersion,
		Capabilities: a.caps(), Billing: a.opts.Billing}
}

// Models implements core.AgentProvider. The CLI has no way to list models, and
// aliases change over time, so the configured value is passed through unverified.
func (a *Agent) Models(context.Context) ([]core.Model, error) { return []core.Model{}, nil }

func (a *Agent) shellScript(args []string) string {
	return agentcli.Script(a.opts.clearedEnv(), append([]string{a.opts.Executable}, args...))
}

func (a *Agent) baseSpec(name string, cmd []string) core.WorkloadSpec {
	return core.WorkloadSpec{
		Name: name, Image: a.opts.Image, Command: cmd, Network: core.NetworkEgress,
		Mounts: []core.Mount{{Volume: a.opts.ConfigVolume, Target: configMount,
			Credentials: true}},
		Resources: a.opts.ResourceDefaults,
		Security:  core.SecurityProfile{ReadOnlyRoot: true},
		Trust:     core.TrustCredentialed,
		Env: map[string]string{
			"CLAUDE_CONFIG_DIR": configMount, "HOME": "/tmp", "DISABLE_AUTOUPDATER": "1",
			"CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC": "1",
		},
		Secrets: a.opts.secrets(),
	}
}

// CredentialVolumes implements core.CredentialHolder.
func (a *Agent) CredentialVolumes() []string { return []string{a.opts.ConfigVolume} }

// args builds the CLI invocation. Tool names come from the abstract policy alone,
// so neither configuration nor a repository can add a command-running tool.
func args(req core.AgentRequest, hasEffort bool) []string {
	tools := []string{"Read", "Glob", "Grep"}
	if req.Policy.WriteFiles {
		tools = append(tools, "Edit", "Write")
	}
	if req.Policy.Web {
		tools = append(tools, "WebFetch", "WebSearch")
	}
	list := strings.Join(tools, ",")
	out := []string{
		"-p", "--output-format", "stream-json", "--verbose",
		"--restricted", "--strict-mcp-config", "--disable-slash-commands",
		"--tools", list, "--allowedTools", list, "--permission-mode", "dontAsk",
	}
	if req.Model != "" {
		out = append(out, "--model", req.Model)
	}
	if req.Effort != "" && hasEffort {
		out = append(out, "--effort", req.Effort)
	}
	if req.SystemPrompt != "" {
		out = append(out, "--append-system-prompt", req.SystemPrompt)
	}
	if req.ResumeSessionID != "" {
		out = append(out, "--resume", req.ResumeSessionID)
	}
	return out
}

// Run implements core.AgentProvider.
func (a *Agent) Run(ctx context.Context, req core.AgentRequest, sink func(core.AgentEvent)) (core.AgentResult, error) {
	if req.Runtime == nil {
		return core.AgentResult{}, core.Errorf(core.KindInvalid, "claude.run", "no runtime")
	}
	if err := a.preflight(ctx, req); err != nil {
		return core.AgentResult{}, err
	}
	name := req.WorkloadName
	if name == "" {
		name = "goblins-agent-" + core.Digest(req.IdempotencyKey)[:16]
	}
	cliArgs, err := a.withTools(args(req, true), req.Tools)
	if err != nil {
		return core.AgentResult{}, err
	}
	spec := a.baseSpec(name, []string{"sh", "-c", a.shellScript(cliArgs)})
	spec.Env["GOBLINS_PROMPT"] = req.Prompt
	spec.Labels = req.Labels
	spec.Timeout = req.Timeout
	spec.WorkDir = req.WorkDir
	if req.Workspace.Volume != "" {
		w := req.Workspace
		w.ReadOnly = w.ReadOnly || !req.Policy.WriteFiles
		spec.Mounts = append(spec.Mounts, w)
	}

	defer agentcli.Cleanup(ctx, req.Runtime,
		name) // first: an error from Create does not prove nothing started
	if _, err := req.Runtime.Create(ctx, spec); err != nil {
		return core.AgentResult{}, err
	}

	parser := newStreamParser(func(e core.AgentEvent) {
		e.Text = a.opts.scrub(e.Text)
		sink(e)
	})
	parser.guard.billsKey = a.opts.billsKey()
	stderr := &rt.Tail{Max: maxStderr}
	lines := &agentcli.LineWriter{Fn: parser.line}
	logErr := req.Runtime.Logs(ctx, name, true, lines, stderr)
	lines.Flush()
	if err := ctx.Err(); err != nil {
		return core.AgentResult{SessionID: parser.session}, core.Wrap(core.KindCancelled, "claude.run", err)
	}
	if logErr != nil {
		return core.AgentResult{SessionID: parser.session}, core.Wrap(core.KindTransient, "claude.logs", logErr)
	}
	st, err := agentcli.WaitDone(ctx, req.Runtime, name)
	if err != nil {
		return core.AgentResult{SessionID: parser.session}, err
	}
	res, err := parser.finish(st, stderr.String())
	res.Output = a.opts.scrub(res.Output)
	return res, err
}

// preflight verifies once per image that the installed CLI supports every flag the
// security model depends on. This fails closed, and uses no model tokens.
func (a *Agent) preflight(ctx context.Context, req core.AgentRequest) error {
	a.mu.Lock()
	ok := a.verified[a.opts.Image]
	a.mu.Unlock()
	if ok {
		return nil
	}
	out, _, err := a.runShort(ctx, req.Runtime, "goblins-preflight-"+core.Digest(req.WorkloadName, req.IdempotencyKey)[:16], req.Labels, []string{"--help"})
	if err != nil {
		return err
	}
	var missing []string
	for _, f := range requiredFlags {
		if !strings.Contains(out, f) {
			missing = append(missing, f)
		}
	}
	if len(missing) > 0 {
		return core.Errorf(core.KindUnsupported, "claude.preflight", "the installed Claude CLI lacks required options (%s). Goblins will not run it, because these options enforce its security boundary. Upgrade the agent image", strings.Join(missing, ", "))
	}
	a.mu.Lock()
	a.verified[a.opts.Image] = true
	a.mu.Unlock()
	return nil
}

func (a *Agent) runShort(ctx context.Context, runtime core.ExecutionRuntime, name string,
	labels map[string]string, cliArgs []string) (string, core.WorkloadStatus, error) {
	spec := a.baseSpec(name, []string{"sh", "-c", a.shellScript(cliArgs)})
	spec.Timeout = preflightWindow
	spec.Labels = labels // so that a crash here leaves nothing reconciliation cannot find
	defer agentcli.Cleanup(ctx, runtime,
		name) // first: an error from Create does not prove nothing started
	if _, err := runtime.Create(ctx, spec); err != nil {
		return "", core.WorkloadStatus{}, err
	}
	out, errb := &rt.Tail{Max: maxStderr}, &rt.Tail{Max: maxStderr}
	if err := runtime.Logs(ctx, name, true, out, errb); err != nil {
		return "", core.WorkloadStatus{}, core.Wrap(core.KindTransient, "claude.short", err)
	}
	st, err := agentcli.WaitDone(ctx, runtime, name)
	if err != nil {
		return "", st, err
	}
	return rt.Combined(out.String(), errb.String()), st, nil
}

// AuthStatus implements core.AgentProvider. It runs no model call, so it can back
// health checks without spending anything. For a subscription agent, any other login is
// reported as unusable, because using it would bill an API account.
func (a *Agent) AuthStatus(ctx context.Context, runtime core.ExecutionRuntime) (core.AuthStatus,
	error) {
	name := fmt.Sprintf("goblins-auth-%s-%d", a.name, time.Now().UnixNano())
	out, st, err := a.runShort(ctx, runtime, name, nil, []string{"auth", "status", "--json"})
	if err != nil {
		return core.AuthStatus{State: core.AuthUnknown, Detail: core.UserMessage(err)}, err
	}
	hint := loginHint
	if a.opts.billsKey() {
		hint = keyHint
	}
	var res authReport
	if jerr := json.Unmarshal(firstJSONObject(out), &res); jerr != nil {
		if st.ExitCode != 0 {
			return core.AuthStatus{State: core.AuthLoginRequired, Detail: hint}, nil
		}
		return core.AuthStatus{State: core.AuthUnknown, Detail: "unreadable auth status"}, nil
	}
	if a.opts.billsKey() {
		return res.keyStatus(), nil
	}
	switch {
	case !res.LoggedIn:
		return core.AuthStatus{State: core.AuthLoginRequired, Detail: loginHint}, nil
	case !subscriptionMethod(res.AuthMethod) || (res.APIProvider != "" && res.APIProvider != "firstParty"):
		return core.AuthStatus{State: core.AuthLoginRequired, Detail: fmt.Sprintf("the CLI is logged in with %q, which is not a subscription. This agent never uses API billing. %s", res.AuthMethod, loginHint)}, nil
	}
	return core.AuthStatus{State: core.AuthOK, Detail: res.AuthMethod}, nil
}

const loginHint = "Log in on this installation: docker compose run --rm -it agent-login"

func subscriptionMethod(m string) bool {
	return m == "claude.ai" || m == "oauth_token"
}

func firstJSONObject(s string) []byte {
	i := strings.IndexByte(s, '{')
	j := strings.LastIndexByte(s, '}')
	if i < 0 || j < i {
		return nil
	}
	return []byte(s[i : j+1])
}

// streamParser turns stream-json lines into events and a final result.
type streamParser struct {
	sink      func(core.AgentEvent)
	session   string
	announced bool
	result    *resultLine
	guard     guard
	assistErr string
	resetsAt  int64
}

func newStreamParser(sink func(core.AgentEvent)) *streamParser { return &streamParser{sink: sink} }

type resultLine struct {
	Subtype        string `json:"subtype"`
	IsError        bool   `json:"is_error"`
	Result         string `json:"result"`
	SessionID      string `json:"session_id"`
	APIErrorStatus int    `json:"api_error_status"`
	NumTurns       int    `json:"num_turns"`
	// TotalCostUSD is the CLI's own estimate.
	TotalCostUSD float64 `json:"total_cost_usd"`
	Usage        struct {
		InputTokens   int64 `json:"input_tokens"`
		CacheCreation int64 `json:"cache_creation_input_tokens"`
		CacheRead     int64 `json:"cache_read_input_tokens"`
		OutputTokens  int64 `json:"output_tokens"`
	} `json:"usage"`
}

type streamLine struct {
	Type         string `json:"type"`
	Subtype      string `json:"subtype"`
	SessionID    string `json:"session_id"`
	APIKeySource string `json:"apiKeySource"`
	Error        string `json:"error"`
	RateLimit    struct {
		Status   string `json:"status"`
		ResetsAt int64  `json:"resetsAt"`
	} `json:"rate_limit_info"`
	Message struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
			Name string `json:"name"`
		} `json:"content"`
	} `json:"message"`
}

func (p *streamParser) line(raw []byte) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || raw[0] != '{' {
		return
	}
	var l streamLine
	if json.Unmarshal(raw, &l) != nil {
		return
	}
	if l.SessionID != "" {
		p.session = l.SessionID
		if !p.announced {
			p.announced = true
			p.sink(core.AgentEvent{Kind: core.AgentEventSession, SessionID: l.SessionID})
		}
	}
	switch l.Type {
	case "rate_limit_event":
		if l.RateLimit.Status != "allowed" {
			p.resetsAt = l.RateLimit.ResetsAt
		}
	case "system":
		if l.Subtype == "init" {
			p.guard.saw(l.APIKeySource)
		}
	case "assistant":
		if l.Error != "" {
			p.assistErr = l.Error
		}
		for _, c := range l.Message.Content {
			switch c.Type {
			case "text":
				p.sink(core.AgentEvent{Kind: core.AgentEventText, SessionID: p.session, Text: c.Text})
			case "tool_use":
				p.sink(core.AgentEvent{Kind: core.AgentEventTool, SessionID: p.session, Text: c.Name})
			}
		}
	case "result":
		var r resultLine
		if json.Unmarshal(raw, &r) == nil {
			p.result = &r
			if r.SessionID != "" {
				p.session = r.SessionID
			}
		}
	}
}

// apiBilled recognizes key sources that are not a subscription. The value "none"
// is what a subscription login reports.
func apiBilled(src string) bool {
	return src != "" && src != "none" && !strings.EqualFold(src, "oauth")
}

func (p *streamParser) finish(st core.WorkloadStatus, stderr string) (core.AgentResult, error) {
	res := core.AgentResult{SessionID: p.session}
	succeeded := p.result != nil && !p.result.IsError && st.ExitCode == 0
	if p.result != nil && p.guard.billsKey {
		// Whatever the run came to, it was paid for.
		res.Usage, res.EstimatedCostUSD = p.result.used(), p.result.TotalCostUSD
	}
	if err := p.guard.check(succeeded); err != nil {
		return res, err
	}
	if succeeded {
		res.Output = p.result.Result
		res.Usage = p.result.used()
		p.sink(core.AgentEvent{Kind: core.AgentEventResult, SessionID: p.session, Text: res.Output})
		return res, nil
	}
	text := p.assistErr + " " + stderr
	status := 0
	if p.result != nil {
		text = p.result.Result + " " + p.result.Subtype + " " + text
		status = p.result.APIErrorStatus
	}
	if p.resetsAt > 0 {
		text += fmt.Sprintf(" resetsAt:%d", p.resetsAt)
	}
	return res, p.classify(status, text, st)
}

func (r *resultLine) used() core.AgentUsage {
	u := r.Usage
	return core.AgentUsage{InputTokens: u.InputTokens + u.CacheCreation + u.CacheRead,
		OutputTokens: u.OutputTokens, Turns: r.NumTurns}
}

var (
	quotaPattern  = regexp.MustCompile(`(?i)usage limit|limit reached|hit your .*limit|quota|out of extra usage|billing_error`)
	ratePattern   = regexp.MustCompile(`(?i)rate[ _-]?limit|too many requests`)
	authPattern   = regexp.MustCompile(`(?i)/login|not logged in|authentication_failed|authentication failed|invalid api key|oauth token|token (has )?expired|credentials? (is|are|has|have)|unauthorized`)
	resumePattern = regexp.MustCompile(`(?i)no conversation found|session .*not found`)
)

// classify maps a failure onto workflow-relevant kinds. Messages are fixed strings
// rather than CLI output, which could contain anything.
func (p *streamParser) classify(status int, text string, st core.WorkloadStatus) error {
	words := p.guard.words()
	switch {
	case status == 401 || status == 403 || authPattern.MatchString(text):
		return core.Errorf(core.KindAuthRequired, "claude.run", "%s", words.auth)
	case quotaPattern.MatchString(text) || p.guard.outOfCredit(status, text):
		return core.WithRetryAt(core.Errorf(core.KindQuotaExhausted, "claude.run", "%s",
			words.quota), agentcli.RetryAt(text, time.Now()))
	case status == 429 || ratePattern.MatchString(text):
		return core.WithRetryAt(core.Errorf(core.KindRateLimited, "claude.run",
			"the agent was rate limited"), agentcli.RetryAt(text, time.Now()))
	case resumePattern.MatchString(text):
		return core.Errorf(core.KindNotFound, "claude.run", "the agent session can no longer be resumed")
	case st.Phase == core.WorkloadTimedOut:
		return core.Errorf(core.KindTimeout, "claude.run", "the agent run exceeded its time limit")
	case st.Phase == core.WorkloadCancelled:
		return core.Errorf(core.KindCancelled, "claude.run", "the agent run was cancelled")
	}
	return core.Errorf(core.KindTransient, "claude.run", "the agent exited unexpectedly (exit %d)", st.ExitCode)
}

func (a *Agent) caps() []core.Capability {
	caps := []core.Capability{core.CapAgentResume, core.CapAgentStreaming, core.CapAgentEffort}
	if len(a.opts.MCPServers) > 0 {
		caps = append(caps, core.CapAgentTools)
	}
	return caps
}
