package gateway

import (
	"bytes"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"io"
	"strconv"
	"strings"
)

const redacted = "[REDACTED]"

// lenient accepts what some providers stream and clients can read, such as an emoji whose two
// halves come in two events.
var lenient = json.JoinOptions(jsontext.AllowDuplicateNames(true),
	jsontext.AllowInvalidUTF8(true))

// scrub removes the provider key from text that is not JSON. A provider that repeats the key
// it was given must not hand it to the workload.
func (u Upstream) scrub(b []byte) []byte {
	if u.APIKey.Empty() {
		return b
	}
	return bytes.ReplaceAll(b, []byte(u.APIKey.Reveal()), []byte(redacted))
}

func (u Upstream) holdsKey(s string) bool {
	return !u.APIKey.Empty() && strings.Contains(s, u.APIKey.Reveal())
}

// redact removes the provider key from valid JSON, however its strings are escaped. All else
// stays as it was, byte for byte. It reports false if the key cannot be cut out.
func (u Upstream) redact(data []byte) ([]byte, bool) {
	if u.APIKey.Empty() {
		return data, true
	}
	key := []byte(u.APIKey.Reveal())
	// Without an escape, a key in a string is there as it is. Most events end here.
	if bytes.IndexByte(data, '\\') < 0 && !bytes.Contains(data, key) {
		return data, true
	}
	var out []byte
	var names *nameSet
	copied := 0
	err := eachString(data, func(s jsonString) {
		if !u.holdsKey(s.text) {
			return
		}
		text := strings.ReplaceAll(s.text, string(key), redacted)
		if s.name {
			if names == nil {
				names = namesIn(data)
			}
			text = names.unused(text)
		}
		out = append(out, data[copied:s.start]...)
		out, _ = jsontext.AppendQuote(out, text)
		copied = s.end
	})
	if err != nil {
		return nil, false
	}
	if copied > 0 {
		data = append(out, data[copied:]...)
	}
	// A key can still be there outside strings, if it is made of digits for example.
	return data, !bytes.Contains(data, key)
}

// jsonString is a string in JSON text, with where its quotes start and end.
type jsonString struct {
	text       string
	name       bool
	start, end int
}

func eachString(data []byte, visit func(jsonString)) error {
	dec := jsontext.NewDecoder(bytes.NewReader(data), lenient)
	for {
		if dec.PeekKind() != jsontext.KindString {
			if _, err := dec.ReadToken(); errors.Is(err, io.EOF) {
				return nil
			} else if err != nil {
				return err
			}
			continue
		}
		in, length := dec.StackIndex(dec.StackDepth())
		raw, err := dec.ReadValue()
		if err != nil {
			return err
		}
		// The error is only about invalid UTF-8, which is replaced.
		text, _ := jsontext.AppendUnquote(nil, raw)
		end := int(dec.InputOffset())
		visit(jsonString{text: string(text), start: end - len(raw), end: end,
			name: in == jsontext.KindBeginObject && length%2 == 0})
	}
}

// nameSet gives redacted names that no other member has, since a duplicate name would make the
// JSON invalid.
type nameSet struct {
	used map[string]bool
	n    int
}

func namesIn(data []byte) *nameSet {
	s := &nameSet{used: map[string]bool{}, n: 1}
	// The caller is reading the same data, and handles what is wrong with it.
	_ = eachString(data, func(j jsonString) {
		if j.name {
			s.used[j.text] = true
		}
	})
	return s
}

func (s *nameSet) unused(name string) string {
	free := name
	for s.used[free] {
		s.n++
		free = name + " " + strconv.Itoa(s.n)
	}
	s.used[free] = true
	return free
}
