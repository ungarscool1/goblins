package contract

import (
	"context"
	"testing"

	"github.com/ungarscool1/goblins/internal/core"
)

// Security checks that a provider tells every capability apart, says why one is out of reach,
// and refuses to audit with one that is.
func Security(t *testing.T, r core.SecurityReviewer) {
	t.Helper()
	checkInfo(t, r, core.ProviderReview)
	if !r.Info().Has(core.CapReviewSecurity) {
		t.Errorf("%s is not advertised", core.CapReviewSecurity)
	}
	all, err := r.Entitlements(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[core.SecurityCapability]bool{}
	for _, e := range all {
		if seen[e.Capability] {
			t.Errorf("%s is reported twice", e.Capability)
		}
		seen[e.Capability] = true
		if e.State == core.EntitlementAvailable && e.Unattended {
			continue
		}
		if e.Reason == "" {
			t.Errorf("%s is %s without a reason", e.Capability, e.State)
		}
		_, err := r.Audit(context.Background(), core.SecurityRequest{Capability: e.Capability})
		if err == nil {
			t.Errorf("an audit ran with %s, which is %s", e.Capability, e.State)
		}
	}
	for _, c := range []core.SecurityCapability{core.SecurityStandardReview, core.SecurityService,
		core.SecurityTrustedAccess} {
		if !seen[c] {
			t.Errorf("nothing is said about %s", c)
		}
	}
}
