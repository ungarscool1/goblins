package workflow

import (
	"slices"

	"github.com/ungarscool1/goblins/internal/core"
)

// onEditWhilePaused applies the rules of the state the task will return to, so that
// resuming cannot continue work that the edit invalidated.
func (m *machine) onEditWhilePaused() {
	if m.awaitingDeploy() {
		m.onEditWhileAwaitingDeploy()
		return
	}
	switch m.t.ResumeState {
	case core.StateInvestigating:
		// While waiting for another task, planning has not started: it will read the edit.
		m.t.PendingInput = m.t.State != core.StateWaitingForTask
	case core.StateWaitingForUser, core.StateDesignProposed:
		m.replanOnResume()
	case core.StateAgentReady, core.StateImplementing:
		m.t.Approval = nil
		m.cancel = slices.Clone(mainKinds)
		m.progress("the requirements changed, so the approval of this design no longer applies. Goblins will revise the design and ask again once it resumes.")
		m.replanOnResume()
	case core.StatePROpen, core.StateReviewing, core.StateTesting, core.StateAwaitingReview:
		m.t.Approval = nil
		m.cancel = slices.Clone(mainKinds)
		// Blocking also clears any pause timer: this needs a person, not the clock.
		m.block("the requirements changed after a pull request was opened; a person needs to decide how to proceed")
	}
}

// replanOnResume drops the saved job, so that leaving the pause starts a planning round.
func (m *machine) replanOnResume() {
	m.t.CurrentJob = nil
	m.t.ResumeState = core.StateInvestigating
}
