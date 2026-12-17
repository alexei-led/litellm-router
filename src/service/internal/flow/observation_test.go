package flow

import (
	"testing"

	"github.com/alexei-led/litellm-model-router/service/internal/policy"
	"github.com/alexei-led/litellm-model-router/service/internal/protocol"
	"github.com/alexei-led/litellm-model-router/service/internal/turn"
)

func TestObservationStartTrailingSystems(t *testing.T) {
	ask := protocol.Message{Role: "user", Parts: []protocol.Part{{Kind: protocol.KindText, Text: "ask"}}}
	result := protocol.Message{Role: "user", Parts: []protocol.Part{{Kind: protocol.KindToolResult}}}
	system := protocol.Message{Role: "system"}
	assistant := protocol.Message{Role: "assistant"}
	for _, messages := range [][]protocol.Message{
		{ask}, {ask, system, system}, {ask, system, assistant, result, system, system},
		{system, assistant, system}, {ask, system, assistant, system, result},
	} {
		view := protocol.TurnView{Messages: messages}
		want := 0
		for n := len(messages); n > 0; n-- {
			view.Messages = messages[:n]
			if turn.Classify(view, nil) == turn.NewAsk {
				want = n
				break
			}
		}
		view.Messages = messages
		if got := observationStart(policy.Input{View: view}, nil); got != want {
			t.Errorf("observationStart(%v) = %d, want %d", messages, got, want)
		}
	}

	messages := make([]protocol.Message, 30002)
	messages[0], messages[1] = ask, result
	for i := 2; i < len(messages); i++ {
		messages[i] = system
	}
	if got := observationStart(policy.Input{View: protocol.TurnView{Messages: messages}}, nil); got != 1 {
		t.Errorf("long system suffix: got %d, want 1", got)
	}
}
