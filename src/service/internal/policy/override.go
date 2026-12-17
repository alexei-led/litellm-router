package policy

import (
	"github.com/alexei-led/litellm-model-router/service/internal/contract"
	"github.com/alexei-led/litellm-model-router/service/internal/protocol"
)

// TableOverride identifies request overrides before Flow asks State for a
// classifier lease. Only use the keyword on a new ask or its exact retry.
func TableOverride(in Input) (explicit bool, keyword *protocol.KeywordStrip) {
	if rank(contract.Tier(stringsAfterPin(in.RequestedModel))) >= 0 {
		return true, nil
	}
	return false, detectKeyword(in.View)
}
