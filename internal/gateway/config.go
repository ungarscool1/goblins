package gateway

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"net/netip"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/netguard"
	"github.com/ungarscool1/goblins/internal/runtoken"
)

// Config is gateway.yaml with its references resolved. It holds every provider key, so only
// the gateway's own process may load it.
type Config struct {
	RunTokenKey core.Secret
	Upstreams   map[string]Upstream
}

// Upstream is one provider endpoint.
type Upstream struct {
	BaseURL *url.URL
	// APIKey is empty for a server that needs none, such as a local model.
	APIKey core.Secret
	// AllowPrivate accepts private addresses, and plain HTTP.
	AllowPrivate bool
	Models       []string
}

type fileConfig struct {
	RunTokenKeyFile string                  `yaml:"run_token_key_file"`
	Upstreams       map[string]fileUpstream `yaml:"upstreams"`
}

type fileUpstream struct {
	BaseURL      string `yaml:"base_url"`
	APIKeyEnv    string `yaml:"api_key_env"`
	APIKeyFile   string `yaml:"api_key_file"`
	AllowPrivate bool   `yaml:"allow_private"`
	// APIKey is here only to refuse it with a useful message.
	APIKey yaml.Node `yaml:"api_key"`
	Models []string  `yaml:"models"`
}

var (
	nameRE    = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)
	envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	// A key goes in a header, so it is printable ASCII without spaces.
	keyRE = regexp.MustCompile(`^[\x21-\x7e]+$`)
)

func invalid(format string, args ...any) error {
	return core.Errorf(core.KindInvalid, "gateway.config", format, args...)
}

// LoadConfig reads gateway.yaml strictly, and reports every problem at once.
func LoadConfig(path string, env func(string) (string, bool)) (Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return Config{}, core.Wrap(core.KindInvalid, "gateway.config", err)
	}
	var f fileConfig
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&f); err != nil {
		return Config{}, core.Wrap(core.KindInvalid, "gateway.config", err)
	}
	if err := dec.Decode(new(yaml.Node)); !errors.Is(err, io.EOF) {
		return Config{}, invalid("the file must be a single YAML document")
	}
	return f.resolve(env)
}

func (f fileConfig) resolve(env func(string) (string, bool)) (Config, error) {
	c := Config{Upstreams: map[string]Upstream{}}
	var problems []error
	if f.RunTokenKeyFile == "" {
		problems = append(problems, invalid("run_token_key_file is required"))
	} else {
		key, err := runtoken.ReadKey(f.RunTokenKeyFile)
		c.RunTokenKey, problems = key, append(problems, err)
	}
	if len(f.Upstreams) == 0 {
		problems = append(problems, invalid("upstreams: at least one is required"))
	}
	for name, fu := range f.Upstreams {
		if !nameRE.MatchString(name) {
			problems = append(problems, invalid("upstreams: %q is not a valid name", name))
			continue
		}
		u, err := fu.resolve(env)
		if err != nil {
			problems = append(problems, fmt.Errorf("upstreams.%s: %w", name, err))
		}
		c.Upstreams[name] = u
	}
	if err := errors.Join(problems...); err != nil {
		return Config{}, err
	}
	return c, nil
}

func (f fileUpstream) resolve(env func(string) (string, bool)) (Upstream, error) {
	base, err := f.baseURL()
	key, kerr := f.key(env)
	if len(f.Models) == 0 || slices.Contains(f.Models, "") {
		err = errors.Join(err, invalid("models: list the models to allow, none of them empty"))
	}
	return Upstream{BaseURL: base, APIKey: key, AllowPrivate: f.AllowPrivate, Models: f.Models},
		errors.Join(err, kerr)
}

// baseURL never repeats the value in an error, as it may hold a credential.
func (f fileUpstream) baseURL() (*url.URL, error) {
	u, err := url.Parse(f.BaseURL)
	if err != nil || u.Hostname() == "" {
		return nil, invalid("base_url must be a URL such as https://api.example.com/v1")
	}
	if u.User != nil || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil, invalid("base_url cannot hold credentials, a query or a fragment")
	}
	if p := u.Port(); p != "" {
		if n, err := strconv.Atoi(p); err != nil || n < 1 || n > 65535 {
			return nil, invalid("base_url has an invalid port")
		}
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme != "http":
		return nil, invalid("base_url must use https")
	case !f.AllowPrivate:
		return nil, invalid("base_url must use https; plain HTTP needs allow_private: true")
	}
	if a, err := netip.ParseAddr(u.Hostname()); err == nil && !f.AllowPrivate &&
		!netguard.Public(a) {
		return nil, invalid("base_url is a private address, which needs allow_private: true")
	}
	return u, nil
}

// key never repeats what it was given either: a key may be pasted in the wrong place.
func (f fileUpstream) key(env func(string) (string, bool)) (core.Secret, error) {
	var value string
	switch {
	case !f.APIKey.IsZero():
		return core.Secret{}, invalid("a key cannot be written in this file; use api_key_env or " +
			"api_key_file")
	case f.APIKeyEnv != "" && f.APIKeyFile != "":
		return core.Secret{}, invalid("name one key, with api_key_env or api_key_file, not both")
	case f.APIKeyEnv != "":
		if !envNameRE.MatchString(f.APIKeyEnv) {
			return core.Secret{}, invalid("api_key_env must be the name of an environment " +
				"variable, not a key")
		}
		value, _ = env(f.APIKeyEnv)
	case f.APIKeyFile != "":
		data, err := os.ReadFile(f.APIKeyFile)
		if err != nil {
			return core.Secret{}, invalid("cannot read api_key_file")
		}
		value = string(data)
	default:
		return core.Secret{}, nil
	}
	value = strings.TrimSpace(value)
	if !keyRE.MatchString(value) {
		return core.Secret{}, invalid("the key that api_key_env or api_key_file names is empty, " +
			"or is not a single line of plain characters")
	}
	return core.NewSecret(value), nil
}
