package app

import (
	"fmt"
	"log/slog"
	"maps"
	"slices"

	"github.com/ungarscool1/goblins/internal/config"
	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/providers"
)

// checkReviewerBilling refuses reviewers that would take over from one another across a
// subscription and an API key. Other stages have no successor, so they can use any agent.
func checkReviewerBilling(pc config.Project, agents map[string]core.AgentProvider) error {
	var infos []core.ProviderInfo
	for _, r := range pc.Stages.Reviewers {
		infos = append(infos, agents[r.Agent].Info())
	}
	if err := core.CheckTakeover(infos); err != nil {
		return fmt.Errorf("project %s: stages.reviewers: %w", pc.ID, err)
	}
	return nil
}

// checkAgentBilling holds for the agents of every project together: each says who pays for
// it, and none billed to a key mounts a volume where another keeps its login.
func checkAgentBilling(agents map[string]core.AgentProvider) error {
	logins := map[string]string{}
	for _, name := range slices.Sorted(maps.Keys(agents)) {
		if err := core.CheckBilling(agents[name].Info()); err != nil {
			return err
		}
		if agents[name].Info().Billing == core.BillingSubscription {
			for _, v := range credentialVolumes(agents[name]) {
				logins[v] = name
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(agents)) {
		if agents[name].Info().Billing == core.BillingSubscription {
			continue
		}
		for _, v := range credentialVolumes(agents[name]) {
			if owner, ok := logins[v]; ok {
				return core.Errorf(core.KindInvalid, "app.billing", "%s %q cannot use volume "+
					"%s, where agent %q keeps its subscription login", providers.KindAgent,
					name, v, owner)
			}
		}
	}
	return nil
}

func credentialVolumes(a core.AgentProvider) []string {
	if h, ok := unwrapAgent(a).(core.CredentialHolder); ok {
		return h.CredentialVolumes()
	}
	return nil
}

// apiBilledKeys names the limit keys of agents nobody logs in to.
func apiBilledKeys(agents map[string]core.AgentProvider) map[string]bool {
	out := map[string]bool{}
	for name, a := range agents {
		if a.Info().Billing == core.BillingAPIKey {
			out[limitKey(name)] = true
		}
	}
	return out
}

func logBilling(log *slog.Logger, agents map[string]core.AgentProvider) {
	for _, name := range slices.Sorted(maps.Keys(agents)) {
		log.Info("agent configured", "agent", name, "billing_mode", agents[name].Info().Billing)
	}
}

// authLine is what doctor says about one agent.
func authLine(info core.ProviderInfo, st core.AuthStatus) string {
	return fmt.Sprintf("%s: %s %s (billing_mode: %s)", info.Name, st.State, st.Detail, info.Billing)
}
