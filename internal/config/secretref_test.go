package config

import (
	"strings"
	"testing"
)

func TestRenderHidesAKeyPastedAsItsReference(t *testing.T) {
	const pasted = "sk-ant-api03-not-a-real-key"
	c := Default()
	c.Agents = ProviderSet{
		"wrong": {Type: "t", Options: map[string]any{"api_key_env": pasted}},
		"right": {Type: "t", Options: map[string]any{"api_key_env": "MY_KEY",
			"api_key_file": "/run/secrets/a-key.txt", "billing_mode": "api_key"}}}
	out, err := c.Render()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out), pasted) {
		t.Fatalf("rendered:\n%s", out)
	}
	for _, want := range []string{"MY_KEY", "/run/secrets/a-key.txt", "billing_mode: api_key"} {
		if !strings.Contains(string(out), want) {
			t.Errorf("rendered configuration lacks %s:\n%s", want, out)
		}
	}
}
