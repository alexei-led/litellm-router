package flow

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"

	"github.com/alexei-led/litellm-model-router/service/internal/catalog"
	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/policy"
	"github.com/alexei-led/litellm-model-router/service/internal/protocol"
)

// effortPlan preserves the client's top-level controls and replays the staged
// controls before appending a new one. A tool-result-only turn cannot change
// the provider's effective effort, even if policy proposes a change.
func effortPlan(in policy.Input, d policy.Decision, attempt string) ([]contract.EffortMessage, *contract.EffortChange, int) {
	v, scope, c := in.View, in.Scope, in.Catalog
	if scope.Lin == nil || scope.Lin.Recover || c.Rollout().State != contract.RolloutLive ||
		d.Selected == nil || !betaEffort(v, *d.Selected, c) ||
		d.Fallback != nil && !betaEffort(v, *d.Fallback, c) {
		return nil, nil, 0
	}
	if len(v.Thinking) != 0 {
		thinking, err := contract.DecodeOpen[struct {
			Type string `json:"type"`
		}](v.Thinking)
		if err != nil || thinking.Type != "adaptive" {
			return nil, nil, 0
		}
	}
	var messages []contract.EffortMessage
	for _, change := range scope.EffortChanges {
		if change.Message.Before > len(v.Messages) {
			break
		}
		if effortAnchor(v, change.Message.Before) != change.Anchor {
			// The last message of an earlier request is not part of its lineage hash.
			// A retry may have edited it. Do not graft a stale control onto the edit.
			return nil, nil, 0
		}
		messages = append(messages, change.Message)
	}
	last, ok := v.Last()
	if !ok {
		return nil, nil, 0
	}
	active := 0
	for i, message := range slices.Backward(v.Messages) {
		if message.Role == "user" && slices.ContainsFunc(message.Parts, func(p protocol.Part) bool { return p.Kind != protocol.KindToolResult }) {
			active = i + 1
			break
		}
	}
	if active == 0 {
		return nil, nil, 0
	}
	if last.Ordinal+1 != active && (scope.EffortTurn != active || len(messages) == 0) {
		// The user turn opened in legacy mode. Replaying an older control would
		// silently replace the effort already used for its tool loop.
		return nil, nil, 0
	}
	level := d.Selected.Effort
	if len(messages) != 0 {
		previous := messages[len(messages)-1]
		if scope.EffortTurn == active || last.Ordinal+1 != active || previous.Before >= active || previous.Effort == level || len(messages) == contract.MaxEffortMessages {
			if previous.Effort != level && (!eligibleReplay(in, d, *d.Selected, previous.Effort, false) ||
				d.Fallback != nil && !eligibleReplay(in, d, *d.Fallback, previous.Effort, true)) {
				return nil, nil, 0
			}
			return messages, nil, active
		}
	}
	next := contract.EffortMessage{Before: active, Effort: level}
	return append(messages, next), &contract.EffortChange{Message: next, Attempt: attempt, Anchor: effortAnchor(v, next.Before)}, active
}

func effortAnchor(v protocol.TurnView, before int) string {
	h := sha256.Sum256(v.Messages[before-1].Canonical)
	return hex.EncodeToString(h[:])
}

func betaEffort(v protocol.TurnView, s policy.Selection, c *catalog.Catalog) bool {
	if !slices.Contains(v.EffortBetaModels, string(s.Model)) || c.CacheFor(s.Alias).EffortScope != "shared" {
		return false
	}
	m, ok := c.Model(s.Alias)
	if !ok || !m.NativeEffortBeta() {
		return false
	}
	// These models share the native levels. Do not reinterpret a custom effort
	// mapping or a change to thinking as a cache-preserving effort change.
	type thinkingPatch struct {
		object, setType bool
		display         string
	}
	var prior *thinkingPatch
	for level, patch := range m.Efforts {
		var shape thinkingPatch
		wire, err := contract.Decode[contract.Effort](patch[contract.PathOutputConfigEffort])
		if level == contract.EffortNone || err != nil || wire != level {
			return false
		}
		for key, raw := range patch {
			switch key {
			case contract.PathOutputConfigEffort:
			case contract.PathThinking:
				thinking, err := contract.Decode[map[string]string](raw)
				display := thinking["display"]
				if err != nil || thinking["type"] != "adaptive" ||
					len(thinking) != 1 && !(len(thinking) == 2 && (display == "omitted" || display == "summarized")) {
					return false
				}
				shape.object, shape.display = true, display
			case contract.PathThinkingType:
				kind, err := contract.Decode[string](raw)
				if err != nil || kind != "adaptive" {
					return false
				}
				shape.setType = true
			default:
				return false
			}
		}
		if prior != nil && *prior != shape {
			return false
		}
		prior = &shape
	}
	_, ok = m.Efforts[s.Effort]
	return ok
}

// replayEffort exposes the effort and cache form that the route would render,
// even when a tool result defers the proposed effort.
func replayEffort(in policy.Input, d policy.Decision) contract.Effort {
	controls, _, _ := effortPlan(in, d, "")
	if len(controls) == 0 {
		return ""
	}
	return controls[len(controls)-1].Effort
}

func eligibleReplay(in policy.Input, d policy.Decision, s policy.Selection, effort contract.Effort, fallback bool) bool {
	s.Effort = effort
	return betaEffort(in.View, s, in.Catalog) && policy.EligibleReplayRoute(in, d, s, fallback)
}

func effectiveEffort(in policy.Input, activity contract.Activity, s policy.Selection, messages []contract.EffortMessage) policy.Selection {
	if len(messages) > 0 && s.Effort != messages[len(messages)-1].Effort {
		s.Effort = messages[len(messages)-1].Effort
		if in.Catalog.Rollout().Engine == contract.RolloutTable {
			return policy.RetierTable(in, activity, s)
		}
		s.Tier = ""
	}
	return s
}

func effortFallback(in policy.Input, activity contract.Activity, s *policy.Selection, messages []contract.EffortMessage) *policy.Selection {
	if s == nil {
		return nil
	}
	return new(effectiveEffort(in, activity, *s, messages))
}
