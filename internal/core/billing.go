package core

import "slices"

// Billing is who pays for what an agent runs. An agent has one for its lifetime: nothing, no
// error included, moves work from one to another.
type Billing string

const (
	// BillingSubscription draws on a plan a person logged in with.
	BillingSubscription Billing = "subscription"
	// BillingAPIKey pays for every token.
	BillingAPIKey Billing = "api_key"
	// BillingNone bills nobody, such as a model the operator hosts.
	BillingNone Billing = "none"
)

// CheckBilling refuses an agent that does not say who pays for it, rather than guessing.
func CheckBilling(a ProviderInfo) error {
	switch a.Billing {
	case BillingSubscription, BillingAPIKey, BillingNone:
		return nil
	}
	return Errorf(KindInvalid, "billing.check", "agent %q (%s) does not say how it is billed",
		a.Name, a.Type)
}

// CheckTakeover refuses agents that take over from one another when some draw on a
// subscription and others are paid per token: running out of the one would quietly spend the
// other. Agents that bill nobody can be mixed with either.
func CheckTakeover(agents []ProviderInfo) error {
	with := func(b Billing) int {
		return slices.IndexFunc(agents, func(a ProviderInfo) bool { return a.Billing == b })
	}
	sub, api := with(BillingSubscription), with(BillingAPIKey)
	if sub < 0 || api < 0 {
		return nil
	}
	return Errorf(KindInvalid, "billing.takeover",
		"%q uses a subscription and %q bills an API key. Each takes over when another is "+
			"unavailable, which would move work between them. Use agents of one kind",
		agents[sub].Name, agents[api].Name)
}
