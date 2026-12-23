package driver

import (
	"regexp"
	"strconv"
	"strings"

	"github.com/ungarscool1/goblins/internal/core"
)

const redacted = "[REDACTED]"

// escape is an ASCII character in JSON's \u form, under any number of backslashes: text that
// holds JSON is escaped once more each time it is quoted.
var escape = regexp.MustCompile(`\\+u00([0-7][0-9A-Fa-f])`)

// maxEscapes is how many times an escape can hide another, as in \u005cu0067, before the text is
// withheld as a whole.
const maxEscapes = 4

// scrub removes the run token from text, however JSON escapes it. The model has no reason to know
// the token, but nothing OpenCode prints is trusted.
func scrub(text string, token core.Secret) string {
	if token.Empty() {
		return text
	}
	text = strings.ReplaceAll(text, token.Reveal(), redacted)
	plain := text
	for range maxEscapes {
		if !escape.MatchString(plain) {
			break
		}
		plain = escape.ReplaceAllStringFunc(plain, unescape)
		if strings.Contains(plain, token.Reveal()) {
			return strings.ReplaceAll(plain, token.Reveal(), redacted)
		}
	}
	if escape.MatchString(plain) {
		return redacted
	}
	return text
}

func unescape(s string) string {
	n, err := strconv.ParseUint(s[len(s)-2:], 16, 8)
	if err != nil {
		return s
	}
	return string(rune(n))
}

// clean makes text that OpenCode chose fit for an event. It cuts last, since scrub does not
// recognize a part of the token.
func clean(text string, token core.Secret, limit int) string {
	text = scrub(text, token)
	if len(text) <= limit {
		return text
	}
	return strings.ToValidUTF8(text[:limit], "") + "..."
}
