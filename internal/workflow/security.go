package workflow

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/ungarscool1/goblins/internal/core"
)

// SecurityPolicy is what a merge needs when a project has a security review.
type SecurityPolicy struct {
	// Required means that a high-risk commit nobody audited is not ready.
	Required bool
	// BoundaryChecks are validation checks that have to pass before a sensitive finding can be
	// signed off. Empty means that it cannot be.
	BoundaryChecks []string
	// MinSeverity is from where a finding is sensitive. Empty means high.
	MinSeverity core.ReviewSeverity
}

func (p SecurityPolicy) sensitive(f core.SecurityFinding) bool {
	floor := p.MinSeverity.Rank()
	if floor == 0 {
		floor = core.ReviewHigh.Rank()
	}
	// Whatever its confidence: being unsure of a serious problem is a reason to have a person look.
	return f.Severity.Rank() >= floor
}

// recordSecurity keeps how the security review of a commit ended. It reports whether the task
// stopped there. Without a record, as when the project no longer has an auditor, the last one
// stays, and with it what the gate still asks for.
func (m *machine) recordSecurity(rec *core.SecurityRecord) bool {
	if rec == nil {
		return false
	}
	next := *rec
	next.At = m.f.Now
	if prev := m.t.Security; prev != nil {
		next.SensitiveSHA = prev.SensitiveSHA
	}
	if next.Unreadable > 0 || slices.ContainsFunc(next.Findings, m.p.Merge.Security.sensitive) {
		next.SensitiveSHA = next.SHA
	}
	m.t.Security, m.changed = &next, true
	if !next.Stops() {
		return false
	}
	// The review stays the current job, so resuming checks again and goes on from there.
	why := "a required security review could not be done: " + next.Reason
	if next.Status == core.SecurityNeedsPerson {
		why = "the security review needs a person to authenticate. Goblins cannot do that and " +
			"did not try: " + next.Reason
	}
	m.block(why)
	return true
}

// securityReasons is what a security review leaves to do before a merge. None of it can be
// settled by a reviewer, only by the project's own checks and by people.
func securityReasons(in GateInput, sha string) []string {
	rec, policy := in.Task.Security, in.Policy.Security
	current := rec != nil && rec.SHA == sha
	var why []string
	done := current &&
		(rec.Status == core.SecurityCompleted || rec.Status == core.SecurityNotNeeded)
	if policy.Required && !done {
		why = append(why, "the required security review of this commit has not been done")
	}
	if !needsSignOff(rec, sha) {
		return why
	}
	why = append(why, boundaryReasons(in.Task, policy.BoundaryChecks, sha)...)
	if !signedOff(in, rec.At, sha) {
		why = append(why, "the security review left something for a person to decide: someone "+
			"with access has to approve this commit, after that review")
	}
	return why
}

// needsSignOff says whether an audit raised something sensitive on this pull request, or did not
// cover this commit in full.
func needsSignOff(rec *core.SecurityRecord, sha string) bool {
	return rec != nil && (rec.SensitiveSHA != "" || (rec.SHA == sha && rec.Partial))
}

// boundaryReasons names the boundary checks that have not passed on this very commit.
func boundaryReasons(t core.Task, names []string, sha string) []string {
	if len(names) == 0 {
		return []string{"no boundary check is configured, which a sensitive security finding needs"}
	}
	var why []string
	validated := t.ValidatedSHA == sha && t.ValidatedReport != nil
	for _, name := range names {
		if !validated || !checkPassed(*t.ValidatedReport, name) {
			why = append(why, "boundary check "+name+" has not passed on this commit")
		}
	}
	return why
}

func checkPassed(rep core.ValidationReport, name string) bool {
	found := false
	for _, c := range rep.Checks {
		if c.Name != name {
			continue
		}
		if c.Status != core.ValidationPassed || c.Optional {
			return false
		}
		found = true
	}
	return found
}

// signedOff looks for a standing approval of this commit given once the audit's outcome was
// known. An approval with no known time does not count.
func signedOff(in GateInput, since time.Time, sha string) bool {
	for _, r := range activeVerdicts(in.Result.Reviews) {
		if countsAsApproval(r, in, sha) && r.At.After(since) {
			return true
		}
	}
	return false
}

// riskCategories adds the high-risk areas of this commit to the sensitive ones its paths show.
func riskCategories(categories []string, rec *core.SecurityRecord, sha string) []string {
	if rec == nil || rec.SHA != sha {
		return categories
	}
	for _, a := range rec.Areas {
		if !slices.Contains(categories, a) {
			categories = append(categories, a)
		}
	}
	return categories
}

// RenderSecurity says how the security review of a commit ended, for the pull request and the
// status comment.
func RenderSecurity(r core.SecurityRecord) string {
	var b strings.Builder
	fmt.Fprintf(&b, "Security review of `%s`: ", r.SHA)
	switch r.Status {
	case core.SecurityCompleted:
		fmt.Fprintf(&b, "completed by %s (%s), %s", r.Provider, r.Capability,
			countFindings(len(r.Findings)))
		if r.Unreadable > 0 {
			fmt.Fprintf(&b, ". Findings that could not be used: %d", r.Unreadable)
		}
		if r.Partial {
			b.WriteString(". It did not cover the whole change")
		}
	case core.SecurityNotNeeded:
		b.WriteString("not needed, as no high-risk area is touched")
	case core.SecurityNeedsPerson:
		b.WriteString("**waiting for a person** to authenticate. " + r.Reason)
	default:
		fmt.Fprintf(&b, "**%s**. %s", r.Status, r.Reason)
	}
	out := strings.TrimSuffix(b.String(), ".") + "."
	if len(r.Areas) > 0 {
		out += " High-risk areas: " + strings.Join(r.Areas, ", ") + "."
	}
	return out
}

func countFindings(n int) string {
	switch n {
	case 0:
		return "no findings"
	case 1:
		return "1 finding"
	}
	return fmt.Sprintf("%d findings", n)
}
