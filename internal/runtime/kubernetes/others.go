package kubernetes

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"

	"github.com/ungarscool1/goblins/internal/core"
)

// labelSelector is a Kubernetes label selector. An empty one selects everything.
type labelSelector struct {
	MatchLabels      map[string]string `json:"matchLabels"`
	MatchExpressions []struct {
		Key      string   `json:"key"`
		Operator string   `json:"operator"`
		Values   []string `json:"values"`
	} `json:"matchExpressions"`
}

// perRun says whether a label differs from run to run, such as goblins.task.
func perRun(key string) bool {
	return strings.HasPrefix(key, "goblins.") && !strings.HasPrefix(key, "goblins.dev/")
}

// selects says whether pods with these labels are selected. With anyRun, labels that differ from
// run to run have no known value, and count as matching.
func (s labelSelector) selects(labels map[string]string, anyRun bool) bool {
	for k, v := range s.MatchLabels {
		if anyRun && perRun(k) {
			continue
		}
		if have, ok := labels[k]; !ok || have != v {
			return false
		}
	}
	for _, e := range s.MatchExpressions {
		if anyRun && perRun(e.Key) {
			continue
		}
		have, ok := labels[e.Key]
		in := ok && slices.Contains(e.Values, have)
		// An operator from a later version of Kubernetes counts as matching.
		if e.Operator == "In" && !in || e.Operator == "NotIn" && in ||
			e.Operator == "Exists" && !ok || e.Operator == "DoesNotExist" && ok {
			return false
		}
	}
	return true
}

// otherPolicy is what is read of a policy that is not Goblins' own for the model network.
type otherPolicy struct {
	Metadata meta `json:"metadata"`
	Spec     struct {
		PodSelector labelSelector     `json:"podSelector"`
		PolicyTypes []string          `json:"policyTypes"`
		Ingress     []json.RawMessage `json:"ingress"`
		Egress      []json.RawMessage `json:"egress"`
	} `json:"spec"`
}

// allows says whether the policy opens anything. One without rules only denies, and rules of a
// type it does not list have no effect.
func (p otherPolicy) allows() bool {
	types := p.Spec.PolicyTypes
	if len(types) == 0 {
		types = []string{"Ingress", "Egress"} // as Kubernetes does, where rules exist
	}
	return len(p.Spec.Ingress) > 0 && slices.Contains(types, "Ingress") ||
		len(p.Spec.Egress) > 0 && slices.Contains(types, "Egress")
}

// otherPolicies warns about the namespace's other policies that select pods on the model network
// and allow something. Policies add up, so such a pod may do what any of them allows, and the
// guard only notices what it probes. It is help and not protection: the operator answers for the
// cluster's other policies, and those of other kinds are not looked at (ADR 0010).
func (r *Runtime) otherPolicies(ctx context.Context, labels map[string]string,
	anyRun bool) []string {
	labels[labelNetwork] = string(core.NetworkModel)
	var list struct {
		Items []otherPolicy `json:"items"`
	}
	if err := r.c.call(ctx, http.MethodGet, r.policiesPath(), nil, &list); err != nil {
		return []string{"cannot look for other network policies that let runs on the model " +
			"network reach more than the gateway: " + core.UserMessage(err)}
	}
	var out []string
	for _, p := range list.Items {
		if p.Metadata.Name != policyModel && p.allows() &&
			p.Spec.PodSelector.selects(labels, anyRun) {
			out = append(out, "network policy "+p.Metadata.Name+" also selects runs on the "+
				"model network and allows something: they may reach more than the gateway")
		}
	}
	slices.Sort(out)
	return out
}

// logOtherPolicies logs warnings when they change, rather than for every run.
func (r *Runtime) logOtherPolicies(warnings []string) {
	r.mu.Lock()
	seen := slices.Equal(r.warned, warnings)
	r.warned = warnings
	r.mu.Unlock()
	if seen {
		return
	}
	for _, w := range warnings {
		r.o.Log.Warn(w, "namespace", r.o.Namespace)
	}
}
