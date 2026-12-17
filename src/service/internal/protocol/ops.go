package protocol

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
)

// EffortCatalog looks up a model alias's neutral effort levels, whose values
// are JSON objects mapping patch paths to values.
type EffortCatalog interface {
	EffortsOf(alias string) (map[string]json.RawMessage, bool)
}

// Decision describes edits already selected by routing policy. A nil Model
// leaves the model unchanged.
type Decision struct {
	Model         *string
	Effort        string
	StripThinking []int
	ThinkingOff   bool
	StripKeyword  *KeywordStrip
}

type KeywordStrip struct {
	Ordinal int
	Keyword string
}

// Ops builds wire operations without editing the projection. It returns no
// operations on error so the caller cannot apply a partial decision.
func Ops(view TurnView, d Decision, cat EffortCatalog) ([]contract.Patch, []contract.History, error) {
	patch := []contract.Patch{}
	history := []contract.History{}
	if d.ThinkingOff {
		patch = append(patch,
			contract.Patch{Op: contract.PatchRemove, Path: contract.PathThinking},
			contract.Patch{Op: contract.PatchRemove, Path: contract.PathOutputConfigEffort},
		)
	} else if d.Model != nil {
		var err error
		patch, err = patchFor(cat, *d.Model, d.Effort)
		if err != nil {
			return nil, nil, err
		}
	}
	if len(d.StripThinking) != 0 {
		ordinals := make([]uint64, 0, len(d.StripThinking))
		for _, i := range d.StripThinking {
			if i < 0 || i >= len(view.Messages) || view.Messages[i].Role != roleAssistant {
				return nil, nil, fmt.Errorf("strip_thinking: messages[%d] must be an assistant message", i)
			}
			ordinals = append(ordinals, uint64(i))
		}
		slices.Sort(ordinals)
		history = append(history, contract.History{Op: contract.HistoryStripThinking, Ordinals: ordinals})
	}
	if k := d.StripKeyword; k != nil {
		lastUser := -1
		for i, m := range slices.Backward(view.Messages) {
			if m.Role == roleUser {
				lastUser = i
				break
			}
		}
		if lastUser < 0 || lastUser != k.Ordinal {
			return nil, nil, fmt.Errorf("strip_keyword: messages[%d] must be the last user message", k.Ordinal)
		}
		parts := view.Messages[lastUser].Parts
		firstText := slices.IndexFunc(parts, func(p Part) bool { return p.Kind == KindText })
		if k.Keyword == "" || firstText < 0 || !startsWithKeyword(parts[firstText].Text, k.Keyword) {
			return nil, nil, fmt.Errorf("strip_keyword: messages[%d] first text must start with the keyword followed by ASCII space or end of text", k.Ordinal)
		}
		history = append(history, contract.History{
			Op: contract.HistoryStripKeyword, Ordinal: new(uint64(lastUser)), Keyword: new(k.Keyword),
		})
	}
	return patch, history, nil
}

func startsWithKeyword(text, keyword string) bool {
	tail, ok := strings.CutPrefix(text, keyword)
	return ok && (tail == "" || tail[0] == ' ')
}

func patchFor(cat EffortCatalog, alias, effort string) ([]contract.Patch, error) {
	if cat == nil {
		return nil, fmt.Errorf("patch: model %q requires a catalog", alias)
	}
	efforts, found := cat.EffortsOf(alias)
	if !found {
		return nil, fmt.Errorf("patch: unknown model alias %q", alias)
	}
	raw, found := efforts[effort]
	if !found {
		return nil, fmt.Errorf("patch: effort %q is not configured for model alias %q", effort, alias)
	}
	var values map[contract.PatchPath]json.RawMessage
	if err := json.Unmarshal(raw, &values); err != nil {
		return nil, fmt.Errorf("patch: effort %q of model alias %q: %w", effort, alias, err)
	}
	if values == nil {
		return nil, fmt.Errorf("patch: effort %q of model alias %q must be a JSON object", effort, alias)
	}
	for path := range values {
		if !path.IsValid() {
			return nil, fmt.Errorf("patch: path %q is not allowed", path)
		}
	}
	patch := make([]contract.Patch, 0, len(values))
	// Use the §5.3 allowlist order, not the catalog map's iteration order.
	for _, path := range [...]contract.PatchPath{
		contract.PathThinking, contract.PathThinkingType, contract.PathThinkingBudgetTokens, contract.PathOutputConfigEffort,
	} {
		if value, ok := values[path]; ok {
			patch = append(patch, contract.Patch{Op: contract.PatchSet, Path: path, Value: value})
		}
	}
	return checkedPatch(patch)
}

func checkedPatch(patch []contract.Patch) ([]contract.Patch, error) {
	for i, op := range patch {
		if err := op.Validate(); err != nil {
			return nil, fmt.Errorf("patch[%d]: %w", i, err)
		}
	}
	return patch, nil
}
