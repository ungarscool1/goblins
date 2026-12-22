package prlens_test

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/providers"
	"github.com/ungarscool1/goblins/internal/providers/contract"
	"github.com/ungarscool1/goblins/internal/providers/fake"
	"github.com/ungarscool1/goblins/internal/providers/prlens"
)

var (
	base = strings.Repeat("b", 40)
	head = strings.Repeat("a", 40)
)

func localRuntime(t *testing.T) *fake.ProcessRuntime {
	t.Helper()
	return fake.NewProcessRuntime("r", t.TempDir(), "")
}

func request(rt core.ExecutionRuntime) core.ReviewRequest {
	return core.ReviewRequest{IdempotencyKey: "k", WorkloadName: "w", Runtime: rt, BaseSHA: base,
		HeadSHA: head, Repo: core.RepoRef{Slug: "me/app"}, WorkDir: "/workspace/repo",
		Workspace: core.Mount{Volume: "review", Target: "/workspace"}}
}

func provider(t *testing.T, fixture, cache string) *prlens.Provider {
	t.Helper()
	script, err := filepath.Abs("testdata/pr-lens-review")
	if err != nil {
		t.Fatal(err)
	}
	return prlens.New("lens", prlens.Options{Image: "i", CacheDir: cache,
		Command: []string{"sh", script, "--fixture", fixture}})
}

// ready fills in what the orchestrator gives a provider asking for a checkout.
type ready struct {
	*prlens.Provider
	rt core.ExecutionRuntime
}

func (r ready) Review(ctx context.Context, _ core.ReviewRequest) (core.ReviewResult, error) {
	return r.Provider.Review(ctx, request(r.rt))
}

func TestContract(t *testing.T) {
	contract.Review(t, ready{provider(t, "ok", ""), localRuntime(t)})
}

func TestRankedFindings(t *testing.T) {
	rt := localRuntime(t)
	res, err := provider(t, "ok", "").Review(context.Background(), request(rt))
	if err != nil {
		t.Fatal(err)
	}
	if res.Verdict != core.VerdictComment || res.Provider != "PR Lens 0.1.0" ||
		!strings.Contains(res.Summary, "Go are not in the impact map") {
		t.Fatalf("result = %+v", res)
	}
	if len(res.Findings) != 2 {
		t.Fatalf("findings = %+v", res.Findings)
	}
	secret, impact := res.Findings[0], res.Findings[1]
	if secret.Path != "src/config.ts" || secret.Line != 2 || secret.Severity != core.ReviewHigh ||
		secret.Confidence != core.ConfidenceHigh || secret.HeadSHA != head || secret.ID == "" {
		t.Errorf("first finding = %+v", secret)
	}
	// A call graph is a hint: low confidence keeps it from starting a correction round.
	if impact.Path != "src/session.ts" || impact.Line != 5 ||
		impact.Severity != core.ReviewMedium || impact.Confidence != core.ConfidenceLow ||
		!strings.Contains(impact.Body, "route1") {
		t.Errorf("second finding = %+v", impact)
	}
}

func TestRunsInASandbox(t *testing.T) {
	rt := localRuntime(t)
	if _, err := provider(t, "ok", "").Review(context.Background(), request(rt)); err != nil {
		t.Fatal(err)
	}
	s := rt.Specs[0]
	if s.Trust != core.TrustSandbox || s.Network != core.NetworkNone || len(s.Secrets) != 0 ||
		len(s.TestSecrets) != 0 || !s.Security.ReadOnlyRoot {
		t.Errorf("spec = %+v", s)
	}
	if len(s.Mounts) != 1 || !s.Mounts[0].ReadOnly || strings.HasPrefix(s.WorkDir, "/workspace") {
		t.Errorf("mounts = %+v, workdir = %s", s.Mounts, s.WorkDir)
	}
	want := "--repo /workspace/repo --base " + base + " --head " + head + " --max-findings 20"
	if got := strings.Join(s.Command, " "); !strings.HasSuffix(got, want) {
		t.Errorf("command = %s", got)
	}
}

func TestUnusableOutputIsRefused(t *testing.T) {
	for fixture, want := range map[string]struct {
		kind core.ErrorKind
		says string
	}{
		"stale":     {core.KindConflict, "not " + base + "..." + head},
		"truncated": {core.KindInvalid, "malformed"},
		"text":      {core.KindInvalid, "malformed"},
		"oversized": {core.KindInvalid, "larger than"},
		"huge":      {core.KindInvalid, "larger than"},
		"model":     {core.KindUnsupported, "only deterministic is accepted"},
		"v2":        {core.KindUnsupported, "pr-lens.review/v2"},
		"failed":    {core.KindUnsupported, "EXEC_FAILED"},
		"crash":     {core.KindUnsupported, "exit 3"},
	} {
		t.Run(fixture, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			res, err := provider(t, fixture, dir).Review(context.Background(),
				request(localRuntime(t)))
			if !core.IsKind(err, want.kind) || !strings.Contains(core.UserMessage(err), want.says) {
				t.Errorf("error = %v (%s)", err, core.KindOf(err))
			}
			if len(res.Findings) != 0 {
				t.Errorf("findings = %+v", res.Findings)
			}
			if kept, _ := os.ReadDir(dir); len(kept) != 0 {
				t.Errorf("an unusable report was kept: %v", kept)
			}
		})
	}
}

func TestACommandThatIsNotInstalled(t *testing.T) {
	p := prlens.New("lens", prlens.Options{Image: "i",
		Command: []string{"sh", "-c", "no-such-pr-lens-review"}})
	_, err := p.Review(context.Background(), request(localRuntime(t)))
	if !core.IsKind(err, core.KindUnsupported) || !strings.Contains(err.Error(), "in the image") {
		t.Fatalf("error = %v", err)
	}
}

func TestACommitRangeIsAnalyzedOnce(t *testing.T) {
	rt, dir := localRuntime(t), t.TempDir()
	review := func(req core.ReviewRequest) core.ReviewResult {
		t.Helper()
		// A new provider each time, as after a restart.
		res, err := provider(t, "ok", dir).Review(context.Background(), req)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	first, again := review(request(rt)), review(request(rt))
	if len(rt.Specs) != 1 || len(again.Findings) != len(first.Findings) {
		t.Fatalf("runs = %d, findings = %d", len(rt.Specs), len(again.Findings))
	}
	moved := request(rt)
	moved.HeadSHA = strings.Repeat("c", 40)
	if review(moved); len(rt.Specs) != 2 {
		t.Fatalf("a new head was not analyzed: %d runs", len(rt.Specs))
	}
	other := request(rt)
	other.Repo.Slug = "me/other"
	if review(other); len(rt.Specs) != 3 {
		t.Fatalf("another repository shares the report: %d runs", len(rt.Specs))
	}

	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil || len(files) != 3 {
		t.Fatalf("files = %v, %v", files, err)
	}
	for _, f := range files {
		if err := os.WriteFile(f, []byte("{"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if review(request(rt)); len(rt.Specs) != 4 {
		t.Fatalf("a damaged report was used: %d runs", len(rt.Specs))
	}
}

func TestFactory(t *testing.T) {
	r := providers.NewRegistry()
	prlens.Register(r)
	build := func(o providers.Options) error {
		_, err := providers.As[core.ReviewProvider](r, providers.KindReview, "pr-lens", "lens",
			providers.Deps{DataDir: t.TempDir()}, o)
		return err
	}
	if err := build(providers.Options{"image": "i", "timeout": "5m", "max_findings": 10,
		"command": []any{"node", "/app/pr-lens-review.cjs"}}); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []providers.Options{{}, {"image": "i", "timeout": "soon"},
		{"image": "i", "timeout": "-1m"}, {"image": "i", "max_findings": 51},
		{"image": "i", "max_findings": 0}} {
		if err := build(bad); !core.IsKind(err, core.KindInvalid) {
			t.Errorf("%v accepted: %v", bad, err)
		}
	}
}

// TestRealCommand runs an actual build of PR Lens' command on an actual range, without a model
// or a network. It is skipped unless told where they are:
//
//	GOBLINS_PRLENS=/path/pr-lens-review.cjs GOBLINS_PRLENS_REPO=/path/repo \
//	GOBLINS_PRLENS_RANGE=<base sha>...<head sha> go test -run RealCommand -v ./internal/providers/prlens/
func TestRealCommand(t *testing.T) {
	script, repo := os.Getenv("GOBLINS_PRLENS"), os.Getenv("GOBLINS_PRLENS_REPO")
	from, to, ok := strings.Cut(os.Getenv("GOBLINS_PRLENS_RANGE"), "...")
	if script == "" || repo == "" || !ok {
		t.Skip("set GOBLINS_PRLENS, GOBLINS_PRLENS_REPO and GOBLINS_PRLENS_RANGE")
	}
	req := request(localRuntime(t))
	req.WorkDir, req.BaseSHA, req.HeadSHA = repo, from, to
	p := prlens.New("lens", prlens.Options{Image: "i", Command: []string{"node", script}})
	res, err := p.Review(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("%s: %s", res.Provider, res.Summary)
	for _, f := range res.Findings {
		t.Logf("[%s, %s] %s:%d %s", f.Severity, f.Confidence, f.Path, f.Line, f.Body)
	}
}
