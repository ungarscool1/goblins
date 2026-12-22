package prlens

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"path"
	"regexp"
	"strings"
	"unicode"

	"github.com/ungarscool1/goblins/internal/core"
)

const (
	// Schema is the only report version understood. See docs/adr/0013.
	Schema = "pr-lens.review/v1"

	modeDeterministic = "deterministic"

	statusComplete = "complete"
	statusPartial  = "partial"
	statusFailed   = "failed"

	sideLeft  = "LEFT"
	sideRight = "RIGHT"

	// maxReport is below what runtime.RunToCompletion keeps, so a longer report is seen to be too
	// long rather than read without its beginning.
	maxReport   = 512 << 10
	maxFindings = 50
	maxErrors   = 20
	maxTitle    = 200
	maxBody     = 2000
)

// report is what the command prints as the last line of its output. Nothing in it is trusted:
// the tool reads hostile files, so its output may say anything.
type report struct {
	Schema string `json:"schema"`
	Tool   struct {
		Name    string `json:"name"`
		Version string `json:"version"`
		Ruleset string `json:"ruleset"`
	} `json:"tool"`
	Mode     string          `json:"mode"`
	BaseSHA  string          `json:"base_sha"`
	HeadSHA  string          `json:"head_sha"`
	Status   string          `json:"status"`
	Summary  string          `json:"summary"`
	Files    []reportFile    `json:"files"`
	Findings []reportFinding `json:"findings"`
	Omitted  int             `json:"omitted_findings"`
	Errors   []reportError   `json:"errors"`
}

type reportFile struct {
	Path   string `json:"path"`
	Risk   string `json:"risk"`
	Reason string `json:"reason"`
}

type reportFinding struct {
	ID         string  `json:"id"`
	Rule       string  `json:"rule"`
	Rank       int     `json:"rank"`
	Score      float64 `json:"score"`
	Severity   string  `json:"severity"`
	Confidence float64 `json:"confidence"`
	Category   string  `json:"category"`
	Path       string  `json:"path"`
	Anchor     anchor  `json:"anchor"`
	Title      string  `json:"title"`
	Body       string  `json:"body"`
}

type anchor struct {
	Side      string `json:"side"`
	StartLine int    `json:"start_line"`
	EndLine   int    `json:"end_line"`
	LineID    string `json:"line_id"`
}

type reportError struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

func malformed(format string, args ...any) error {
	return core.Errorf(core.KindInvalid, "prlens.report", "the report is malformed: "+format,
		args...)
}

// lastLine returns the last line that is not blank. Runtimes may merge the two streams, so
// anything may come before the report.
func lastLine(out string) (string, error) {
	out = strings.TrimRight(out, " \t\r\n")
	line := out[strings.LastIndexByte(out, '\n')+1:]
	if len(line) > maxReport {
		return "", core.Errorf(core.KindInvalid, "prlens.report",
			"the report is larger than %d KiB", maxReport>>10)
	}
	if line == "" {
		return "", malformed("there is none")
	}
	return line, nil
}

// parseReport reads and checks a report about exactly the commits asked for.
func parseReport(line, base, head string) (report, error) {
	var version struct {
		Schema string `json:"schema"`
	}
	if err := json.Unmarshal([]byte(line), &version); err != nil {
		return report{}, malformed("it is not one JSON object")
	}
	if version.Schema != Schema {
		return report{}, core.Errorf(core.KindUnsupported, "prlens.report",
			"the report has schema %q, and this version reads %s", clean(version.Schema, 64), Schema)
	}
	var r report
	dec := json.NewDecoder(bytes.NewReader([]byte(line)))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&r); err != nil {
		return report{}, malformed("it does not match %s", Schema)
	}
	if _, err := dec.Token(); err != io.EOF {
		return report{}, malformed("something follows it")
	}
	if r.Mode != modeDeterministic {
		return report{}, core.Errorf(core.KindUnsupported, "prlens.report",
			"the report comes from mode %q, and only %s is accepted", clean(r.Mode, 64),
			modeDeterministic)
	}
	if err := r.succeeded(); err != nil {
		return report{}, err
	}
	if r.HeadSHA != head || r.BaseSHA != base {
		return report{}, core.Errorf(core.KindConflict, "prlens.report",
			"the report is about %s...%s, not %s...%s", clean(r.BaseSHA, 64), clean(r.HeadSHA, 64),
			base, head)
	}
	if len(r.Findings) > maxFindings {
		return report{}, malformed("it has more than %d findings", maxFindings)
	}
	seen := map[string]bool{}
	for i, f := range r.Findings {
		if err := f.valid(i + 1); err != nil {
			return report{}, malformed("finding %d: %s", i+1, err)
		}
		if seen[f.ID] {
			return report{}, malformed("finding %d: its id is not unique", i+1)
		}
		seen[f.ID] = true
	}
	return r, nil
}

func (r report) succeeded() error {
	switch r.Status {
	case statusComplete, statusPartial:
		return nil
	case statusFailed:
		return core.Errorf(core.KindUnsupported, "prlens.report", "the analysis failed%s",
			r.problems())
	}
	return malformed("unknown status")
}

// problems lists the errors of a report, for a person.
func (r report) problems() string {
	var out []string
	for _, e := range r.Errors {
		if len(out) == maxErrors {
			break
		}
		out = append(out, clean(e.Code, 64)+": "+clean(e.Message, maxTitle))
	}
	if len(out) == 0 {
		return ""
	}
	return " (" + strings.Join(out, "; ") + ")"
}

var token = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,63}$`)

func (f reportFinding) valid(rank int) error {
	switch {
	case !token.MatchString(f.ID) || !token.MatchString(f.Rule):
		return fmt.Errorf("invalid id or rule")
	case f.Rank != rank:
		return fmt.Errorf("findings are not listed by rank")
	case severityOf(f.Severity) == "":
		return fmt.Errorf("unknown severity")
	case f.Confidence < 0 || f.Confidence > 1 || f.Score < 0:
		return fmt.Errorf("confidence or score out of range")
	case !insideRepo(f.Path):
		return fmt.Errorf("invalid path")
	case f.Anchor.Side != sideLeft && f.Anchor.Side != sideRight:
		return fmt.Errorf("unknown side")
	case f.Anchor.StartLine < 1 || f.Anchor.EndLine < f.Anchor.StartLine:
		return fmt.Errorf("invalid lines")
	case strings.TrimSpace(f.Title) == "":
		return fmt.Errorf("no title")
	}
	return nil
}

func insideRepo(p string) bool {
	return p != "" && len(p) <= 4096 && path.Clean(p) == p && !path.IsAbs(p) && p != "." &&
		p != ".." && !strings.HasPrefix(p, "../") && !strings.ContainsFunc(p, unicode.IsControl) &&
		!strings.Contains(p, "`")
}

func severityOf(s string) core.ReviewSeverity {
	switch s {
	case "high":
		return core.ReviewHigh
	case "medium":
		return core.ReviewMedium
	case "low":
		return core.ReviewLow
	}
	return ""
}

func confidenceOf(c float64) core.ReviewConfidence {
	switch {
	case c >= 0.8:
		return core.ConfidenceHigh
	case c >= 0.5:
		return core.ConfidenceMedium
	}
	return core.ConfidenceLow
}

// result turns a checked report into findings, most important first.
func (r report) result() core.ReviewResult {
	source := "PR Lens " + clean(r.Tool.Version, 32)
	out := core.ReviewResult{Verdict: core.VerdictComment, Provider: source,
		PromptVersion: clean(r.Tool.Ruleset, 64), Summary: clean(r.Summary, maxBody)}
	if r.Status == statusPartial {
		out.Summary = strings.TrimSpace(out.Summary + " Incomplete" + r.problems() + ".")
	}
	if r.Omitted > 0 {
		out.Summary += fmt.Sprintf(" %d findings of lower rank are left out.", r.Omitted)
	}
	for _, f := range r.Findings {
		finding := core.ReviewFinding{ID: f.ID, Path: f.Path, Line: f.Anchor.StartLine,
			Severity: severityOf(f.Severity), Confidence: confidenceOf(f.Confidence),
			HeadSHA: r.HeadSHA, Provenance: source + " " + clean(r.Tool.Ruleset, 64)}
		where := ""
		if f.Anchor.Side == sideLeft {
			// Lines of a finding are those of the new file, which no longer has this one.
			finding.Line = 0
			where = fmt.Sprintf(", removed line %d", f.Anchor.StartLine)
		}
		finding.Body = strings.TrimSpace(fmt.Sprintf("%s\n\n%s\n\n(PR Lens, rule %s%s)",
			clean(f.Title, maxTitle), clean(f.Body, maxBody), f.Rule, where))
		out.Findings = append(out.Findings, finding)
	}
	return out
}

// clean makes a report's text safe to show: no control characters, mentions, markup or HTML
// comments, which mark what Goblins wrote itself, and no more than max bytes.
func clean(s string, max int) string {
	s = strings.Map(func(r rune) rune {
		switch {
		case r == '\n' || r == '\t':
			return ' '
		case !unicode.IsPrint(r):
			return -1
		}
		return r
	}, strings.ToValidUTF8(s, "\uFFFD"))
	if len(s) > max {
		s = strings.ToValidUTF8(s[:max], "") + "…"
	}
	return strings.TrimSpace(strings.NewReplacer("<", "‹", ">", "›", "@", "@\u200b", "[", "(",
		"]", ")", "`", "'").Replace(s))
}
