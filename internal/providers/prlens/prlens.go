// Package prlens is a ReviewProvider that runs PR Lens' deterministic analysis, without its
// desktop app, and turns what it prints into findings. See docs/adr/0013.
//
// It adds to a review and is never one by itself. No model is called and no credential is
// needed, so the command runs in a sandbox: no login, no token, no network, a read-only
// checkout. Goblins neither ships nor requires it.
package prlens

import (
	"context"
	"strconv"
	"time"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/providers"
	rt "github.com/ungarscool1/goblins/internal/runtime"
)

const (
	typeName       = "pr-lens"
	defaultCommand = "pr-lens-review"
	defaultTimeout = 10 * time.Minute
	defaultMax     = 20
)

// Options configures a provider.
type Options struct {
	// Image holds the command, Git and nothing secret.
	Image string
	// Command is what to run; the commits are added as arguments.
	Command []string
	Timeout time.Duration
	// MaxFindings is how many findings to ask for, the highest ranked first.
	MaxFindings int
	// CacheDir keeps reports by commit. Empty means none are kept.
	CacheDir string
}

// Provider implements core.ReviewProvider.
type Provider struct {
	name  string
	opts  Options
	cache cache
}

// New returns a provider.
func New(name string, o Options) *Provider {
	if len(o.Command) == 0 {
		o.Command = []string{defaultCommand}
	}
	if o.Timeout == 0 {
		o.Timeout = defaultTimeout
	}
	if o.MaxFindings == 0 {
		o.MaxFindings = defaultMax
	}
	return &Provider{name: name, opts: o, cache: cache{dir: o.CacheDir}}
}

// Register adds the provider to a registry.
func Register(r *providers.Registry) {
	r.Register(providers.KindReview, typeName, func(name string, deps providers.Deps,
		opts providers.Options) (any, error) {
		o := Options{Image: opts.String("image"), Command: opts.Strings("command"),
			MaxFindings: opts.Int("max_findings", defaultMax), CacheDir: cacheDir(deps.DataDir)}
		if o.Image == "" {
			return nil, core.Errorf(core.KindInvalid, "prlens.config", "image is required")
		}
		if o.MaxFindings < 1 || o.MaxFindings > maxFindings {
			return nil, core.Errorf(core.KindInvalid, "prlens.config",
				"max_findings must be between 1 and %d", maxFindings)
		}
		if t := opts.String("timeout"); t != "" {
			d, err := time.ParseDuration(t)
			if err != nil || d <= 0 {
				return nil, core.Errorf(core.KindInvalid, "prlens.config", "invalid timeout %q", t)
			}
			o.Timeout = d
		}
		return New(name, o), nil
	})
}

// Info implements core.Provider.
func (p *Provider) Info() core.ProviderInfo {
	return core.ProviderInfo{Kind: core.ProviderReview, Type: typeName, Name: p.name,
		ContractVersion: core.ContractVersion,
		Capabilities:    []core.Capability{core.CapReviewWorkspace, core.CapReviewAdvisory}}
}

// Review implements core.ReviewProvider. A commit range is analyzed once: later reviews of it
// read the kept report, which is checked again like any other.
func (p *Provider) Review(ctx context.Context, req core.ReviewRequest) (core.ReviewResult,
	error) {
	if req.HeadSHA == "" || req.BaseSHA == "" || req.Runtime == nil {
		return core.ReviewResult{}, core.Errorf(core.KindInvalid, "prlens.review",
			"a checkout and its commits are required")
	}
	key := p.cacheKey(req)
	if line, ok := p.cache.get(key); ok {
		if r, err := parseReport(line, req.BaseSHA, req.HeadSHA); err == nil {
			return r.result(), nil
		}
	}
	line, err := p.run(ctx, req)
	if err != nil {
		return core.ReviewResult{}, err
	}
	r, err := parseReport(line, req.BaseSHA, req.HeadSHA)
	if err != nil {
		return core.ReviewResult{}, err
	}
	p.cache.put(key, line)
	return r.result(), nil
}

// run executes the command and returns its report line, unchecked.
func (p *Provider) run(ctx context.Context, req core.ReviewRequest) (string, error) {
	workspace := req.Workspace
	workspace.ReadOnly = true
	command := append(append([]string{}, p.opts.Command...), "--repo", req.WorkDir,
		"--base", req.BaseSHA, "--head", req.HeadSHA,
		"--max-findings", strconv.Itoa(p.opts.MaxFindings))
	res, err := rt.RunToCompletion(ctx, req.Runtime, core.WorkloadSpec{
		Name: req.WorkloadName, Image: p.opts.Image, Command: command,
		// Outside the checkout, so no tool finds configuration of the repository around it.
		WorkDir: "/tmp", Env: map[string]string{"HOME": "/tmp"},
		Mounts: []core.Mount{workspace}, Network: core.NetworkNone, Labels: req.Labels,
		Timeout: p.opts.Timeout, Security: core.SecurityProfile{ReadOnlyRoot: true},
	})
	if err != nil {
		return "", err
	}
	if res.Status.Phase == core.WorkloadTimedOut {
		return "", core.Errorf(core.KindTimeout, "prlens.review",
			"the analysis exceeded its time limit of %s", p.opts.Timeout)
	}
	line, err := lastLine(res.Stdout)
	if res.Status.Phase == core.WorkloadSucceeded {
		return line, err
	}
	// A failed analysis says why in its report. Anything else did not get that far.
	if err == nil {
		if _, perr := parseReport(line, req.BaseSHA, req.HeadSHA); core.IsKind(perr,
			core.KindUnsupported) {
			return "", perr
		}
	}
	return "", core.Errorf(core.KindUnsupported, "prlens.review",
		"the analysis did not run (exit %d); is the command in the image?", res.Status.ExitCode)
}

func (p *Provider) cacheKey(req core.ReviewRequest) string {
	parts := []string{Schema, p.name, p.opts.Image, strconv.Itoa(p.opts.MaxFindings),
		req.Repo.Slug, req.BaseSHA, req.HeadSHA}
	return core.Digest(append(parts, p.opts.Command...)...)
}

var _ core.ReviewProvider = (*Provider)(nil)
