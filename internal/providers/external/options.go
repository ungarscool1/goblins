package external

import (
	"bytes"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/providers"
)

// Options is the operator's configuration of one instance.
type Options struct {
	// Command is the absolute path of the program, and Args what it is given.
	Command string   `yaml:"command"`
	Args    []string `yaml:"args"`
	// Env is the program's whole environment, on top of a default PATH. It is not for secrets.
	Env map[string]string `yaml:"env"`
	// Settings are passed on to the provider as they are.
	Settings map[string]any `yaml:"settings"`
	Secrets  []SecretRef    `yaml:"secrets"`
	// Allow lists the capabilities the provider may use, of those it offers.
	Allow []core.Capability `yaml:"allow"`
	// Containers are the only ones a tracker or event source serves.
	Containers []string `yaml:"containers"`
	// Agents, when set, are the only agents projects on this tracker may use.
	Agents []string `yaml:"agents"`
	// Timeout bounds one call, and StartTimeout the first exchange.
	Timeout      time.Duration `yaml:"timeout"`
	StartTimeout time.Duration `yaml:"start_timeout"`

	settings json.RawMessage
	secrets  map[string]core.Secret
	limits   limits
}

// SecretRef names a secret for the provider and where its value is: an environment variable of
// the orchestrator, or a file.
type SecretRef struct {
	Name string `yaml:"name"`
	Env  string `yaml:"env"`
	File string `yaml:"file"`
}

// limits are the protocol's timings, which only tests change.
type limits struct {
	pingEvery, pingWait time.Duration
	// cancelGrace is how long an abandoned call may take to end, and stopGrace the process.
	cancelGrace, stopGrace time.Duration
	minBackoff, maxBackoff time.Duration
	maxMessage             int
}

const (
	defaultTimeout      = 30 * time.Second
	defaultStartTimeout = 10 * time.Second
	maxTimeout          = 10 * time.Minute
	defaultPath         = "/usr/local/bin:/usr/bin:/bin"
	// minSecret is the shortest value that can be removed from text without mangling it.
	minSecret = 4
)

var (
	secretName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_]{0,63}$`)
	envName    = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]{0,127}$`)
)

func configError(format string, args ...any) error {
	return core.Errorf(core.KindInvalid, "external.config", format, args...)
}

func parseOptions(kind providers.Kind, deps providers.Deps, raw providers.Options) (Options,
	error) {
	var o Options
	data, err := yaml.Marshal(map[string]any(raw))
	if err != nil {
		return o, configError("unreadable options")
	}
	d := yaml.NewDecoder(bytes.NewReader(data))
	d.KnownFields(true)
	if err := d.Decode(&o); err != nil {
		return o, configError("options: %s", err)
	}
	if o.Settings != nil {
		if o.settings, err = json.Marshal(o.Settings); err != nil {
			return o, configError("settings must have text keys")
		}
	}
	if err := o.check(kind); err != nil {
		return o, err
	}
	o.limits = defaultLimits()
	o.secrets, err = resolveSecrets(deps, o.Secrets)
	return o, err
}

func (o *Options) check(kind providers.Kind) error {
	if _, err := programPath(o.Command); err != nil {
		return err
	}
	for name := range o.Env {
		if !envName.MatchString(name) {
			return configError("env: %q is not a variable name", name)
		}
	}
	for _, c := range o.Allow {
		if !slices.Contains(kindCaps[kind], c) {
			return configError("allow: %s is not a capability of kind %s (it has %v)", c, kind,
				kindCaps[kind])
		}
	}
	scoped := kind != providers.KindNotification
	if scoped && (len(o.Containers) == 0 || slices.Contains(o.Containers, "")) {
		return configError("containers is required: list the projects this %s serves", kind)
	}
	if !scoped && len(o.Containers) > 0 {
		return configError("containers has no meaning for a %s", kind)
	}
	if kind != providers.KindTracker && len(o.Agents) > 0 {
		return configError("agents only restricts a tracker")
	}
	for _, t := range []struct {
		name string
		v    *time.Duration
		def  time.Duration
	}{{"timeout", &o.Timeout, defaultTimeout},
		{"start_timeout", &o.StartTimeout, defaultStartTimeout}} {
		if *t.v == 0 {
			*t.v = t.def
		}
		if *t.v < 0 || *t.v > maxTimeout {
			return configError("%s must be between 0 and %s", t.name, maxTimeout)
		}
	}
	return nil
}

func resolveSecrets(deps providers.Deps, refs []SecretRef) (map[string]core.Secret, error) {
	out := map[string]core.Secret{}
	for i, ref := range refs {
		if !secretName.MatchString(ref.Name) || (ref.Env == "") == (ref.File == "") {
			return nil, configError("secrets[%d] needs a name, and either env or file", i)
		}
		if _, dup := out[ref.Name]; dup {
			return nil, configError("secrets[%d]: %s is given twice", i, ref.Name)
		}
		from := providers.Options{}
		if ref.Env != "" {
			from[ref.Name+"_env"] = ref.Env
		} else {
			from[ref.Name+"_file"] = ref.File
		}
		v, err := from.Secret(deps, ref.Name)
		if err != nil {
			return nil, err
		}
		if len(v.Reveal()) < minSecret {
			return nil, configError("secrets[%d]: %s is shorter than %d characters", i, ref.Name,
				minSecret)
		}
		out[ref.Name] = v
	}
	return out, nil
}

// programPath checks a program before each start, and returns the file it really is. A program
// anyone can replace would let any local user run code with the provider's secrets.
func programPath(path string) (string, error) {
	if path == "" {
		return "", configError("command is required: the absolute path of the provider's program")
	}
	if !filepath.IsAbs(path) || filepath.Clean(path) != path {
		return "", configError("command %q must be a plain absolute path, with nothing looked "+
			"up in PATH", path)
	}
	real, err := filepath.EvalSymlinks(path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", configError("command %s does not exist", path)
	}
	if err != nil {
		return "", configError("command %s cannot be read", path)
	}
	file, err := os.Stat(real)
	if err != nil || !file.Mode().IsRegular() || file.Mode()&0o111 == 0 {
		return "", configError("command %s is not an executable file", path)
	}
	dir, err := os.Stat(filepath.Dir(real))
	if err != nil {
		return "", configError("command %s cannot be read", path)
	}
	if file.Mode()&0o002 != 0 || (dir.Mode()&0o002 != 0 && dir.Mode()&fs.ModeSticky == 0) {
		return "", configError("command %s can be replaced by any user of this machine: "+
			"remove write access for others from it and its directory", path)
	}
	return real, nil
}

func defaultLimits() limits {
	return limits{pingEvery: 15 * time.Second, pingWait: 10 * time.Second,
		cancelGrace: 10 * time.Second, stopGrace: 5 * time.Second,
		minBackoff: time.Second, maxBackoff: time.Minute, maxMessage: maxMessage}
}
