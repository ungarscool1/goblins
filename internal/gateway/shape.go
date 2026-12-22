package gateway

import (
	"encoding/json/jsontext"
	"encoding/json/v2"
	"regexp"
	"strings"
)

// shape reports whether a value is of a form known to be inert. Every accepted field has one,
// so that nothing passes only because nobody thought of it.
type shape func(jsontext.Value) bool

func isText(v jsontext.Value) bool   { return v.Kind() == '"' }
func isNumber(v jsontext.Value) bool { return v.Kind() == '0' }
func isFlag(v jsontext.Value) bool   { return v.Kind() == 't' || v.Kind() == 'f' }
func isObject(v jsontext.Value) bool { return v.Kind() == '{' }

var wordRE = regexp.MustCompile(`^[A-Za-z0-9_.-]{1,64}$`)

// isWord accepts the name of an option, which has no room for a link or a template.
func isWord(v jsontext.Value) bool {
	s, ok := text(v)
	return ok && wordRE.MatchString(s)
}

// isBudget accepts a number of tokens. Some servers take a negative one for "no limit".
func isBudget(v jsontext.Value) bool {
	n, ok := integer(v)
	return ok && n >= 0
}

func either(shapes ...shape) shape {
	return func(v jsontext.Value) bool {
		for _, s := range shapes {
			if s(v) {
				return true
			}
		}
		return false
	}
}

func listOf(s shape) shape {
	return func(v jsontext.Value) bool {
		var items []jsontext.Value
		if v.Kind() != '[' || json.Unmarshal(v, &items) != nil {
			return false
		}
		for _, item := range items {
			if !s(item) {
				return false
			}
		}
		return true
	}
}

// mapOf accepts an object with any names, for values the names of which mean nothing.
func mapOf(s shape) shape {
	return func(v jsontext.Value) bool {
		var o object
		if v.Kind() != '{' || json.Unmarshal(v, &o) != nil {
			return false
		}
		for _, member := range o {
			if !s(member) {
				return false
			}
		}
		return true
	}
}

type fields map[string]shape

// misfit returns the name of a member that is unknown or of another form. Null is the same
// as leaving a member out.
func (f fields) misfit(o object) (string, bool) {
	for name, v := range o {
		s, known := f[name]
		if !known || v.Kind() != 'n' && !s(v) {
			return name, true
		}
	}
	return "", false
}

func (f fields) shape(v jsontext.Value) bool {
	var o object
	if v.Kind() != '{' || json.Unmarshal(v, &o) != nil {
		return false
	}
	_, bad := f.misfit(o)
	return !bad
}

// isSchema accepts a JSON Schema that says everything itself. Some servers fetch a schema
// that another one names. An identifier is refused as well, although it is only a name: it
// changes what a reference starting with # points to, and some libraries fetch that.
func isSchema(v jsontext.Value) bool {
	var schema any
	return v.Kind() == '{' && json.Unmarshal(v, &schema) == nil && !refersOutside(schema)
}

func refersOutside(v any) bool {
	switch v := v.(type) {
	case []any:
		for _, item := range v {
			if refersOutside(item) {
				return true
			}
		}
	case map[string]any:
		for name, member := range v {
			s, isText := member.(string)
			if isText && !localReference(name, s) || refersOutside(member) {
				return true
			}
		}
	}
	return false
}

func localReference(name, value string) bool {
	switch name {
	case "$ref", "$dynamicRef", "$recursiveRef", "$id":
		return strings.HasPrefix(value, "#")
	case "id":
		// The old name of $id, and a common name for data in examples.
		return !strings.Contains(value, "//")
	case "$schema":
		return strings.HasPrefix(value, "http://json-schema.org/") ||
			strings.HasPrefix(value, "https://json-schema.org/")
	}
	return true
}
