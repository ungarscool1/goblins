package codexsecurity_test

import (
	"context"
	"testing"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/providers"
	"github.com/ungarscool1/goblins/internal/providers/codexsecurity"
	"github.com/ungarscool1/goblins/internal/providers/contract"
)

// Until ADR 0015 is revised, no capability is available, and each says why.
func TestNothingIsAvailableYet(t *testing.T) {
	p := codexsecurity.New("audit")
	contract.Security(t, p)
	all, err := p.Entitlements(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range all {
		if e.State == core.EntitlementAvailable || e.Unattended {
			t.Errorf("%s is reported as usable", e.Capability)
		}
	}
	if _, err := p.Audit(context.Background(), core.SecurityRequest{}); !core.IsKind(err,
		core.KindUnsupported) {
		t.Errorf("audit: %v", err)
	}
}

func TestItRefusesAKey(t *testing.T) {
	r := providers.NewRegistry()
	codexsecurity.Register(r)
	for name, opts := range map[string]providers.Options{"a key": {"api_key_env": "X"},
		"an image": {"image": "x"}} {
		if _, err := r.Build(providers.KindReview, "codex-security", "a", providers.Deps{},
			opts); !core.IsKind(err, core.KindInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := providers.As[core.SecurityReviewer](r, providers.KindReview, "codex-security", "a",
		providers.Deps{}, nil); err != nil {
		t.Error(err)
	}
	// It is no reviewer, so it cannot stand in for the independent review.
	if _, err := providers.As[core.ReviewProvider](r, providers.KindReview, "codex-security", "a",
		providers.Deps{}, nil); err == nil {
		t.Error("it passes for an independent reviewer")
	}
}
