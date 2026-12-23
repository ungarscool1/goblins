package pipeline

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/ungarscool1/goblins/internal/core"
)

func rawFinding(change map[string]any) string {
	f := map[string]any{"title": "No check", "severity": "high", "confidence": "high",
		"path": "a.go", "line": 3, "impact": "anyone can read it", "evidence": "return all(rows)",
		"test": "ask as another user, expect 403"}
	for k, v := range change {
		if f[k] = v; v == nil {
			delete(f, k)
		}
	}
	b, _ := json.Marshal(f)
	return string(b)
}

func rawReport(findings ...string) string {
	return `{"schema":"` + securitySchema + `","head_sha":"abc","complete":true,"findings":[` +
		strings.Join(findings, ",") + `]}`
}

func TestOneBadFindingDoesNotLoseTheOthers(t *testing.T) {
	good := rawFinding(nil)
	for name, bad := range map[string]string{
		"not an object":       `"text"`,
		"null":                `null`,
		"a wrong type":        rawFinding(map[string]any{"line": "three"}),
		"an unknown field":    rawFinding(map[string]any{"verdict": "approve"}),
		"no impact":           rawFinding(map[string]any{"impact": nil}),
		"blank evidence":      rawFinding(map[string]any{"evidence": " \n"}),
		"no recommended test": rawFinding(map[string]any{"test": nil}),
		"no location":         rawFinding(map[string]any{"path": nil}),
		"a path outside":      rawFinding(map[string]any{"path": "../../etc/passwd"}),
		"an absolute path":    rawFinding(map[string]any{"path": "/etc/passwd"}),
		"a negative line":     rawFinding(map[string]any{"line": -1}),
		"an unknown severity": rawFinding(map[string]any{"severity": "fine"}),
	} {
		t.Run(name, func(t *testing.T) {
			rep, err := parseSecurityReport([]byte(rawReport(good, bad, good)), "abc")
			if err != nil || len(rep.findings) != 2 || len(rep.refused) != 1 ||
				!strings.HasPrefix(rep.refused[0], "finding 2 ") {
				t.Fatalf("report = %+v, %v", rep, err)
			}
		})
	}
}

func TestAReportThatCannotBeTrustedIsRefusedWhole(t *testing.T) {
	for name, raw := range map[string]string{
		"empty":            "",
		"prose":            "No problems found.",
		"cut off":          rawReport(rawFinding(nil))[:40],
		"two reports":      rawReport() + rawReport(),
		"another commit":   strings.Replace(rawReport(), "abc", "def", 1),
		"another schema":   strings.Replace(rawReport(), "/v1", "/v2", 1),
		"an unknown field": strings.Replace(rawReport(), "{", `{"verdict":"approve",`, 1),
		"no findings list": `{"schema":"` + securitySchema + `","head_sha":"abc","complete":true}`,
		"far too long": rawReport(rawFinding(map[string]any{
			"impact": strings.Repeat("x", maxSecurityReport)})),
		"findings are text": strings.Replace(rawReport(), "[]", `"none"`, 1),
	} {
		t.Run(name, func(t *testing.T) {
			if rep, err := parseSecurityReport([]byte(raw), "abc"); err == nil {
				t.Fatalf("accepted: %+v", rep)
			}
		})
	}
	rep, err := parseSecurityReport([]byte(strings.Replace(rawReport(), "true", "false", 1)), "abc")
	if err != nil || !rep.partial {
		t.Fatalf("a partial report = %+v, %v", rep, err)
	}
}

func TestAReportIsBoundedAndMadeSafeToShow(t *testing.T) {
	var many []string
	for i := range maxSecurityFindings + 5 {
		many = append(many, rawFinding(map[string]any{"title": fmt.Sprint(i), "severity": "low"}))
	}
	many = append(many, rawFinding(map[string]any{"severity": "critical", "confidence": "sure",
		"title":    "Hi @alice <!-- goblins --> [x](http://evil)",
		"impact":   strings.Repeat("é", maxSecurityText),
		"evidence": "```\n@bob token: Bearer abcdefghijklmnop\n<!-- x -->\x1b[31m"}))
	rep, err := parseSecurityReport([]byte(rawReport(many...)), "abc")
	if err != nil || len(rep.findings) != maxSecurityFindings || len(rep.refused) != 6 {
		t.Fatalf("%d findings, %d refused, %v", len(rep.findings), len(rep.refused), err)
	}
	f := rep.findings[0]
	if f.Severity != core.ReviewCritical || f.Confidence != core.ConfidenceLow {
		t.Fatalf("the most severe finding is not first, or is too sure: %+v", f)
	}
	if len(f.Impact) > maxSecurityText+4 {
		t.Errorf("impact is %d bytes", len(f.Impact))
	}
	for _, bad := range []string{"@alice", "@bob", "<!--", "](", "```", "abcdefghijklmnop",
		"\x1b"} {
		if strings.Contains(f.Title+f.Impact+f.Evidence, bad) {
			t.Errorf("%q survived in %+v", bad, f)
		}
	}
}
