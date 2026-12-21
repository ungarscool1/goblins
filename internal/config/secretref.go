package config

import (
	"regexp"
	"strings"
)

var envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// secretRef is a secret reference as Render shows it. A *_env value that cannot be the name of
// a variable may be the secret itself, pasted in the wrong place.
func secretRef(key string, v any) any {
	if s, ok := v.(string); ok && strings.HasSuffix(key, "_env") && s != "" &&
		!envNameRE.MatchString(s) {
		return "[REDACTED]"
	}
	return v
}
