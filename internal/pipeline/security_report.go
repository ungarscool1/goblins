package pipeline

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"
	"unicode"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/observability"
)

const (
	securitySchema      = "goblins.security-report/v1"
	maxSecurityReport   = 1 << 20
	maxSecurityFindings = 20
	maxSecurityTitle    = 200
	maxSecurityText     = 1000
	maxReasonBytes      = 500
)

// securityReport is what is left of a report once checked. refused says, for each finding that
// cannot be used, why not: its text is not trusted enough to repeat.
type securityReport struct {
	findings []core.SecurityFinding
	refused  []string
	partial  bool
}

// parseSecurityReport checks an untrusted report. The report as a whole must be about this
// commit, but each finding stands alone, so that a bad one cannot take the others with it.
func parseSecurityReport(data []byte, sha string) (securityReport, error) {
	var raw struct {
		Schema   string            `json:"schema"`
		HeadSHA  string            `json:"head_sha"`
		Complete bool              `json:"complete"`
		Findings []json.RawMessage `json:"findings"`
	}
	if len(data) > maxSecurityReport {
		return securityReport{}, fmt.Errorf("it is larger than %d bytes", maxSecurityReport)
	}
	if err := decodeStrictly(data, &raw); err != nil {
		return securityReport{}, errors.New("it is not valid JSON in the expected shape")
	}
	switch {
	case raw.Schema != securitySchema:
		return securityReport{}, errors.New("its schema is not " + securitySchema)
	case raw.HeadSHA != sha:
		return securityReport{}, errors.New("it is about another commit")
	case raw.Findings == nil:
		// Not the same as an empty list, which says that nothing was found.
		return securityReport{}, errors.New("it has no list of findings")
	}
	out := securityReport{partial: !raw.Complete}
	for i, r := range raw.Findings {
		f, err := parseSecurityFinding(r)
		if err != nil {
			why := fmt.Sprintf("finding %d cannot be used: %v", i+1, err)
			out.refused = append(out.refused, why)
			continue
		}
		out.findings = append(out.findings, f)
	}
	// The most severe first, as those are the ones to keep.
	slices.SortStableFunc(out.findings, func(a, b core.SecurityFinding) int {
		return cmp.Compare(b.Severity.Rank(), a.Severity.Rank())
	})
	for len(out.findings) > maxSecurityFindings {
		out.findings = out.findings[:len(out.findings)-1]
		out.refused = append(out.refused, "a finding is left out, as there are too many")
	}
	return out, nil
}

func decodeStrictly(data []byte, into any) error {
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(into); err != nil {
		return err
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		return errors.New("something follows it")
	}
	return nil
}

func parseSecurityFinding(raw json.RawMessage) (core.SecurityFinding, error) {
	var f core.SecurityFinding
	if err := decodeStrictly(raw, &f); err != nil {
		return f, errors.New("it does not have the expected shape")
	}
	f.Title, f.Impact = plainText(f.Title, maxSecurityTitle), plainText(f.Impact, maxSecurityText)
	f.Evidence, f.Test = codeText(f.Evidence, maxSecurityText), plainText(f.Test, maxSecurityText)
	for _, need := range []struct{ name, value string }{{"title", f.Title}, {"impact", f.Impact},
		{"evidence", f.Evidence}, {"recommended test", f.Test}} {
		if need.value == "" {
			return f, errors.New("it has no " + need.name)
		}
	}
	if f.Severity.Rank() == 0 && f.Severity != core.ReviewInfo {
		return f, errors.New("its severity is unknown")
	}
	if f.Confidence != core.ConfidenceHigh && f.Confidence != core.ConfidenceMedium {
		f.Confidence = core.ConfidenceLow
	}
	if !repoFile(f.Path) || f.Line < 0 {
		return f, errors.New("its location is not in the repository")
	}
	return f, nil
}

func repoFile(p string) bool {
	return p != "" && p != "." && p != ".." && len(p) <= 1024 && path.Clean(p) == p &&
		!path.IsAbs(p) && !strings.HasPrefix(p, "../") && !strings.Contains(p, "`") &&
		!strings.ContainsFunc(p, func(r rune) bool { return !unicode.IsPrint(r) })
}

// plainText makes untrusted text safe in a sentence of a comment: one line, no markup, no
// mention, nothing that looks like a credential, and no more than about max bytes.
func plainText(s string, max int) string {
	s = strings.Join(strings.Fields(printable(s, max)), " ")
	return strings.NewReplacer("<", "‹", ">", "›", "[", "(", "]", ")", "`", "'",
		"@", "@\u200b").Replace(s)
}

// codeText is for text shown in a code block, which it cannot end.
func codeText(s string, max int) string {
	s = strings.TrimSpace(printable(s, max))
	return strings.NewReplacer("```", "'''", "<!--", "<! --", "@", "@\u200b").Replace(s)
}

func printable(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\t' || unicode.IsPrint(r) {
			return r
		}
		return -1
	}, observability.RedactText(strings.ToValidUTF8(s, "\uFFFD")))
	if len(s) > max {
		s = strings.ToValidUTF8(s[:max], "") + "…"
	}
	return s
}
