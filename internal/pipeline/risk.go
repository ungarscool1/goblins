package pipeline

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/ungarscool1/goblins/internal/workflow"
)

// RiskRule says what puts a change in a high-risk area: a file it touches, or a line its diff
// shows. Lines are matched whether they are added, removed or around a change, as removing a
// check is as risky as writing one.
type RiskRule struct {
	Area  string
	Paths []string
	Lines []*regexp.Regexp
}

// hiddenArea is what a change is in when part of it cannot be read. Otherwise a pull request
// could avoid the rules by being long, or by marking its files as binary.
const hiddenArea = "content that cannot be read here"

func lineRules(patterns ...string) []*regexp.Regexp {
	return []*regexp.Regexp{regexp.MustCompile("(?i)" + strings.Join(patterns, "|"))}
}

// builtinRisk always applies. It is broad on purpose: a needless audit costs less than a missed
// one. Nothing in a pull request can turn a rule off, only make more of them match.
var builtinRisk = []RiskRule{
	{Area: "authentication",
		Paths: []string{"**/*auth*", "**/*auth*/**", "**/*login*", "**/*session*",
			"**/*password*", "**/*credential*"},
		Lines: lineRules(`authenticat`, `password`, `passwd`, `bcrypt|argon2|scrypt`,
			`webauthn|passkey|\btotp\b|\bmfa\b`, `session_?-?(id|token|cookie|secret)`,
			`set-cookie`, `\blog_?-?(in|out)\b`, `bearer\s`)},
	{Area: "authorization boundaries",
		Paths: []string{"**/*permission*", "**/*rbac*", "**/*policy*", "**/*acl*", "**/CODEOWNERS"},
		Lines: lineRules(`authoriz`, `permission`, `\brbac\b`, `\bacls?\b`, `is_?admin`,
			`privileg`, `access_?-?\s?control`, `tenant_?-?id`, `\bcsrf\b|\bcors\b`,
			`set(e?uid|e?gid)\b`, `\bsudo\b`, `clusterrole|rolebinding`)},
	{Area: "identity federation",
		Paths: []string{"**/*oauth*", "**/*oidc*", "**/*saml*", "**/*sso*", "**/*federat*"},
		Lines: lineRules(`oauth`, `openid`, `oidc`, `\bsaml`, `\bjwks?\b`, `id_?-?token`,
			`assume_?-?role`, `workload_?-?identity`, `federat`, `\bscim\b`)},
	{Area: "instance metadata",
		Paths: []string{"**/*imds*", "**/*metadata*"},
		Lines: lineRules(`169\.254\.\d+\.\d+`, `fd00:ec2::`, `metadata\.google\.internal`,
			`metadata-flavor`, `\bimds`, `x-aws-ec2-metadata`, `100\.100\.100\.200`)},
	{Area: "remote execution",
		Paths: []string{".*/workflows/**", "**/Dockerfile*", "**/*.sh", "**/*ssh*"},
		Lines: lineRules(`exec\.command`, `\bexecv?[pe]*\s*\(`, `os\.system`, `subprocess`,
			`child_process`, `\beval\s*\(`, `getruntime\(\)`, `processbuilder`, `popen`,
			`shell\s*[=:]\s*true`, `unserialize|pickle\.load|yaml\.load\b`, `authorized_keys`,
			`\bssh\b`, `/bin/(ba|z|da)?sh`, `curl[^|]*\|\s*(ba|z|da)?sh`)},
	{Area: "cryptography",
		Paths: []string{"**/*crypt*", "**/*crypt*/**", "**/*cipher*", "**/*signature*",
			"**/*.pem", "**/*.key", "**/*secret*"},
		Lines: lineRules(`crypto`, `cipher`, `encrypt|decrypt`, `\bhmac`, `\baes\b|\brsa\b`,
			`ecdsa|ed25519|curve25519`, `private_?-?\s?key`, `signature`, `x509`, `certificate`,
			`\bmd5\b|\bsha-?1\b`, `insecure_?-?skip_?-?verify`, `math/rand`, `\bnonce\b`)},
	{Area: "network",
		Paths: []string{"**/net/**", "**/network*/**", "**/*network*", "**/*firewall*",
			"**/*proxy*", "**/*ingress*", "**/*tls*"},
		Lines: lineRules(`\bnet\.(listen|dial)`, `listenandserve`, `http\.(client|transport)`,
			`ip6?tables|nftables`, `0\.0\.0\.0`, `networkpolicy`, `security_?-?group`,
			`firewall`, `\bproxy`, `\b(in|e)gress\b`, `\btls\b`, `\bsocket\b`,
			`host_?network|network_mode`, `\bcidr`)},
}

// riskAreas names the high-risk areas a diff touches, in order. The diff is the pinned one that
// Goblins read itself, and the rules are its own and the operator's.
func riskAreas(diff string, extra []RiskRule) []string {
	files, readable := touchedFiles(diff)
	var areas []string
	for _, r := range slices.Concat(builtinRisk, extra) {
		if !slices.Contains(areas, r.Area) && r.matches(files, diff) {
			areas = append(areas, r.Area)
		}
	}
	if !readable || len(diff) > maxDiffBytes {
		areas = append(areas, hiddenArea)
	}
	return areas
}

func (r RiskRule) matches(files []string, diff string) bool {
	if slices.ContainsFunc(files, func(f string) bool { return workflow.MatchesAny(f, r.Paths) }) {
		return true
	}
	return slices.ContainsFunc(r.Lines, func(l *regexp.Regexp) bool { return l.MatchString(diff) })
}

// opaqueLines stand for content that a diff does not show.
var opaqueLines = []string{"Binary files ", "GIT binary patch", "+Subproject commit "}

// touchedFiles lists the files a diff names, under their old and new names, and says whether
// everything in it could be read. A line of code that looks like a header only adds a file.
func touchedFiles(diff string) (files []string, readable bool) {
	readable = true
	for l := range strings.SplitSeq(diff, "\n") {
		for _, opaque := range opaqueLines {
			readable = readable && !strings.HasPrefix(l, opaque)
		}
		if f := fileIn(l); f != "" {
			files = append(files, f)
		}
	}
	return files, readable && len(files) > 0
}

// fileIn is the file a header line of a diff names, if it is one and names one.
func fileIn(line string) string {
	for _, h := range []string{"rename from ", "rename to ", "copy from ", "copy to "} {
		if name, ok := strings.CutPrefix(line, h); ok {
			return unquoted(name)
		}
	}
	for _, h := range []string{"--- ", "+++ "} {
		if name, ok := strings.CutPrefix(line, h); ok && name != "/dev/null" {
			return unprefixed(name)
		}
	}
	// Two different names on one line cannot be told apart safely, but then the lines after it
	// give each. When they are the same, they are two equal halves.
	if names, ok := strings.CutPrefix(line, "diff --git "); ok {
		half := len(names) / 2
		if name := unprefixed(names[half:]); name == unprefixed(names[:half]) {
			return name
		}
	}
	return ""
}

// unprefixed is a file name without the a/ or b/ that Git adds.
func unprefixed(name string) string {
	name = unquoted(name)
	if strings.HasPrefix(name, "a/") || strings.HasPrefix(name, "b/") {
		return name[2:]
	}
	return name
}

// unquoted undoes how Git writes names with special characters. It ends one with spaces in a tab.
func unquoted(name string) string {
	name = strings.TrimSpace(name)
	if s, err := strconv.Unquote(name); err == nil {
		return s
	}
	return name
}
