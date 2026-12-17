// Package protocol turns the Anthropic Messages projection into a TurnView
// and a routing decision into the reply operations of contract §5.3 and §5.4.
//
// It is the only package besides contract that names projection block types
// (AD-45..AD-50, rule R2). Later packages see the conversation through
// TurnView and never need contract.Block. The package is pure: it performs no
// I/O and reads no clock or randomness.
//
// # Canonical JSON rule (contract §6 "Lineage")
//
// Message.Canonical is the projected message encoded as canonical JSON:
//
//   - Objects: keys sorted by Unicode code point, no whitespace between
//     tokens. A message is {"content":[...],"role":"..."}.
//   - Strings: UTF-8. Only '"', '\\' and code points below 0x20 are escaped;
//     the short escapes are used for \b, \f, \n, \r and \t and other control
//     characters become \u00xx with lower-case hex. There is no HTML escaping
//     and no \u escaping of non-ASCII (so '<', '>', '&', U+2028 and U+2029
//     stay literal).
//   - Numbers would use RFC 8785 encoding; projected messages carry none.
//   - thinking and redacted_thinking blocks are reduced to {"type":...}.
//
// This matches Python json.dumps(sort_keys=True, separators=(',',':'),
// ensure_ascii=False) for the values that occur in a projection. Whether the
// prefix hash is taken over the JSON array of messages 0..count-2 or over the
// concatenation of their canonical bytes is not fixed by the contract; see
// the report's open questions.
package protocol

import (
	"bytes"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
	"slices"
	"unicode/utf8"

	"github.com/alexei-led/litellm-model-router/service/internal/contract"
)

// Kind is a protocol-owned projection part kind.
type Kind string

const (
	KindText             Kind = "text"
	KindImage            Kind = "image"
	KindToolUse          Kind = "tool_use"
	KindToolResult       Kind = "tool_result"
	KindThinking         Kind = "thinking"
	KindRedactedThinking Kind = "redacted_thinking"
)

// Act is the tool-use activity bucket of contract §5.1.
type Act string

const (
	ActRead  Act = "read"
	ActCode  Act = "code"
	ActDocs  Act = "docs"
	ActOps   Act = "ops"
	ActOther Act = "other"
)

const (
	roleUser      = "user"
	roleAssistant = "assistant"
)

// Part is one projection block in neutral form.
type Part struct {
	Kind            Kind
	Text            string
	ToolUseID       string
	ToolName        string
	Act             Act
	IsError         bool
	SignatureSHA256 string
}

// Message is one projected message in neutral form.
type Message struct {
	// Ordinal is the 0-based index in the projection's messages array.
	Ordinal int
	Role    string
	Parts   []Part
	// Canonical is the message as canonical JSON (see the package doc).
	Canonical []byte
}

// TurnView is the conversation as later packages see it.
type TurnView struct {
	Messages         []Message
	System           []string
	Tools            []string
	Thinking         json.RawMessage
	OutputConfig     json.RawMessage
	EffortBetaModels []string
	MaxTokens        int64
	HasImages        bool
	// TextChars is the sum of Unicode code points of the projected text:
	// system blocks plus text and tool_result parts. It is an input for the
	// token estimate of row 1.5, not a token count.
	TextChars                int
	ToolsChars               int
	ToolUseChars             int
	ThinkingChars            int
	SystemChars              *int
	ProjectedSystemChars     int
	ToolResultChars          *int
	ProjectedToolResultChars int
}

// HasAssistant reports whether the transcript already has assistant history.
func (v TurnView) HasAssistant() bool {
	return slices.ContainsFunc(v.Messages, func(m Message) bool { return m.Role == roleAssistant })
}

// ExplicitRequestEffort returns the effort supplied in the open output_config object.
// A missing or invalid value returns the empty string, not the neutral none value.
func (v TurnView) ExplicitRequestEffort() contract.Effort {
	// Projection admission already checks JSON syntax. Ignore vendor extension fields.
	var cfg struct {
		Effort contract.Effort `json:"effort"`
	}
	if jsonv2.Unmarshal(v.OutputConfig, &cfg) == nil && cfg.Effort.IsValid() {
		return cfg.Effort
	}
	return ""
}

// Last returns the final message after trailing system messages, if any.
func (v TurnView) Last() (Message, bool) {
	for _, m := range slices.Backward(v.Messages) {
		if m.Role != "system" {
			return m, true
		}
	}
	return Message{}, false
}

// ThinkingOrdinals returns, ascending, the assistant ordinals that carry a
// thinking or redacted_thinking part.
func (v TurnView) ThinkingOrdinals() []int {
	var ordinals []int
	for _, m := range v.Messages {
		if m.Role != roleAssistant {
			continue
		}
		for _, p := range m.Parts {
			if p.Kind == KindThinking || p.Kind == KindRedactedThinking {
				ordinals = append(ordinals, m.Ordinal)
				break
			}
		}
	}
	return ordinals
}

// TextBlocks returns the text parts of the message at ordinal, in order.
// An out-of-range ordinal returns nil.
func (v TurnView) TextBlocks(ordinal int) []string {
	if ordinal < 0 || ordinal >= len(v.Messages) {
		return nil
	}
	var texts []string
	for _, p := range v.Messages[ordinal].Parts {
		if p.Kind == KindText {
			texts = append(texts, p.Text)
		}
	}
	return texts
}

// View validates the projection and reads it into a TurnView. Malformed
// content returns an error that wraps contract.ErrInvalidRequest and carries
// a JSON path (contract §5.1).
func View(p contract.Projection) (TurnView, error) {
	if err := p.Validate(); err != nil {
		return TurnView{}, err
	}
	v := TurnView{
		Messages:         make([]Message, 0, len(p.Messages)),
		System:           make([]string, 0, len(p.System)),
		Tools:            make([]string, 0, len(p.Tools)),
		Thinking:         bytes.Clone(p.Thinking),
		OutputConfig:     bytes.Clone(p.OutputConfig),
		EffortBetaModels: p.EffortBetaModels,
		MaxTokens:        p.MaxTokens,
	}
	if p.ToolsChars != nil {
		v.ToolsChars = int(*p.ToolsChars) // #nosec G115 -- Projection validation bounds this value.
	}
	if p.ToolUseChars != nil {
		v.ToolUseChars = int(*p.ToolUseChars) // #nosec G115 -- Projection validation bounds this value.
	}
	if p.ThinkingChars != nil {
		v.ThinkingChars = int(*p.ThinkingChars) // #nosec G115 -- Projection validation bounds this value.
	}
	if p.SystemChars != nil {
		n := int(*p.SystemChars) // #nosec G115 -- Projection validation bounds this value.
		v.SystemChars = &n
	}
	if p.ToolResultChars != nil {
		n := int(*p.ToolResultChars) // #nosec G115 -- Projection validation bounds this value.
		v.ToolResultChars = &n
	}
	for _, block := range p.System {
		v.System = append(v.System, block.Text)
		n := utf8.RuneCountInString(block.Text)
		v.TextChars += n
		v.ProjectedSystemChars += n
	}
	for _, tool := range p.Tools {
		v.Tools = append(v.Tools, tool.Name)
	}
	for i, wire := range p.Messages {
		message := Message{
			Ordinal: i,
			Role:    wire.Role,
			Parts:   make([]Part, 0, len(wire.Content)),
		}
		for _, block := range wire.Content {
			part := partOf(block)
			message.Parts = append(message.Parts, part)
			switch part.Kind {
			case KindImage:
				v.HasImages = true
			case KindText, KindToolResult:
				n := utf8.RuneCountInString(part.Text)
				v.TextChars += n
				if part.Kind == KindToolResult {
					v.ProjectedToolResultChars += n
				}
			}
		}
		canonical, err := canonicalMessage(wire)
		if err != nil {
			return TurnView{}, fmt.Errorf("encode message %d: %w", i, err)
		}
		message.Canonical = canonical
		v.Messages = append(v.Messages, message)
	}
	return v, nil
}

// partOf relies on Validate for the required fields of each variant.
func partOf(b contract.Block) Part {
	p := Part{Kind: Kind(b.Type)}
	switch b.Type {
	case contract.BlockText:
		p.Text = *b.Text
	case contract.BlockToolUse:
		p.ToolUseID, p.ToolName, p.Act = *b.ID, *b.Name, Act(*b.Act)
	case contract.BlockToolResult:
		p.ToolUseID, p.Text, p.IsError = *b.ToolUseID, *b.Text, *b.IsError
	case contract.BlockThinking, contract.BlockRedactedThinking:
		p.SignatureSHA256 = *b.SignatureSHA256
	}
	return p
}
