package gateway

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func load(t *testing.T, yaml string) (Config, error) {
	t.Helper()
	dir := t.TempDir()
	for name, data := range map[string]string{"gateway.yaml": yaml, "empty": "\n",
		"key": canaryKey + "\n", "lines": canaryKey + "\nX: y",
		"run": signingKey.Reveal() + "\n"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(strings.ReplaceAll(data, "DIR",
			dir)), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return LoadConfig(filepath.Join(dir, "gateway.yaml"), func(k string) (string, bool) {
		if k == "MODEL_KEY" {
			return canaryKey, true
		}
		return "", false
	})
}

func TestConfig(t *testing.T) {
	c, err := load(t, `
run_token_key_file: DIR/run
upstreams:
  file: {base_url: "https://api.example.com/v1/", api_key_file: DIR/key, models: [m1]}
  env: {base_url: "https://api.example.com/v1", api_key_env: MODEL_KEY, models: [m1]}
  local: {base_url: "http://llm.internal:8000/v1", allow_private: true, models: [m2]}
`)
	if err != nil {
		t.Fatal(err)
	}
	if c.Upstreams["file"].APIKey.Reveal() != canaryKey ||
		c.Upstreams["env"].APIKey.Reveal() != canaryKey || !c.Upstreams["local"].APIKey.Empty() {
		t.Error("keys were not read as configured")
	}
	if u := newForwarder(c.Upstreams["file"], Options{}).url; u !=
		"https://api.example.com/v1/chat/completions" {
		t.Error(u)
	}
}

func TestConfigThatIsRefused(t *testing.T) {
	const top = "run_token_key_file: DIR/run\n"
	up := func(fields string) string { return top + "upstreams: {u: {" + fields + "}}" }
	const url = `base_url: "https://a.test/v1", models: [m], `
	for name, tt := range map[string]struct{ yaml, want string }{
		"empty":           {"", "EOF"},
		"no run key":      {"upstreams: {u: {" + url + "}}", "run_token_key_file is required"},
		"empty run key":   {"run_token_key_file: DIR/empty", "at least 32"},
		"no upstream":     {top, "at least one"},
		"unknown field":   {top + "listen: x", "listen"},
		"unknown nested":  {up(url + "retries: 3"), "retries"},
		"two documents":   {up(url) + "\n---\na: b", "single"},
		"inline key":      {up(url + "api_key: " + canaryKey), "cannot be written"},
		"key as name":     {up(url + "api_key_env: " + canaryKey + "-x"), "name of an environment"},
		"two keys":        {up(url + "api_key_env: MODEL_KEY, api_key_file: DIR/key"), "not both"},
		"unset variable":  {up(url + "api_key_env: OTHER"), "is empty"},
		"empty file":      {up(url + "api_key_file: DIR/empty"), "is empty"},
		"key of 2 lines":  {up(url + "api_key_file: DIR/lines"), "single line"},
		"missing file":    {up(url + "api_key_file: DIR/none"), "cannot read"},
		"no models":       {up(`base_url: "https://a.test"`), "models"},
		"no url":          {up("models: [m]"), "base_url"},
		"plain HTTP":      {up(`base_url: "http://a.test", models: [m]`), "allow_private"},
		"other scheme":    {up(`base_url: "ftp://a.test", models: [m]`), "https"},
		"private address": {up(`base_url: "https://10.0.0.1", models: [m]`), "allow_private"},
		"password in url": {up(`base_url: "https://u:` + canaryKey + `@a.test", models: [m]`),
			"credentials"},
		"query": {up(`base_url: "https://a.test?k=` + canaryKey + `", models: [m]`), "query"},
	} {
		_, err := load(t, tt.yaml)
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%s: %v", name, err)
		} else if strings.Contains(err.Error(), canaryKey) {
			t.Errorf("%s: the error repeats the key: %v", name, err)
		}
	}
}
