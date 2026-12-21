package claude

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/providers"
)

// An API key is used only by an agent that says `billing_mode: api_key` and names one (ADR 0011).
// The guards of the other agents do not change: they still refuse any key.

const (
	keyEnv               = "ANTHROPIC_API_KEY"
	defaultLoginVolume   = "goblins-claude-config"
	defaultSessionVolume = "goblins-claude-sessions"
	keyHint              = "Check the key that api_key_env or api_key_file names, and restart Goblins if you replace it"
)

// apiModeEnv lists what could replace the configured key, or send it somewhere else than
// Anthropic. It is unset in every run of an agent billed to a key.
var apiModeEnv = []string{
	"ANTHROPIC_AUTH_TOKEN", "ANTHROPIC_BASE_URL", "ANTHROPIC_CUSTOM_HEADERS", "ANTHROPIC_PROFILE",
	"ANTHROPIC_CONFIG_DIR", "ANTHROPIC_FEDERATION_RULE_ID", "CLAUDE_API_KEY",
	"CLAUDE_CODE_OAUTH_TOKEN", "CLAUDE_CODE_OAUTH_REFRESH_TOKEN",
	"CLAUDE_CODE_API_KEY_HELPER_TTL_MS", "CLAUDE_CODE_USE_BEDROCK", "CLAUDE_CODE_USE_VERTEX",
	"CLAUDE_CODE_USE_FOUNDRY", "CLAUDE_CODE_USE_MANTLE", "CLAUDE_CODE_USE_ANTHROPIC_AWS",
	"CLAUDE_CODE_USE_ANTHROPIC_GOOGLE_CLOUD",
}

var envName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func invalid(format string, args ...any) error {
	return core.Errorf(core.KindInvalid, "claude.config", format, args...)
}

// credentials reads how an agent is billed and what it authenticates with. Anything that could
// be read two ways is refused, since a wrong guess spends money.
func credentials(deps providers.Deps, opts providers.Options) (Options, error) {
	given := func(k string) bool { v, ok := opts[k]; return ok && v != nil && v != "" }
	if given("api_key") {
		return Options{}, invalid("an API key cannot be written in the configuration; " +
			"use api_key_env or api_key_file, with billing_mode: api_key")
	}
	mode, set := opts["billing_mode"]
	switch {
	case !set || mode == string(core.BillingSubscription):
		return subscriptionLogin(deps, opts, given)
	case mode == string(core.BillingAPIKey):
		return apiKey(deps, opts, given)
	case mode == string(core.BillingNone):
		return Options{}, invalid("billing_mode: none is for models that bill nobody, such as " +
			"local ones, and Claude always bills someone; use subscription, the default, or api_key")
	}
	return Options{}, invalid("billing_mode must be subscription, the default, or api_key")
}

func subscriptionLogin(deps providers.Deps, opts providers.Options,
	given func(string) bool) (Options, error) {
	if given("api_key_env") || given("api_key_file") {
		return Options{}, invalid("model API keys are not used under a subscription login, " +
			"so that nothing bills an API account by accident. Remove the key, or set " +
			"billing_mode: api_key to pay for every token")
	}
	if given("session_volume") {
		return Options{}, invalid("session_volume is for billing_mode: api_key; a subscription login " +
			"and its sessions are in config_volume")
	}
	tok, err := opts.Secret(deps, "oauth_token")
	return Options{Billing: core.BillingSubscription, OAuthToken: tok,
		ConfigVolume: opts.String("config_volume")}, err
}

func apiKey(deps providers.Deps, opts providers.Options,
	given func(string) bool) (Options, error) {
	switch env, file := given("api_key_env"), given("api_key_file"); {
	case given("oauth_token") || given("oauth_token_env") || given("oauth_token_file"):
		return Options{}, invalid("billing_mode: api_key cannot be combined with a subscription token; " +
			"remove oauth_token_*")
	case given("config_volume"):
		return Options{}, invalid("billing_mode: api_key never mounts a subscription login; remove " +
			"config_volume, and use session_volume to name the volume for sessions")
	case env && file:
		return Options{}, invalid("name one API key, with api_key_env or api_key_file, not both")
	case !env && !file:
		return Options{}, invalid("billing_mode: api_key needs a key, from api_key_env or api_key_file")
	case env && !envName.MatchString(opts.String("api_key_env")):
		// Never repeated in the message: this may be a key pasted in the wrong place.
		return Options{}, invalid("api_key_env must be the name of an environment variable, " +
			"not a key")
	}
	key, err := opts.Secret(deps, "api_key")
	if err != nil {
		return Options{}, err
	}
	switch v := strings.TrimSpace(key.Reveal()); {
	case v == "":
		return Options{}, invalid("the API key that api_key_env or api_key_file names is empty")
	case strings.HasPrefix(v, "sk-ant-oat"):
		return Options{}, invalid("billing_mode: api_key was given a subscription token, not an API key")
	default:
		key = core.NewSecret(v)
	}
	return Options{Billing: core.BillingAPIKey, APIKey: key,
		ConfigVolume: opts.String("session_volume")}, nil
}

func (o Options) billsKey() bool { return o.Billing == core.BillingAPIKey }

func (o Options) defaultVolume() string {
	if o.billsKey() {
		return defaultSessionVolume
	}
	return defaultLoginVolume
}

// secrets is the one credential a run gets.
func (o Options) secrets() map[string]core.Secret {
	switch {
	case o.billsKey():
		return map[string]core.Secret{keyEnv: o.APIKey}
	case !o.OAuthToken.Empty():
		return map[string]core.Secret{"CLAUDE_CODE_OAUTH_TOKEN": o.OAuthToken}
	}
	return nil
}

func (o Options) clearedEnv() []string {
	if o.billsKey() {
		return apiModeEnv
	}
	return billingEnv
}

// scrub removes the key from what a run says. The CLI never prints it and file tools cannot
// reach it, so this only matters if one of those is wrong.
func (o Options) scrub(s string) string {
	if !o.billsKey() || o.APIKey.Empty() {
		return s
	}
	return strings.ReplaceAll(s, o.APIKey.Reveal(), o.APIKey.String())
}

// authReport is what `claude auth status --json` prints.
type authReport struct {
	LoggedIn     bool   `json:"loggedIn"`
	AuthMethod   string `json:"authMethod"`
	APIProvider  string `json:"apiProvider"`
	APIKeySource string `json:"apiKeySource"`
}

// keyStatus says whether the CLI would use the configured key. It does not say whether
// Anthropic accepts it, which only a paid call can.
func (r authReport) keyStatus() core.AuthStatus {
	if r.LoggedIn && r.AuthMethod == "api_key" && r.APIKeySource == keyEnv &&
		(r.APIProvider == "" || r.APIProvider == "firstParty") {
		return core.AuthStatus{State: core.AuthOK,
			Detail: "API key configured, not checked with Anthropic"}
	}
	return core.AuthStatus{State: core.AuthLoginRequired, Detail: fmt.Sprintf(
		"the CLI would authenticate with %q instead of the configured API key. %s",
		r.AuthMethod, keyHint)}
}

// guard follows what a run authenticated with. Its zero value guards a subscription.
type guard struct {
	billsKey bool
	usedKey  bool
	// wrong is a source this agent is not allowed to use.
	wrong string
}

func (g *guard) saw(source string) {
	switch {
	case !g.billsKey:
		if apiBilled(source) {
			g.wrong = source
		}
	case source == keyEnv:
		g.usedKey = true
	default:
		g.wrong = source
		if source == "" {
			g.wrong = "none"
		}
	}
}

// check discards a run that used anything but this agent's own way to pay. A run billed to a
// key must say that it used it.
func (g *guard) check(succeeded bool) error {
	switch {
	case g.wrong != "" && g.billsKey:
		return core.Errorf(core.KindAuthRequired, "claude.run", "the CLI authenticated with %q instead of the configured API key, so the result was discarded. %s", g.wrong, keyHint)
	case g.wrong != "":
		return core.Errorf(core.KindAuthRequired, "claude.run", "the CLI authenticated with %q instead of a subscription login, so the result was discarded. Remove that credential from the installation", g.wrong)
	case g.billsKey && succeeded && !g.usedKey:
		return core.Errorf(core.KindAuthRequired, "claude.run", "the CLI did not say that it used the configured API key, so the result was discarded. %s", keyHint)
	}
	return nil
}

var creditPattern = regexp.MustCompile(`(?i)credit balance`)

// limitWords explains a refusal to the person who can fix it.
type limitWords struct{ auth, quota string }

func (g *guard) words() limitWords {
	if g.billsKey {
		return limitWords{auth: "Anthropic refused the API key. " + keyHint,
			quota: "the API key's credit or spending limit is used up. " +
				"Add credit or raise the limit in the Anthropic Console"}
	}
	return limitWords{auth: "the subscription login is missing or expired. " + loginHint,
		quota: "the subscription usage limit was reached"}
}

// outOfCredit recognizes a paid account that cannot pay, which subscriptions never report.
func (g *guard) outOfCredit(status int, text string) bool {
	return g.billsKey && (status == 402 || creditPattern.MatchString(text))
}
