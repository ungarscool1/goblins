package e2e

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/ungarscool1/goblins/internal/core"
)

// ticketFile is what the example provider keeps: see examples/external-provider.
type ticketFile struct {
	Issues        []map[string]any  `json:"issues,omitempty"`
	Comments      []map[string]any  `json:"comments,omitempty"`
	Permissions   map[string]string `json:"permissions,omitempty"`
	Notifications []map[string]any  `json:"notifications,omitempty"`
}

type tickets struct {
	t    *testing.T
	path string
}

func (f tickets) read() (out ticketFile) {
	f.t.Helper()
	data, err := os.ReadFile(f.path)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := json.Unmarshal(data, &out); err != nil {
		f.t.Fatal(err)
	}
	return out
}

func (f tickets) write(s ticketFile) {
	f.t.Helper()
	data, err := json.Marshal(s)
	if err != nil {
		f.t.Fatal(err)
	}
	if err := os.WriteFile(f.path, data, 0o600); err != nil {
		f.t.Fatal(err)
	}
}

func (f tickets) comment(login, body string) {
	f.t.Helper()
	s := f.read()
	now := time.Now().UTC()
	s.Comments = append(s.Comments, map[string]any{
		"id": fmt.Sprintf("h%d", len(s.Comments)), "body": body,
		"issue":      map[string]any{"container": "OPS", "id": "1"},
		"author":     map[string]any{"id": login, "login": login, "type": "human"},
		"created_at": now, "updated_at": now})
	f.write(s)
}

func (f tickets) last() string {
	f.t.Helper()
	cs := f.read().Comments
	if len(cs) == 0 {
		return ""
	}
	return cs[len(cs)-1]["body"].(string)
}

// externalSetup puts a project's tickets in the example provider, built as its own module and
// known to Goblins only by its path in the configuration.
func externalSetup(t *testing.T, allow string) (*env, tickets, jiraStep) {
	t.Helper()
	e := setup(t)
	bin := filepath.Join(e.root, "file-provider")
	cmd := exec.Command("go", "build", "-o", bin, ".")
	cmd.Dir = "../../examples/external-provider"
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	f := tickets{t, filepath.Join(e.root, "tickets.json")}
	now := time.Now().UTC()
	f.write(ticketFile{Permissions: map[string]string{"lead": "write"},
		Issues: []map[string]any{{"ref": map[string]any{"container": "OPS", "id": "1"},
			"title": "Add the feature", "body": "Please add the feature.", "open": true,
			"author":     map[string]any{"id": "lead", "login": "lead", "type": "human"},
			"created_at": now, "updated_at": now}}})

	inst := func(file, more string) string {
		return fmt.Sprintf("  tickets: {type: external, options: {command: %s, "+
			"settings: {file: %s}%s}}\n", bin, file, more)
	}
	cfg := string(e.cfgYAML)
	for _, r := range [][2]string{
		{"trackers:\n", "trackers:\n" + inst(f.path, ", containers: [OPS], allow: ["+allow+"]")},
		{"event_sources:\n", "notifications:\n" + inst(filepath.Join(e.root, "notes.json"), "") +
			"event_sources:\n" + inst(f.path, ", containers: [OPS], allow: [events.poll]")},
		{"    tracker: forge\n", "    tracker: tickets\n    tracker_container: OPS\n" +
			"    notification: tickets\n    poll_interval: 1ms\n"},
		{"    event_sources: [forge]\n", "    event_sources: [tickets, forge]\n"},
	} {
		cfg = strings.Replace(cfg, r[0], r[1], 1)
	}
	e.cfgYAML = []byte(cfg)
	e.sys.Close()
	e.boot()
	t.Cleanup(func() { e.sys.Close() })
	return e, f, func(want core.State) core.Task {
		t.Helper()
		time.Sleep(5 * time.Millisecond)
		e.settle()
		got, err := e.store.FindTask(ctx, "app", core.Subject{Kind: core.SubjectIssue,
			Provider: "tickets", Container: "OPS", ExternalID: "1"})
		if err != nil {
			t.Fatal(err)
		}
		if got.State != want {
			t.Fatalf("state = %s (%q), want %s", got.State, got.Reason, want)
		}
		return got
	}
}

// A provider nobody compiled in takes a ticket all the way to a draft pull request, across a
// restart of the orchestrator.
func TestExternalProviderTicketToDraftPullRequest(t *testing.T) {
	e, f, step := externalSetup(t, "tracker.comment.write, tracker.comment.edit, "+
		"tracker.permissions")
	step(core.StateWaitingForUser)
	if !strings.Contains(f.last(), "Which database should it use?") {
		t.Fatalf("question: %q", f.last())
	}
	f.comment("lead", "Use Postgres please")
	got := step(core.StateDesignProposed)

	e.sys.Close()
	e.boot()
	f.comment("stranger", fmt.Sprintf("/approve-design %d", got.DesignRevision))
	step(core.StateDesignProposed)
	f.comment("lead", fmt.Sprintf("/approve-design %d", got.DesignRevision))
	done := step(core.StateCompleted)
	if done.Approval == nil || done.Approval.Approver.Login != "lead" ||
		len(e.gh.PullRequests(repo)) != 1 {
		t.Fatalf("approval %+v, %d pull requests", done.Approval, len(e.gh.PullRequests(repo)))
	}
}

// Without the operator's permission to comment, the same provider writes nothing, and the
// question goes out as a notification, through another instance of it.
func TestExternalProviderWritesOnlyWhatIsAllowed(t *testing.T) {
	e, f, step := externalSetup(t, "tracker.permissions")
	step(core.StateWaitingForUser)
	if n := len(f.read().Comments); n != 0 {
		t.Fatalf("%d comments written without permission", n)
	}
	notes := tickets{t, filepath.Join(e.root, "notes.json")}.read().Notifications
	if len(notes) == 0 || !strings.Contains(fmt.Sprint(notes), "Which database") {
		t.Fatalf("notifications = %v", notes)
	}
}
