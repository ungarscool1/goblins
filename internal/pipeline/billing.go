package pipeline

import (
	"fmt"

	"github.com/ungarscool1/goblins/internal/core"
	"github.com/ungarscool1/goblins/internal/scheduler"
)

// logCost writes what a run billed per token may have cost to the transcript. It is the CLI's
// guess and not the bill, so nothing is decided from it.
func logCost(jc scheduler.JobContext, res core.AgentResult) {
	if res.EstimatedCostUSD > 0 {
		jc.Log("usage", fmt.Sprintf("about $%.4f, estimated by the agent's CLI; the bill can differ",
			res.EstimatedCostUSD))
	}
}
