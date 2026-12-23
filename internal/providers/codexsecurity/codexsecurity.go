// Package codexsecurity is a core.SecurityReviewer that says which of OpenAI's security reviews
// Goblins may use. Today that is none of them, and it never starts one. The documentation behind
// each answer, and what would have to change, are in docs/adr/0015.
package codexsecurity

import (
	"context"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/providers"
)

const typeName = "codex-security"

// Provider implements core.SecurityReviewer. It looks at no login: whether one exists says
// nothing about what it entitles to, and nothing offline does.
type Provider struct{ name string }

// New returns a provider.
func New(name string) *Provider { return &Provider{name: name} }

// Register adds the provider to a registry.
func Register(r *providers.Registry) {
	r.Register(providers.KindReview, typeName, func(name string, _ providers.Deps,
		opts providers.Options) (any, error) {
		if len(opts) > 0 {
			return nil, core.Errorf(core.KindInvalid, "codexsecurity.config", "%s takes no options: "+
				"it runs nothing, so a key, a login or an image would have no effect", typeName)
		}
		return New(name), nil
	})
}

// Info implements core.Provider.
func (p *Provider) Info() core.ProviderInfo {
	return core.ProviderInfo{Kind: core.ProviderReview, Type: typeName, Name: p.name,
		ContractVersion: core.ContractVersion,
		Capabilities:    []core.Capability{core.CapReviewSecurity}}
}

// Entitlements implements core.SecurityReviewer.
func (p *Provider) Entitlements(context.Context, core.ExecutionRuntime) ([]core.Entitlement,
	error) {
	return []core.Entitlement{
		{Capability: core.SecurityStandardReview, State: core.EntitlementUnavailable,
			Reason: "a standard Codex review is not a security review. To have one, list a " +
				"codex-cli agent under stages.reviewers"},
		{Capability: core.SecurityService, State: core.EntitlementUnknown,
			Reason: "OpenAI documents no way to check Codex Security access without starting a " +
				"scan, and Goblins has no safe way to run one yet"},
		{Capability: core.SecurityTrustedAccess, State: core.EntitlementUnavailable,
			Reason: "a person's Daybreak approval covers neither API keys nor unattended use, as " +
				"each session wants their physical security key. An organization's approval " +
				"cannot be checked beforehand, and Goblins has no safe way to use one yet"},
	}, nil
}

// Audit implements core.SecurityReviewer by refusing, whatever is asked.
func (p *Provider) Audit(context.Context, core.SecurityRequest) (core.SecurityReport, error) {
	return core.SecurityReport{}, core.Errorf(core.KindUnsupported, "codexsecurity.audit",
		"Goblins cannot run a Codex Security review yet")
}
