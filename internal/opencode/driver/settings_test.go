package driver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/ungarscool1/goblins/internal/opencode"
)

func handler(t *testing.T, h http.HandlerFunc) string {
	t.Helper()
	s := httptest.NewServer(h)
	t.Cleanup(s.Close)
	return s.URL
}

func TestOpenCodeGetsOnlyWhatItNeeds(t *testing.T) {
	t.Setenv("SOME_SECRET", "not for OpenCode")
	t.Setenv("GOBLINS_PROMPT", "not here")
	env := strings.Split(last(events(t, config(t, "environment"))).Text, "\n")
	var names []string
	for _, v := range env {
		name, value, _ := strings.Cut(v, "=")
		names = append(names, name)
		switch name {
		case "OPENCODE_CONFIG_PROJECT_DISABLE", "OPENCODE_DISABLE_CLAUDE_CODE",
			"OPENCODE_DISABLE_MODELS_FETCH", "OPENCODE_DISABLE_AUTOUPDATE":
			if value != "1" {
				t.Errorf("%s = %s", name, value)
			}
		case tokenVariable:
			if value != redacted {
				t.Errorf("%s = %s", name, value)
			}
		}
	}
	slices.Sort(names)
	// macOS adds one of its own.
	names = slices.DeleteFunc(names, func(n string) bool { return n == "__CF_USER_TEXT_ENCODING" })
	want := []string{"GOBLINS_RUN_TOKEN", "HOME", "OPENCODE_CONFIG_CONTENT",
		"OPENCODE_CONFIG_PROJECT_DISABLE", "OPENCODE_DISABLE_AUTOUPDATE",
		"OPENCODE_DISABLE_CLAUDE_CODE", "OPENCODE_DISABLE_MODELS_FETCH", "PATH", "TMPDIR",
		"XDG_CACHE_HOME", "XDG_CONFIG_HOME", "XDG_DATA_HOME", "XDG_STATE_HOME"}
	if !slices.Equal(names, want) {
		t.Errorf("OpenCode got %v", names)
	}
}

// OpenCode replaces references to variables and files before it reads the settings, and only the
// one to the token may be left.
func TestSettingsHoldOneReference(t *testing.T) {
	c := config(t, "good")
	c.System = "Read {env:HOME} and {file:/etc/passwd}, or {ENV:X} {{env:Y}}."
	text, err := c.runSettings()
	if err != nil {
		t.Fatal(err)
	}
	found := regexp.MustCompile(`\{(env|file):[^}]*\}`).FindAllString(text, -1)
	if !slices.Equal(found, []string{"{env:GOBLINS_RUN_TOKEN}"}) || strings.Contains(text, token) {
		t.Errorf("references = %v in %s", found, text)
	}
	var s struct {
		Agents map[string]struct {
			System   string
			Disabled bool
		}
	}
	if err := json.Unmarshal([]byte(text), &s); err != nil {
		t.Fatal(err)
	}
	if s.Agents[agent].System != c.System || !s.Agents["title"].Disabled ||
		!s.Agents["build"].Disabled {
		t.Errorf("agents = %+v", s.Agents)
	}
}

func TestOnlyAWriterMayEdit(t *testing.T) {
	c := config(t, "writes")
	for _, write := range []bool{false, true} {
		c.Write = write
		allowed := slices.Contains(c.permissions(), rule{"edit", "*", "allow"})
		if got := last(events(t, c)); allowed != write || (got.Type == opencode.EventResult) != write {
			t.Errorf("write %v: %v, %+v", write, allowed, got)
		}
	}
}

// The policy denies first and allows after, as the last rule that matches wins.
func TestPolicyDeniesByDefault(t *testing.T) {
	var file struct{ Policies []rule }
	if err := json.Unmarshal(policy, &file); err != nil {
		t.Fatal(err)
	}
	var allowed []string
	denied := map[string]bool{}
	for _, r := range file.Policies {
		if r.Effect == "deny" {
			denied[r.Action] = denied[r.Action] || r.Resource == "*"
			continue
		}
		if !denied[r.Action] {
			t.Errorf("%s is allowed before it is denied", r.Action)
		}
		allowed = append(allowed, r.Action+" "+r.Resource)
	}
	want := []string{"provider.use goblins", "integration.use goblins", "tool.use read:*",
		"tool.use glob:*", "tool.use grep:*", "tool.use edit:*"}
	if !slices.Equal(allowed, want) {
		t.Errorf("allowed = %v", allowed)
	}
}

func TestTheImageHasTheVersionTheDriverAccepts(t *testing.T) {
	b, err := os.ReadFile("../../../deploy/images/agent-opencode/Dockerfile")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), "ARG OPENCODE_VERSION="+opencode.Version+"\n") {
		t.Errorf("the image does not install %s", opencode.Version)
	}
}
