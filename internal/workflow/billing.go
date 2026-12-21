package workflow

// authWords says what a person has to fix when an agent cannot authenticate: a lost login, or
// an API key, which nobody logs in to.
type authWords struct{ reason, title, comment string }

func (m *machine) authWords() authWords {
	if cur := m.t.CurrentJob; cur != nil && m.p.APIBilledKeys[cur.LimitKey] {
		return authWords{reason: "the agent's API key was refused", title: "Agent API key refused",
			comment: "Goblins paused: the agent's API key needs a person to check it on the " +
				"installation. Work resumes automatically afterwards."}
	}
	return authWords{reason: "agent login is required", title: "Agent login required",
		comment: "Goblins paused: the agent needs a person to log in again on the " +
			"installation. Work resumes automatically afterwards."}
}
