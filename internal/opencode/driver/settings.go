package driver

import (
	"bytes"
	_ "embed"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/opencode"
)

// PolicyPath is where OpenCode reads the settings that outrank all others.
const PolicyPath = "/etc/opencode/opencode.json"

// The image installs this same file at PolicyPath, so the driver can tell a changed one.
//
//go:embed policy.json
var policy []byte

const (
	// provider and agent are the only ones OpenCode may use. policy.json names the first too.
	provider = "goblins"
	agent    = "goblins"

	// tokenVariable passes the run token to OpenCode, whose settings refer to it by name.
	tokenVariable = "GOBLINS_RUN_TOKEN" //nolint:gosec // The name, not the token.
)

func checkPolicy(path string) error {
	b, err := os.ReadFile(path)
	if err != nil {
		return core.Errorf(core.KindUnsupported, op, "the managed policy file %s cannot be read, "+
			"so nothing would restrict OpenCode", path)
	}
	if !bytes.Equal(b, policy) {
		return core.Errorf(core.KindUnsupported, op, "the managed policy file %s is not the one "+
			"this driver was built with", path)
	}
	return nil
}

// checkWorkspace refuses symbolic links: OpenCode follows them out of the workspace, whatever
// its path rules say.
func checkWorkspace(dir string) error {
	return filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return core.Errorf(core.KindInvalid, op, "the workspace cannot be read: %v", err)
		}
		if d.Type()&fs.ModeSymlink != 0 {
			return core.Errorf(core.KindInvalid, op, "the workspace contains a symbolic link, %q, "+
				"which OpenCode could follow out of it", path)
		}
		return nil
	})
}

type rule struct {
	Action   string `json:"action"`
	Resource string `json:"resource"`
	Effect   string `json:"effect"`
}

type agentSettings struct {
	Mode        string `json:"mode,omitzero"`
	Description string `json:"description,omitzero"`
	System      inert  `json:"system,omitzero"`
	Disabled    bool   `json:"disabled,omitzero"`
	Permissions []rule `json:"permissions,omitzero"`
}

type modelLimit struct {
	Context int `json:"context"`
	Output  int `json:"output"`
}

type modelSettings struct {
	Limit modelLimit `json:"limit"`
}

type providerSettings struct {
	Package  string                   `json:"package"`
	Settings map[string]string        `json:"settings"`
	Models   map[string]modelSettings `json:"models"`
}

type settings struct {
	Model        string                      `json:"model"`
	DefaultAgent string                      `json:"default_agent"`
	Permissions  []rule                      `json:"permissions"`
	Agents       map[string]agentSettings    `json:"agents"`
	Providers    map[string]providerSettings `json:"providers"`
}

// permissions are the role's. The managed file is the same for every role, so it allows edits,
// and this is where a planner or reviewer loses them.
func (c Config) permissions() []rule {
	rules := []rule{{"*", "*", "deny"}, {"read", "*", "allow"}, {"glob", "*", "allow"},
		{"grep", "*", "allow"}}
	if c.Write {
		rules = append(rules, rule{"edit", "*", "allow"})
	}
	return append(rules, rule{"external_directory", "*", "deny"})
}

// tools are the names OpenCode gives to what permissions allow.
func (c Config) tools() map[string]bool {
	return map[string]bool{"read": true, "glob": true, "grep": true,
		"edit": c.Write, "write": c.Write, "patch": c.Write}
}

func (c Config) runSettings() (string, error) {
	allowed := c.permissions()
	agents := map[string]agentSettings{agent: {Mode: "primary", Description: "Goblins",
		System: inert(c.System), Permissions: allowed}}
	for _, builtin := range []string{"build", "plan", "general", "explore", "title", "summary"} {
		agents[builtin] = agentSettings{Disabled: true}
	}
	b, err := json.Marshal(settings{Model: provider + "/" + c.Model, DefaultAgent: agent,
		Permissions: allowed, Agents: agents,
		Providers: map[string]providerSettings{provider: {
			Package: "@opencode/ai/providers/openai-compatible",
			Settings: map[string]string{"baseURL": c.Gateway + "/v1",
				"apiKey": "{env:" + tokenVariable + "}"},
			Models: map[string]modelSettings{c.Model: {Limit: modelLimit{
				Context: c.ContextTokens, Output: c.OutputTokens}}},
		}}}, json.Deterministic(true), jsontext.PreserveRawStrings(true))
	if err != nil {
		return "", core.Wrap(core.KindInvalid, op, err)
	}
	return string(b), nil
}

// inert is text that OpenCode must take as it is. It replaces {env:NAME} and {file:PATH} anywhere
// in its settings, before it reads them as JSON, so an escaped brace keeps its hands off.
type inert string

func (s inert) MarshalJSON() ([]byte, error) {
	b, err := jsontext.AppendQuote(nil, string(s))
	return bytes.ReplaceAll(b, []byte("{"), []byte(`\u007b`)), err
}

// environment is all OpenCode gets: nothing passes from the driver's own unless it is here.
func (c Config) environment(home string) ([]string, error) {
	content, err := c.runSettings()
	if err != nil {
		return nil, err
	}
	return []string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + home,
		"TMPDIR=" + os.TempDir(),
		"XDG_CONFIG_HOME=" + filepath.Join(home, "config"),
		"XDG_CACHE_HOME=" + filepath.Join(home, "cache"),
		"XDG_STATE_HOME=" + filepath.Join(home, "state"),
		// Sessions are here, and are all that outlives the run.
		"XDG_DATA_HOME=" + c.DataDir,
		tokenVariable + "=" + c.Token.Reveal(),
		"OPENCODE_CONFIG_CONTENT=" + content,
		"OPENCODE_CONFIG_PROJECT_DISABLE=1",
		"OPENCODE_DISABLE_CLAUDE_CODE=1",
		"OPENCODE_DISABLE_MODELS_FETCH=1",
		"OPENCODE_DISABLE_AUTOUPDATE=1",
	}, nil
}

func checkVersion(version string) error {
	if version != opencode.Version {
		return core.Errorf(core.KindUnsupported, op, "this is OpenCode %q, and only %s is accepted",
			version, opencode.Version)
	}
	return nil
}
