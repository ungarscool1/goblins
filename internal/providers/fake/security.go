package fake

import (
	"context"
	"encoding/json"
	"sync"

	"github.com/ungarscool1/goblins/internal/core"
)

// Security is a fake core.SecurityReviewer with scripted answers.
type Security struct {
	Name string
	mu   sync.Mutex
	// Allowed is what the account may do. Nothing by default.
	Allowed []core.Entitlement
	// Report answers an audit. Without it, one finds nothing.
	Report func(req core.SecurityRequest) (core.SecurityReport, error)
	// Audits are the requests received, refused ones included.
	Audits []core.SecurityRequest
}

// Info implements core.Provider.
func (s *Security) Info() core.ProviderInfo {
	return info(core.ProviderReview, s.Name, []core.Capability{core.CapReviewSecurity})
}

// Allow changes what the account may do from now on.
func (s *Security) Allow(e ...core.Entitlement) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Allowed = e
}

// Entitlements implements core.SecurityReviewer.
func (s *Security) Entitlements(context.Context, core.ExecutionRuntime) ([]core.Entitlement,
	error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Allowed, nil
}

// Audit implements core.SecurityReviewer.
func (s *Security) Audit(_ context.Context, req core.SecurityRequest) (core.SecurityReport,
	error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.Audits = append(s.Audits, req)
	for _, e := range s.Allowed {
		usable := e.State == core.EntitlementAvailable && e.Unattended
		if e.Capability == req.Capability && !usable {
			return core.SecurityReport{}, core.Errorf(core.KindUnsupported, "fake.audit", "%s",
				e.Reason)
		}
	}
	if s.Report != nil {
		return s.Report(req)
	}
	return core.SecurityReport{Capability: req.Capability, Data: SecurityJSON(req.HeadSHA)}, nil
}

// SecurityJSON is a complete report with the given findings, each of any shape.
func SecurityJSON(sha string, findings ...any) []byte {
	b, err := json.Marshal(map[string]any{"schema": "goblins.security-report/v1", "head_sha": sha,
		"complete": true, "findings": append([]any{}, findings...)})
	if err != nil {
		panic(err)
	}
	return b
}
